// Package manager owns the ordered service download queue.
package manager

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/hls"
	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/netproxy"
	"github.com/amemiya02/nimget/internal/settings"
	"golang.org/x/time/rate"
)

type Options struct {
	Publish func(download.Event)
	// MagnetPublicationCheckpoint observes the two durable publication boundaries.
	MagnetPublicationCheckpoint func(download.MagnetPublicationStep, download.Item)
	Now                         func() time.Time
	Logger                      *slog.Logger
	// DownloadRoots lists the directories destinations must resolve inside.
	DownloadRoots      []string
	MagnetLoopbackOnly bool
	MagnetDHTBootstrap []netip.AddrPort
	MagnetStallTimeout time.Duration
	// FlushInterval is how often in-memory progress is persisted, orphaned
	// running rows are requeued, the schedule is applied, and the scheduler
	// retries after a store error. It defaults to 5s.
	FlushInterval time.Duration
	// Defaults are used until settings are saved; zero means settings.Default().
	Defaults settings.Settings
	// KeepAwake holds off sleep while a download runs; default is nothing.
	KeepAwake func(reason string) (release func(), err error)
	// InspectTimeout bounds the probe that names a download; default 15s.
	InspectTimeout time.Duration
}

type Manager struct {
	repo    download.Repository
	runner  download.Runner
	magnets *magnet.Runner
	opts    Options
	roots   []string
	log     *slog.Logger

	wake         chan struct{}
	progressWake chan struct{}
	wg           sync.WaitGroup

	// global caps all downloads together; its limit follows the schedule.
	global *rate.Limiter
	// torrentUpload caps payload uploads across all active magnets.
	torrentUpload *rate.Limiter
	// settings is replaced under mu and read without it.
	settings atomic.Pointer[settings.Settings]

	// mu guards the queue below and orders published events with the state they
	// describe. Hold it for memory and store access only: a job owns its task's
	// files, so work on them needs no lock. Publish must not block.
	mu       sync.Mutex
	sequence int64
	tasks    map[string]*task
	order    []*task          // all tasks, oldest first
	active   map[string]*task // tasks with a job
	maySleep func()           // lets the computer sleep again; nil while it may
	reserved *reservations
	closing  bool // Run is stopping; nothing new may join wg
}

func New(repo download.Repository, runner download.Runner, opts Options) (*Manager, error) {
	if repo == nil {
		return nil, errors.New("nil download repository")
	}
	if runner == nil {
		return nil, errors.New("nil download runner")
	}
	if opts.Publish == nil {
		opts.Publish = func(download.Event) {}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.KeepAwake == nil {
		opts.KeepAwake = func(string) (func(), error) { return nil, nil }
	}
	if opts.FlushInterval <= 0 {
		opts.FlushInterval = 5 * time.Second
	}
	if opts.InspectTimeout <= 0 {
		opts.InspectTimeout = 15 * time.Second
	}
	if opts.Defaults.MaxConcurrent == 0 {
		opts.Defaults = settings.Default()
	}
	roots, err := new(folders).resolveRoots(opts.DownloadRoots)
	if err != nil {
		return nil, err
	}
	m := &Manager{
		repo: repo, runner: runner, opts: opts, roots: roots, log: opts.Logger,
		wake: make(chan struct{}, 1), progressWake: make(chan struct{}, 1),
		global: rate.NewLimiter(rate.Inf, limiterBurst),
		tasks:  make(map[string]*task), active: make(map[string]*task), reserved: newReservations(),
	}
	stored, err := m.loadSettings(context.Background())
	if err != nil {
		return nil, err
	}
	m.torrentUpload = rate.NewLimiter(rate.Limit(stored.TorrentUploadLimit), magnet.UploadBurst)
	m.magnets = magnet.NewRunner(m.global, m.torrentUpload, magnet.Options{
		LoopbackOnly: opts.MagnetLoopbackOnly,
		DHTBootstrap: opts.MagnetDHTBootstrap,
		StallTimeout: opts.MagnetStallTimeout,
	})
	m.settings.Store(&stored)
	if err := m.load(context.Background()); err != nil {
		return nil, err
	}
	m.applySchedule(opts.Now())
	return m, nil
}

func (m *Manager) loadSettings(ctx context.Context) (settings.Settings, error) {
	stored, ok, err := m.repo.LoadSettings(ctx)
	if err != nil {
		return settings.Settings{}, err
	}
	if !ok {
		stored = m.opts.Defaults
	}
	if err := stored.Validate(); err != nil {
		// When the OS keyring is temporarily unavailable, a sealed manual proxy
		// URL reads back empty. Keep all non-proxy user settings intact while
		// leaving Proxy.Mode == ModeManual (which fails closed on network I/O
		// and blocks magnets) instead of resetting the entire configuration.
		probe := stored
		probe.Proxy = netproxy.Config{Mode: netproxy.ModeSystem}
		if stored.Proxy.Mode == netproxy.ModeManual && stored.Proxy.URL == "" && probe.Validate() == nil {
			m.log.Error("manual proxy URL is unavailable without credential storage; keeping other settings and failing proxy requests closed")
		} else {
			// A bad row must not keep the service from starting.
			m.log.Error("stored settings are invalid; using defaults", "err", err)
			stored = m.opts.Defaults
		}
	}
	if stored.TorrentUploadLimit == 0 {
		stored.TorrentUploadLimit = settings.DefaultTorrentUploadLimit
	}
	return stored, nil
}

// allowedRoots are the service's download roots plus the directories picked
// in the GUI.
func (m *Manager) allowedRoots(f *folders) []string {
	roots := slices.Clip(m.roots)
	for _, dir := range m.Settings().ExtraRoots {
		if resolved, err := f.resolveRoots([]string{dir}); err == nil {
			roots = append(roots, resolved...)
		}
	}
	return roots
}

// confine checks destination against the folders that downloads may use now.
func (m *Manager) confine(f *folders, destination string) (string, error) {
	return f.confine(m.allowedRoots(f), destination)
}

// Settings returns the settings in force.
func (m *Manager) Settings() settings.Settings {
	return *m.settings.Load()
}

// UpdateSettings validates, stores, and applies new settings. Site passwords
// sent back as settings.Masked keep their stored value. It returns once every
// magnet that may no longer connect has left the network.
//
// Folders picked in the GUI (ExtraRoots) widen destination confinement, so
// clients may only remove them; AddExtraRoot adds one.
func (m *Manager) UpdateSettings(ctx context.Context, s settings.Settings) error {
	blocked, err := m.updateSettings(ctx, s)
	if err != nil {
		return err
	}
	return waitStopped(ctx, blocked...)
}

func (m *Manager) updateSettings(ctx context.Context, s settings.Settings) ([]*job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.Settings()
	// Settings documents from older clients omit the upload cap.
	if s.TorrentUploadLimit == 0 {
		s.TorrentUploadLimit = current.TorrentUploadLimit
	}
	s, err := s.Unmask(current)
	if err == nil {
		err = s.ValidateHeaderEdits(current)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", download.ErrInvalidSettings, err)
	}
	kept := []string{}
	for _, dir := range s.ExtraRoots {
		if slices.Contains(current.ExtraRoots, dir) {
			kept = append(kept, dir)
		}
	}
	s.ExtraRoots = kept
	return m.saveSettings(ctx, s)
}

// AddExtraRoot allows downloads under dir, a folder the user picked in the
// GUI.
func (m *Manager) AddExtraRoot(ctx context.Context, dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.Settings()
	if slices.Contains(s.ExtraRoots, dir) {
		return nil
	}
	s.ExtraRoots = append(slices.Clone(s.ExtraRoots), dir)
	_, err := m.saveSettings(ctx, s)
	return err
}

// saveSettings validates, stores, and applies s. The caller holds m.mu.
func (m *Manager) saveSettings(ctx context.Context, s settings.Settings) ([]*job, error) {
	if err := s.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", download.ErrInvalidSettings, err)
	}
	if err := m.repo.SaveSettings(ctx, s); err != nil {
		return nil, err
	}
	m.torrentUpload.SetLimit(rate.Limit(s.TorrentUploadLimit))
	m.settings.Store(&s)
	blocked := m.applySchedule(m.opts.Now())
	m.log.Info("settings updated")
	m.signal()
	return blocked, nil
}

// Add queues one download. Without a destination, its server names the file.
func (m *Manager) Add(ctx context.Context, req download.Request) (download.Item, error) {
	if magnet.IsLink(strings.TrimSpace(req.URL)) {
		return m.addMagnet(ctx, req)
	}
	return m.add(ctx, req, m.inspectWithin(m.opts.InspectTimeout), "", m.create)
}

func (m *Manager) create(ctx context.Context, item download.Item) (bool, error) {
	return true, m.repo.Create(ctx, item)
}

func (m *Manager) add(ctx context.Context, req download.Request, inspect inspector, captureProof string, persist persister) (download.Item, error) {
	f := new(folders)
	p, err := m.place(ctx, f, req, inspect, captureProof)
	if err != nil {
		return download.Item{}, err
	}
	return m.enqueue(ctx, f, p, persist)
}

// addedAt is the time of a new download. The queue is in that order, so it is
// later than the last one's even within a tick of the clock. The caller holds m.mu.
func (m *Manager) addedAt() time.Time {
	now := m.opts.Now().UTC()
	if len(m.order) == 0 {
		return now
	}
	last := m.order[len(m.order)-1].item.CreatedAt
	if early := last.Sub(now); early >= 0 && early < time.Second {
		return last.Add(time.Nanosecond)
	}
	return now
}

// inspector asks a server about a source.
type inspector func(ctx context.Context, rawURL string, headers http.Header) (download.Remote, error)

// persister stores a new item. It reports false if an earlier one stands for it.
type persister func(context.Context, download.Item) (created bool, err error)

// placement is a checked request and where its file goes.
type placement struct {
	req         download.Request
	destination string
	// numbered is whether a taken name gets a number instead of an error.
	numbered bool
}

// place checks a web download and finds its destination. It can take as long
// as the server does, so it runs without the lock.
func (m *Manager) place(ctx context.Context, f *folders, req download.Request, inspect inspector, captureProof string) (placement, error) {
	invalid := func(err error) (placement, error) {
		return placement{}, fmt.Errorf("%w: %w", download.ErrInvalidDownload, err)
	}
	req.URL = strings.TrimSpace(req.URL)
	if err := validateURL(req.URL); err != nil {
		return invalid(err)
	}
	if err := validateOptions(req.Priority, req.Connections, req.SpeedLimit); err != nil {
		return invalid(err)
	}
	for name, value := range req.Headers {
		if err := settings.ValidateHeader(name, value); err != nil {
			return invalid(err)
		}
	}
	p := placement{req: req, destination: strings.TrimSpace(req.Destination)}
	if p.destination == "" {
		p.numbered = true
		dir := strings.TrimSpace(req.Directory)
		if dir != "" && !filepath.IsAbs(dir) {
			return invalid(errors.New("directory must be an absolute path"))
		}
		name := fileName("", req.URL)
		if req.WebsiteSession == nil || req.WebsiteSession.Usable(m.opts.Now()) {
			headers := m.headers(hostOf(req.URL), req.Headers)
			if req.WebsiteSession != nil {
				req.WebsiteSession.Apply(headers)
			}
			remote, err := inspect(ctx, req.URL, headers)
			if captureProof != "" && (err != nil || remote.AttachmentProof != captureProof) {
				return placement{}, download.ErrCaptureNotReplayable
			}
			if err == nil {
				name = remoteName(req.URL, remote)
			}
		} else if captureProof != "" {
			return placement{}, download.ErrCaptureNotReplayable
		}
		if dir == "" {
			dir = filepath.Join(m.roots[0], category(name))
		}
		p.destination = filepath.Join(dir, name)
	}
	var err error
	if p.destination, err = m.confine(f, p.destination); err != nil {
		return invalid(err)
	}
	_ = f.orSelf(filepath.Dir(p.destination)) // enqueue needs it under the lock
	return p, nil
}

// enqueue reserves the destination of p, and stores and announces its item.
func (m *Manager) enqueue(ctx context.Context, f *folders, p placement, persist persister) (download.Item, error) {
	id, err := newID()
	if err != nil {
		return download.Item{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return download.Item{}, err
	}
	now := m.addedAt()
	// Two items sharing a destination would share .part files, and deleting
	// one with its files would destroy the other's data.
	destination, dir := p.destination, filepath.Dir(p.destination)
	if p.numbered {
		destination, err = m.reserved.freeName(dir, f.orSelf(dir), filepath.Base(destination), "")
		if err != nil {
			return download.Item{}, err
		}
	} else if other := m.reserved.owner(destination, f.orSelf(dir), ""); other != "" {
		return download.Item{}, fmt.Errorf("%w: destination %s is already used by download %s", download.ErrInvalidDownload, destination, other)
	}
	item := download.Item{
		ID: id, URL: p.req.URL, Destination: destination, Status: download.StatusQueued,
		Priority: p.req.Priority, Connections: p.req.Connections, SpeedLimit: p.req.SpeedLimit,
		Checksum: strings.TrimSpace(p.req.Checksum), Headers: p.req.Headers,
		CreatedAt: now, UpdatedAt: now, WebsiteSession: p.req.WebsiteSession,
	}
	created, err := persist(ctx, item)
	if err != nil || !created {
		return download.Item{}, err
	}
	m.reserved.set(id, destination, f)
	m.commit(item, false)
	m.log.Info("download added", "id", id)
	m.signal()
	return m.tasks[id].item, nil
}

func validateURL(rawURL string) error {
	if rawURL == "" {
		return errors.New("download URL is required")
	}
	u, err := url.ParseRequestURI(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("download URL must be an absolute http or https URL")
	}
	return nil
}

// validateOptions checks per-download options, clamping nothing.
func validateOptions(priority, conns int, speedLimit int64) error {
	switch {
	case priority < download.PriorityLow || priority > download.PriorityHigh:
		return fmt.Errorf("priority must be %d, %d, or %d", download.PriorityLow, download.PriorityNormal, download.PriorityHigh)
	case conns < 0 || conns > settings.MaxConnections:
		return fmt.Errorf("connections must be in [1, %d], or 0 for the default", settings.MaxConnections)
	case speedLimit < 0:
		return errors.New("speed limit cannot be negative")
	}
	return nil
}

func (m *Manager) inspectWithin(timeout time.Duration) inspector {
	return func(ctx context.Context, rawURL string, headers http.Header) (download.Remote, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return m.runner.Inspect(ctx, rawURL, headers)
	}
}

func remoteName(rawURL string, remote download.Remote) string {
	if remote.URL == "" {
		remote.URL = rawURL
	}
	name := fileName(remote.Filename, remote.URL)
	// An HLS playlist is saved as the MPEG-TS stream it describes.
	if hls.Detect(remote.ContentType, remote.URL, nil) {
		name = strings.TrimSuffix(name, filepath.Ext(name)) + ".ts"
	}
	return name
}

// headers merges the site's headers and credentials with the download's own.
func (m *Manager) headers(host string, own map[string]string) http.Header {
	h := m.Settings().HeadersFor(host)
	for name, value := range own {
		h.Set(name, value)
	}
	return h
}

func hostOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// limitOf converts bytes per second to a limiter rate; 0 is unlimited.
func limitOf(bytesPerSecond int64) rate.Limit {
	if bytesPerSecond <= 0 {
		return rate.Inf
	}
	return rate.Limit(bytesPerSecond)
}

func newID() (string, error) {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", fmt.Errorf("create download ID: %w", err)
	}
	return hex.EncodeToString(data[:]), nil
}
