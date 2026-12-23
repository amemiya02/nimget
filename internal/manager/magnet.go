package manager

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/amemiya02/nimget/internal/diskspace"
	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/partialfile"
	"github.com/amemiya02/nimget/internal/settings"
)

func (m *Manager) addMagnet(ctx context.Context, req download.Request) (download.Item, error) {
	invalid := func(err error) (download.Item, error) {
		return download.Item{}, fmt.Errorf("%w: %w", download.ErrInvalidDownload, err)
	}
	source, name, publicURL, err := magnet.Parse(strings.TrimSpace(req.URL))
	if err != nil {
		return invalid(err)
	}
	if req.Destination != "" {
		return invalid(errors.New("choose a save directory for a magnet download; its file name comes from the torrent"))
	}
	if req.Connections != 0 || req.SpeedLimit != 0 || req.Checksum != "" || len(req.Headers) != 0 || req.WebsiteSession != nil {
		return invalid(errors.New("connections, per-download speed, checksums, and request headers apply only to web downloads"))
	}
	if err := validateOptions(req.Priority, req.Connections, req.SpeedLimit); err != nil {
		return invalid(err)
	}
	dir := strings.TrimSpace(req.Directory)
	if dir == "" {
		dir = m.roots[0]
	}
	if !filepath.IsAbs(dir) {
		return invalid(errors.New("directory must be an absolute path"))
	}
	dir = filepath.Clean(dir)
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.confineMagnetDirectory(dir); err != nil {
		return invalid(err)
	}
	for _, t := range m.order {
		if !matchesMagnetClaim(t.item, source.TorrentIdentity) {
			continue
		}
		// Stored hints may have become unreadable after a keyring-less restart.
		// A fresh link restores discovery for subsequent attempts on this task.
		if len(source.Trackers) != 0 {
			if err := m.repo.UpdateMagnetTrackers(ctx, t.item.ID, source.Trackers); err != nil {
				return download.Item{}, err
			}
		}
		return t.view(), nil
	}
	id, err := newID()
	if err != nil {
		return download.Item{}, err
	}
	source.Directory = dir
	if name = sanitizeFilename(name); name == "" {
		name = source.PreferredHash()
	}
	now := m.addedAt()
	item := download.Item{
		ID: id, URL: publicURL, Name: name, Directory: dir, SourceKind: download.SourceMagnet, Magnet: &source,
		Status: download.StatusQueued, Priority: req.Priority, Total: -1, CreatedAt: now, UpdatedAt: now,
	}
	item.Phase = queuedMagnetPhase(item, m.proxied())
	if err := m.repo.Create(ctx, item); err != nil {
		return download.Item{}, err
	}
	m.commit(item, false)
	m.log.Info("magnet download added", "id", id)
	m.signal()
	return item, nil
}

func (m *Manager) confineMagnetDirectory(dir string) (string, error) {
	probe, err := m.confine(new(folders), filepath.Join(dir, ".nimget-directory-check"))
	if err != nil {
		return "", err
	}
	return resolveExisting(filepath.Dir(probe))
}

// startMagnet launches a queued magnet that may use the network. The caller
// holds m.mu.
func (m *Manager) startMagnet(ctx context.Context, t *task, _ settings.Settings, now time.Time) error {
	sealed, err := m.repo.Get(ctx, t.item.ID)
	if err != nil {
		return err
	}
	item := t.item
	item.Status, item.Phase = download.StatusRunning, download.PhaseMetadata
	item.UpdatedAt, item.Completed = now.UTC(), 0
	clearFailure(&item)
	if err := m.update(ctx, item); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	m.claim(t, &job{cancel: cancel})
	m.log.Info("magnet download started", "id", item.ID)
	m.wg.Go(func() {
		err := m.runMagnet(ctx, t, sealed)
		m.finish(t, err, ctx.Err() != nil)
	})
	return nil
}

// runMagnet downloads and publishes item, the stored row with its trackers
// and metadata.
func (m *Manager) runMagnet(ctx context.Context, t *task, item download.Item) error {
	if item.Magnet == nil {
		return errors.New("saved magnet download is missing its source")
	}
	j := t.job
	var name string
	var out magnetOutput
	var payload magnet.StagedPayload
	var manifest magnet.Manifest
	defer func() { out.close() }()
	err := m.magnets.Run(ctx, *item.Magnet,
		func(verified download.TorrentIdentity) error {
			return m.reconcileMagnetIdentity(ctx, t, verified)
		},
		func(verified magnet.Manifest, metadata []byte) (magnet.StagedPayload, error) {
			name = sanitizeFilename(verified.Name)
			if name == "" {
				name = item.Magnet.PreferredHash()
			}
			var entries []download.MagnetEntry
			if verified.Directory {
				if verified.Name != "" && !validMagnetComponent(verified.Name) {
					return nil, &download.MagnetError{Reason: download.FailureMagnetMetadataInvalid, Err: errors.New("torrent metadata contains an unsafe output directory name")}
				}
				var err error
				entries, err = magnetDirectoryEntries(verified)
				if err != nil {
					return nil, err
				}
			} else {
				for _, file := range verified.Files {
					if file.Pad {
						continue
					}
					for _, component := range file.Path {
						if !validMagnetComponent(component) {
							return nil, &download.MagnetError{Reason: download.FailureMagnetMetadataInvalid, Err: errors.New("torrent metadata contains unsafe output paths")}
						}
					}
				}
			}
			var err error
			out, payload, err = m.prepareMagnet(ctx, t, name, verified, entries, metadata)
			manifest = verified
			return payload, err
		},
		func(phase download.Phase, progress download.Progress) {
			m.reportMagnet(ctx, t, j, phase, progress)
		},
		func(metadata []byte) error {
			return m.checkpointMagnetMetadata(t, metadata)
		},
		func() error {
			return m.publishMagnet(ctx, t, out.root, out.stage, name, manifest, item.URL)
		})
	if payload != nil {
		t.untouched = ""
		if payload.Untouched() {
			t.untouched = out.stage.Name
		}
	}
	return err
}

// magnetOutput is what a running magnet holds until its files are in place.
type magnetOutput struct {
	root  *os.Root
	stage download.MagnetObject
	space *magnetSpace
}

func (o *magnetOutput) close() {
	if o.space != nil && o.space.release != nil {
		o.space.release()
	}
	if o.root != nil {
		_ = o.root.Close()
	}
}

// magnetSpace claims the disk space that the staged files of a magnet lack.
type magnetSpace struct {
	dir     string
	total   int64
	job     *job
	missing atomic.Int64 // when the files were last measured
	release func()
}

// claim sets how many bytes the files lack, and reports download.ErrDiskSpace
// if the disk has no room for them. Later calls only correct the number.
func (s *magnetSpace) claim(missing int64) (err error) {
	s.missing.Store(missing)
	if s.release == nil {
		s.release, err = diskspace.Claim(s.dir, func() int64 {
			return min(s.missing.Load(), s.total-s.job.completed.Load())
		})
	}
	return err
}

// prepareMagnet reserves the output name and the disk space, and opens the
// staged payload. Creating thousands of files takes a while, so only the
// bookkeeping holds the lock.
func (m *Manager) prepareMagnet(ctx context.Context, t *task, name string, manifest magnet.Manifest, entries []download.MagnetEntry, metadata []byte) (out magnetOutput, payload magnet.StagedPayload, err error) {
	item, dir, err := m.reserveMagnet(ctx, t, name, entries)
	if err != nil {
		return out, nil, err
	}
	var stage *download.MagnetObject
	var fresh bool
	defer func() {
		if err == nil {
			return
		}
		if payload != nil {
			_ = payload.Close()
		}
		if fresh {
			_ = removeMagnetObject(context.WithoutCancel(ctx), out.root, stage)
		}
		out.close()
		out, payload = magnetOutput{}, nil
		m.mu.Lock()
		m.reserved.set(item.ID, t.item.Destination, new(folders))
		m.mu.Unlock()
	}()
	if item.Magnet.Stage == nil {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return out, nil, err
		}
	}
	out.space = &magnetSpace{dir: dir, total: manifest.Total, job: t.job}
	out.root, err = os.OpenRoot(dir)
	if err != nil {
		return out, nil, err
	}
	if manifest.Directory {
		payload, stage, fresh, err = openMagnetDirectoryStage(out.root, item.Magnet.Stage, manifest, entries, out.space, t.untouched)
	} else {
		payload, stage, fresh, err = openMagnetStage(out.root, item.Magnet.Stage, manifest, out.space, t.untouched)
	}
	if err != nil {
		return out, nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return out, payload, err
	}
	destination := item.Destination
	item = t.view()
	source := *item.Magnet
	source.Stage, source.Metadata = stage, metadata
	item.Magnet = &source
	item.Destination, item.Name, item.Total = destination, filepath.Base(destination), manifest.Total
	item.Phase, item.UpdatedAt = download.PhaseWaitingPeers, m.opts.Now().UTC()
	if err := m.repo.UpdateMagnetCheckpoint(ctx, item); err != nil {
		return out, payload, err
	}
	t.job.total.Store(manifest.Total)
	m.commit(item, false)
	out.stage = *stage
	return out, payload, nil
}

// reserveMagnet returns the task with its destination chosen and reserved, and
// the resolved save directory.
func (m *Manager) reserveMagnet(ctx context.Context, t *task, name string, entries []download.MagnetEntry) (download.Item, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item := t.item
	if err := ctx.Err(); err != nil {
		return item, "", err
	}
	dir, err := m.confineMagnetDirectory(item.Directory)
	if err != nil {
		return item, "", err
	}
	if item.Destination == "" {
		if item.Destination, err = m.magnetDestination(item.ID, dir, name); err != nil {
			return item, "", err
		}
	}
	if err := confineMagnetEntries(item.Destination, entries); err != nil {
		return item, "", err
	}
	m.reserved.set(item.ID, item.Destination, new(folders))
	return item, dir, nil
}

func openMagnetStage(root *os.Root, stage *download.MagnetObject, manifest magnet.Manifest, space *magnetSpace, untouched string) (magnet.StagedPayload, *download.MagnetObject, bool, error) {
	rootID, err := partialfile.RootIdentity(root)
	if err != nil {
		return nil, nil, false, err
	}
	if stage != nil {
		if rootID != stage.RootID {
			return nil, nil, false, errors.New("the magnet save directory changed; restore it and retry")
		}
		file, object, err := partialfile.OpenRooted(root, stage.Name, true, false)
		if err == nil {
			if object.ID != stage.ID {
				file.Close()
				return nil, nil, false, errors.New("the staged magnet file was replaced; move the replacement aside and retry")
			}
			info, err := file.Stat()
			if err == nil {
				err = space.claim(diskspace.Missing(file, space.total))
			}
			if err == nil {
				err = diskspace.Allocate(file, space.total)
			}
			if err != nil {
				file.Close()
				return nil, nil, false, err
			}
			_ = space.claim(diskspace.Missing(file, space.total))
			// Earlier versions left the file empty until the first byte came.
			recheck := info.Size() != 0 && stage.Name != untouched
			return magnet.NewFileStorage(manifest, file, recheck), stage, false, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, false, err
		}
	}
	if err := space.claim(space.total); err != nil {
		return nil, nil, false, err
	}
	name := ".nimget-magnet-" + rand.Text() + ".part"
	file, object, err := partialfile.OpenRooted(root, name, true, true)
	if err != nil {
		return nil, nil, false, err
	}
	if err := errors.Join(diskspace.Allocate(file, space.total), partialfile.SyncRoot(root)); err != nil {
		file.Close()
		_ = root.Remove(name)
		return nil, nil, false, err
	}
	_ = space.claim(diskspace.Missing(file, space.total))
	stage = &download.MagnetObject{RootID: rootID, Name: name, ID: object.ID}
	return magnet.NewFileStorage(manifest, file, false), stage, true, nil
}

func (m *Manager) checkpointMagnetMetadata(t *task, metadata []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	item := t.view()
	source := *item.Magnet
	source.Metadata = metadata
	item.Magnet = &source
	return m.repo.UpdateMagnetCheckpoint(context.Background(), item)
}

// magnetDestination chooses a free output name in dir, a resolved directory.
// The caller holds m.mu, so a web download cannot take the same name.
func (m *Manager) magnetDestination(id, dir, name string) (string, error) {
	if m.reserved.around(dir, id) != "" {
		return "", download.ErrDestinationBusy
	}
	dest, err := m.reserved.freeName(dir, dir, name, id)
	if err != nil {
		return "", err
	}
	return m.confine(new(folders), dest)
}

func (m *Manager) reportMagnet(ctx context.Context, t *task, j *job, phase download.Phase, progress download.Progress) {
	m.report(j, progress)
	m.mu.Lock()
	defer m.mu.Unlock()
	if t.item.Status != download.StatusRunning || t.item.Phase == phase {
		return
	}
	item := t.view()
	item.Phase, item.UpdatedAt = phase, m.opts.Now().UTC()
	if err := m.update(ctx, item); err != nil && ctx.Err() == nil {
		// The transfer reports this phase again on each progress tick, so
		// keep the previous phase in memory until a write succeeds.
		m.log.Error("record magnet phase", "id", item.ID, "phase", phase, "err", err)
	}
}
