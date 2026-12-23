package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/amemiya02/nimget/internal/batch"
	"github.com/amemiya02/nimget/internal/client"
	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/engine"
	"github.com/amemiya02/nimget/internal/logging"
	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/netproxy"
	"github.com/amemiya02/nimget/internal/power"
	"github.com/amemiya02/nimget/internal/queuefile"
	"github.com/amemiya02/nimget/internal/service"
	"github.com/amemiya02/nimget/internal/settings"
	"github.com/spf13/cobra"
	"golang.org/x/time/rate"
)

type headerFlags []string

func (h *headerFlags) String() string { return strings.Join(*h, ", ") }
func (h *headerFlags) Type() string   { return "header" }

func (h *headerFlags) Set(value string) error {
	if !strings.Contains(value, ":") {
		return fmt.Errorf("header must use 'Name: value' syntax")
	}
	*h = append(*h, value)
	return nil
}

// values returns the headers by canonical name.
func (h headerFlags) values() (map[string]string, error) {
	out := make(map[string]string, len(h))
	for _, raw := range h {
		name, value, _ := strings.Cut(raw, ":")
		name, value = http.CanonicalHeaderKey(strings.TrimSpace(name)), strings.TrimSpace(value)
		if err := settings.ValidateHeader(name, value); err != nil {
			return nil, err
		}
		out[name] = value
	}
	return out, nil
}

// Optionally set for local builds: -X main.version=... -X main.commit=... -X main.date=...
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

type cliConfig struct {
	address   string
	tokenFile string
}

func main() {
	log.SetFlags(0)
	cfg := &cliConfig{address: "http://127.0.0.1:51000"}
	root := &cobra.Command{Use: "nimget", Short: "A local download manager", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().StringVar(&cfg.address, "address", cfg.address, "service base URL")
	root.PersistentFlags().StringVar(&cfg.tokenFile, "token-file", "", "service token file (default: in the nimget data directory)")
	root.AddCommand(
		newServiceCommand(cfg),
		newAddCommand(cfg),
		newListCommand(cfg),
		newIDCommand(cfg, "pause", "Pause downloads", (*client.Client).Pause),
		newIDCommand(cfg, "resume", "Resume paused downloads", (*client.Client).Resume),
		newIDCommand(cfg, "retry", "Retry failed downloads, or skip the wait before an automatic retry", (*client.Client).Retry),
		newIDCommand(cfg, "restart", "Start downloads over whose link returns another file or a web page, discarding their partial data", (*client.Client).Restart),
		newSetCommand(cfg),
		newDeleteCommand(cfg),
		newSettingsCommand(cfg),
		newExportCommand(cfg),
		newImportCommand(cfg),
		newDownloadCommand(),
		newVersionCommand(),
	)
	if err := root.Execute(); err != nil {
		log.Fatal(err)
	}
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "nimget %s (commit %s, built %s)\n", version, commit, date)
		},
	}
}

func newServiceCommand(cfg *cliConfig) *cobra.Command {
	var address, database, logLevel string
	var roots []string
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Run the background download service",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var level slog.Level
			if err := level.UnmarshalText([]byte(logLevel)); err != nil {
				return fmt.Errorf("invalid --log-level: %w", err)
			}
			if database == "" {
				var err error
				if database, err = service.DefaultDatabasePath(); err != nil {
					return err
				}
			}
			svc, err := service.New(service.Config{
				Address: address, DatabasePath: database, TokenPath: cfg.tokenFile,
				DownloadRoots: roots, Logger: logging.New(cmd.ErrOrStderr(), level),
			})
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := svc.Start(ctx); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "nimget service listening on %s\n", svc.Address())
			return svc.Wait()
		},
	}
	cmd.Flags().StringVar(&address, "listen", "127.0.0.1:51000", "loopback address for the service")
	cmd.Flags().StringVar(&database, "database", "", "SQLite database path")
	cmd.Flags().StringArrayVar(&roots, "download-root", nil, "directory downloads may be written under; repeatable (default: ~/Downloads)")
	cmd.Flags().StringVar(&logLevel, "log-level", "info", "log level: debug, info, warn, or error")
	return cmd
}

func (cfg *cliConfig) client() (*client.Client, error) {
	path := cfg.tokenFile
	if path == "" {
		var err error
		if path, err = service.DefaultTokenPath(); err != nil {
			return nil, err
		}
	}
	token, err := service.ReadToken(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no service token at %s; start the service with 'nimget service' first", path)
	}
	if err != nil {
		return nil, err
	}
	return client.New(cfg.address, token, nil), nil
}

func newAddCommand(cfg *cliConfig) *cobra.Command {
	var dir, priority, speed, checksum string
	var connections int
	var headers headerFlags
	var isBatch bool
	cmd := &cobra.Command{
		Use:   "add URL [OUTPUT]",
		Short: "Queue a download in the service",
		Long: "Queue a download in the service. Without OUTPUT the file name comes from the server\n" +
			"and the file goes to --dir, or to a category folder under the download root.\n" +
			"For a magnet link, use --dir to choose the save directory. The torrent names the output.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := cfg.client()
			if err != nil {
				return err
			}
			req := download.Request{URL: args[0], Connections: connections, Checksum: checksum}
			if req.Priority, err = parsePriority(priority); err != nil {
				return err
			}
			if req.SpeedLimit, err = parseSpeed(speed); err != nil {
				return err
			}
			if req.Headers, err = headers.values(); err != nil {
				return err
			}
			// The service runs in another working directory.
			if len(args) == 2 {
				if req.Destination, err = filepath.Abs(args[1]); err != nil {
					return err
				}
			}
			if dir != "" {
				if req.Directory, err = filepath.Abs(dir); err != nil {
					return err
				}
			}
			if !isBatch {
				item, err := c.Add(cmd.Context(), req)
				if err != nil {
					return err
				}
				return writeJSON(cmd, item)
			}
			if req.Destination != "" {
				return errors.New("--batch names files from the server; use --dir instead of OUTPUT")
			}
			urls, err := batch.Expand(req.URL)
			if err != nil {
				return err
			}
			reqs := make([]download.Request, len(urls))
			for i, u := range urls {
				reqs[i] = req
				reqs[i].URL = u
			}
			return addAll(cmd, c, reqs, nil, func(item download.Item) error { return writeJSON(cmd, item) })
		},
	}
	cmd.Flags().BoolVar(&isBatch, "batch", false, "treat URL as a pattern: [1-10], [01-10], [a-z], [0-100:5], {a,b}")
	cmd.Flags().StringVar(&dir, "dir", "", "save directory for a web or magnet download")
	cmd.Flags().StringVar(&priority, "priority", "normal", "low, normal, or high")
	cmd.Flags().IntVar(&connections, "connections", 0, "connections, 1-32 (default: site or global setting)")
	cmd.Flags().StringVar(&speed, "speed-limit", "0", "speed limit in bytes per second, with K, M, or G suffix; 0 for none")
	cmd.Flags().StringVar(&checksum, "checksum", "", "expected digest as algo:hex (sha256, sha512, sha1, md5)")
	cmd.Flags().Var(&headers, "header", "request header, such as a cookie; repeatable")
	return cmd
}

// addAll queues reqs except the skipped ones and calls added for every item. It
// lists the entries that were not added, without their links, which may contain
// secrets, and fails if there are any.
func addAll(cmd *cobra.Command, c *client.Client, reqs []download.Request, skipped map[int]bool, added func(download.Item) error) error {
	// A call of this size shows progress and stays well below the limit of the
	// service, 16 MiB. One request has at most 1 MiB there.
	const perCall, callBytes = 500, 8 << 20
	var unsent []int
	for i := range reqs {
		if !skipped[i] {
			unsent = append(unsent, i)
		}
	}
	refused := slices.Collect(maps.Keys(skipped))
	var failure error
	for failure == nil && len(unsent) > 0 {
		var call []download.Request
		size := 0
		for _, entry := range unsent[:min(perCall, len(unsent))] {
			data, err := json.Marshal(reqs[entry])
			if err != nil {
				return err
			}
			if size += len(data) + 1; size > callBytes && len(call) > 0 {
				break
			}
			call = append(call, reqs[entry])
		}
		sent := unsent[:len(call)]
		items, err := c.AddAll(cmd.Context(), call)
		if errors.Is(err, client.ErrNoReply) {
			fmt.Fprintf(cmd.ErrOrStderr(), "Entries %s: May have been added. Check the queue before adding them again.\n", ranges(sent))
		}
		if err != nil {
			failure = err
			if !errors.Is(err, client.ErrNoReply) {
				break
			}
		}
		unsent = unsent[len(sent):]
		for i, item := range items {
			if item.ID == "" {
				refused = append(refused, sent[i])
			} else if err := added(item); err != nil {
				failure = err
			}
		}
	}
	if len(unsent) > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "Entries %s: Not sent.\n", ranges(unsent))
	}
	slices.Sort(refused)
	for _, entry := range refused {
		fmt.Fprintf(cmd.ErrOrStderr(), "Entry %d: Check the link, destination, and download options.\n", entry+1)
	}
	if failure == nil && len(refused) > 0 {
		failure = fmt.Errorf("%d of %d downloads were not added", len(refused), len(reqs))
	}
	return failure
}

// ranges writes ascending indexes as entry numbers, such as "1-4, 6".
func ranges(indexes []int) string {
	var parts []string
	for i := 0; i < len(indexes); {
		first := i
		for i++; i < len(indexes) && indexes[i] == indexes[i-1]+1; i++ {
		}
		part := strconv.Itoa(indexes[first] + 1)
		if i-first > 1 {
			part += "-" + strconv.Itoa(indexes[i-1]+1)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}

func newExportCommand(cfg *cliConfig) *cobra.Command {
	var includeSources bool
	cmd := &cobra.Command{
		Use:   "export [FILE]",
		Short: "Write an unfinished queue summary to a file or standard output",
		Long:  "Write an unfinished queue summary. --include-source-urls saves exact source URLs and destinations to a file. They may contain credentials. Headers and website sessions are always omitted.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			toStdout := len(args) == 0 || args[0] == "-"
			if includeSources && toStdout {
				return errors.New("--include-source-urls requires a named output file")
			}
			c, err := cfg.client()
			if err != nil {
				return err
			}
			items, err := c.List(cmd.Context())
			if err != nil {
				return err
			}
			encode := queuefile.ExportSummary
			if includeSources {
				encode = queuefile.ExportSources
			}
			data, err := encode(items)
			if err != nil {
				return err
			}
			if toStdout {
				_, err = cmd.OutOrStdout().Write(append(data, '\n'))
				return err
			}
			return queuefile.Write(args[0], data)
		},
	}
	cmd.Flags().BoolVar(&includeSources, "include-source-urls", false, "back up exact source URLs to a named file (may include credentials)")
	return cmd
}

func newImportCommand(cfg *cliConfig) *cobra.Command {
	var allowLegacyURLs bool
	cmd := &cobra.Command{
		Use:   "import FILE",
		Short: "Queue downloads from a source URL backup or a list of links ('-' for standard input)",
		Long:  "Queue downloads from a source URL backup or a list of links. Older queue exports may contain incomplete links. Review the links before importing older queue files with --allow-legacy-urls.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var data []byte
			var err error
			if args[0] == "-" {
				data, err = io.ReadAll(cmd.InOrStdin())
			} else {
				data, err = os.ReadFile(args[0])
			}
			if err != nil {
				return errors.New("could not read queue file")
			}
			decode := queuefile.Import
			if allowLegacyURLs {
				decode = queuefile.ImportLegacyURLs
			}
			reqs, err := decode(data)
			if errors.Is(err, queuefile.ErrLegacyURLs) {
				return errors.New("older queue files may contain incomplete links; review the links, then use --allow-legacy-urls to import them")
			}
			if err != nil {
				return err
			}
			c, err := cfg.client()
			if err != nil {
				return err
			}
			magnets := make(map[int]bool) // a queue file holds web downloads only
			for i, req := range reqs {
				if magnet.IsLink(strings.TrimSpace(req.URL)) {
					magnets[i] = true
				}
			}
			count := 0
			err = addAll(cmd, c, reqs, magnets, func(download.Item) error { count++; return nil })
			_, printErr := fmt.Fprintf(cmd.OutOrStdout(), "Added %d of %d downloads.\n", count, len(reqs))
			return errors.Join(err, printErr)
		},
	}
	cmd.Flags().BoolVar(&allowLegacyURLs, "allow-legacy-urls", false, "import an older queue file after reviewing its source URLs")
	return cmd
}

func newSetCommand(cfg *cliConfig) *cobra.Command {
	var priority, speed string
	var connections int
	var allowDirect bool
	cmd := &cobra.Command{
		Use:   "set ID",
		Short: "Change a download's options or direct BitTorrent consent",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := cfg.client()
			if err != nil {
				return err
			}
			var patch download.Patch
			if cmd.Flags().Changed("priority") {
				p, err := parsePriority(priority)
				if err != nil {
					return err
				}
				patch.Priority = &p
			}
			if cmd.Flags().Changed("speed-limit") {
				limit, err := parseSpeed(speed)
				if err != nil {
					return err
				}
				patch.SpeedLimit = &limit
			}
			if cmd.Flags().Changed("connections") {
				patch.Connections = &connections
			}
			if cmd.Flags().Changed("allow-direct") {
				patch.DirectConnectionAllowed = &allowDirect
			}
			return c.Update(cmd.Context(), args[0], patch)
		},
	}
	cmd.Flags().StringVar(&priority, "priority", "", "low, normal, or high")
	cmd.Flags().IntVar(&connections, "connections", 0, "connections, 1-32; 0 for the default")
	cmd.Flags().StringVar(&speed, "speed-limit", "", "speed limit in bytes per second, with K, M, or G suffix; 0 for none")
	cmd.Flags().BoolVar(&allowDirect, "allow-direct", false, "allow direct BitTorrent connections for this task while a proxy is active (use --allow-direct=false to revoke)")
	return cmd
}

func newSettingsCommand(cfg *cliConfig) *cobra.Command {
	cmd := &cobra.Command{Use: "settings", Short: "Show or replace the service settings"}
	cmd.AddCommand(&cobra.Command{
		Use:   "get",
		Short: "Print the settings as JSON",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := cfg.client()
			if err != nil {
				return err
			}
			s, err := c.Settings(cmd.Context())
			if err != nil {
				return err
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(s)
		},
	}, &cobra.Command{
		Use:   "set FILE",
		Short: "Replace the settings with a JSON file ('-' for standard input)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := cfg.client()
			if err != nil {
				return err
			}
			var in io.Reader = cmd.InOrStdin()
			if args[0] != "-" {
				f, err := os.Open(args[0])
				if err != nil {
					return err
				}
				defer f.Close()
				in = f
			}
			var s settings.Settings
			dec := json.NewDecoder(in)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&s); err != nil {
				return fmt.Errorf("parse settings: %w", err)
			}
			saved, err := c.PutSettings(cmd.Context(), s)
			if err != nil {
				return err
			}
			return writeJSON(cmd, saved)
		},
	})
	return cmd
}

func parsePriority(value string) (int, error) {
	switch strings.ToLower(value) {
	case "low":
		return download.PriorityLow, nil
	case "", "normal":
		return download.PriorityNormal, nil
	case "high":
		return download.PriorityHigh, nil
	}
	return 0, fmt.Errorf("priority must be low, normal, or high, got %q", value)
}

// parseSpeed reads bytes per second with an optional binary K, M, or G suffix.
func parseSpeed(value string) (int64, error) {
	value = strings.TrimSpace(strings.ToUpper(value))
	value = strings.TrimSuffix(strings.TrimSuffix(value, "/S"), "B")
	shift := 0
	if n := len(value); n > 0 {
		if i := strings.IndexByte("KMG", value[n-1]); i >= 0 {
			shift, value = 10*(i+1), value[:n-1]
		}
	}
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return 0, fmt.Errorf("invalid speed %q; use for example 500K or 2M", value)
	}
	scaled := n * float64(int64(1)<<shift)
	if math.IsInf(scaled, 0) || scaled >= float64(math.MaxInt64) {
		return 0, fmt.Errorf("speed %q is too large", value)
	}
	return int64(scaled), nil
}

func newListCommand(cfg *cliConfig) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List service downloads: a table on a terminal, JSON otherwise",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := cfg.client()
			if err != nil {
				return err
			}
			items, err := c.List(cmd.Context())
			if err != nil {
				return err
			}
			if asJSON || !isTerminal(cmd.OutOrStdout()) {
				return writeJSON(cmd, items)
			}
			return writeTable(cmd.OutOrStdout(), items)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON on a terminal too")
	return cmd
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func writeTable(w io.Writer, items []download.Item) error {
	// Names and errors can hold text from a server, which must not move the
	// cursor or color the terminal.
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return ' '
			}
			return r
		}, s)
	}
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "ID\tSTATUS\tDONE\tSIZE\tNAME\tERROR")
	for _, item := range items {
		status, done, size := string(item.Status), formatBytes(item.Completed), "?"
		if item.Phase != "" {
			status += " (" + string(item.Phase) + ")"
		}
		if !item.RetryAt.IsZero() {
			status += " until " + item.RetryAt.Local().Format(time.TimeOnly)
		}
		if item.Total > 0 {
			done, size = fmt.Sprintf("%d%%", item.Completed*100/item.Total), formatBytes(item.Total)
		}
		name := filepath.Base(cmp.Or(item.Destination, item.Name, "?"))
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", item.ID, status, done, size, clean(name), clean(item.Error))
	}
	return table.Flush()
}

// newIDCommand runs one command on every given download. A download that
// rejects it does not hold up the others.
func newIDCommand(cfg *cliConfig, name, short string, run func(*client.Client, context.Context, string) error) *cobra.Command {
	return &cobra.Command{
		Use:   name + " ID...",
		Short: short,
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, ids []string) error {
			c, err := cfg.client()
			if err != nil {
				return err
			}
			var errs []error
			for _, id := range ids {
				if err := run(c, cmd.Context(), id); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", id, err))
				}
			}
			return errors.Join(errs...)
		},
	}
}

func newDeleteCommand(cfg *cliConfig) *cobra.Command {
	var removeFiles bool
	cmd := newIDCommand(cfg, "delete", "Delete downloads from the queue, stopping them first",
		func(c *client.Client, ctx context.Context, id string) error { return c.Delete(ctx, id, removeFiles) })
	cmd.Flags().BoolVar(&removeFiles, "files", false, "also remove partial data and, for completed downloads, the file")
	return cmd
}

func newDownloadCommand() *cobra.Command {
	var connections, attempts int
	var minSplitMiB int64
	var stallTimeout time.Duration
	var checksum, resumeKey, speed, proxy string
	var overwrite bool
	var headers headerFlags
	cmd := &cobra.Command{
		Use:   "download URL OUTPUT",
		Short: "Download a file directly without the service",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			values, err := headers.values()
			if err != nil {
				return err
			}
			h := make(http.Header)
			for name, value := range values {
				h.Set(name, value)
			}
			limit, err := parseSpeed(speed)
			if err != nil {
				return err
			}
			var limiters []*rate.Limiter
			if limit > 0 {
				limiters = append(limiters, rate.NewLimiter(rate.Limit(limit), 256<<10))
			}
			proxyCfg := netproxy.Config{Mode: netproxy.Mode(proxy)}
			if strings.Contains(proxy, "://") {
				proxyCfg = netproxy.Config{Mode: netproxy.ModeManual, URL: proxy}
			}
			if err := proxyCfg.Validate(); err != nil {
				return err
			}
			e, err := engine.New(engine.Config{
				Connections: connections, MinSplitSize: minSplitMiB << 20, MaxAttempts: attempts,
				StallTimeout: stallTimeout, Headers: h, Checksum: checksum, ResumeKey: resumeKey, Overwrite: overwrite,
				Limiters: limiters, Proxy: netproxy.Func(func() netproxy.Config { return proxyCfg }),
			})
			if err != nil {
				return err
			}
			if maySleep, err := power.KeepAwake("NimGet is downloading"); err == nil {
				defer maySleep()
			}
			var lastLineLen int
			err = e.Download(cmd.Context(), args[0], args[1], func(p engine.Progress) {
				line := formatBytes(p.Completed) + " / " + formatBytes(p.Total)
				if p.Total > 0 {
					line = fmt.Sprintf("%6.2f%%  %s", float64(p.Completed)*100/float64(p.Total), line)
				}
				padding := ""
				if lastLineLen > len(line) {
					padding = strings.Repeat(" ", lastLineLen-len(line))
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "\r%s%s", line, padding)
				lastLineLen = len(line)
			})
			if lastLineLen > 0 {
				fmt.Fprintln(cmd.ErrOrStderr())
			}
			if errors.Is(err, download.ErrRestartRequired) {
				err = fmt.Errorf("%w (to start over, delete %[2]s.part and %[2]s.part.meta, or %[2]s.hls)", err, args[1])
			}
			return err
		},
	}
	cmd.Flags().IntVar(&connections, "connections", 8, "parallel connections, at most 32")
	cmd.Flags().Int64Var(&minSplitMiB, "min-split-mib", 1, "smallest range in MiB handed to one connection")
	cmd.Flags().IntVar(&attempts, "attempts", 5, "consecutive failed requests without progress before giving up")
	cmd.Flags().DurationVar(&stallTimeout, "stall-timeout", 30*time.Second, "fail a connection that receives no bytes for this long")
	cmd.Flags().StringVar(&checksum, "checksum", "", "expected digest as algo:hex (sha256, sha512, sha1, md5)")
	cmd.Flags().StringVar(&resumeKey, "resume-key", "", "stable resume identity for expiring signed URLs")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "replace an existing destination")
	cmd.Flags().Var(&headers, "header", "request header; repeatable, for example --header 'Authorization: Bearer ...'")
	cmd.Flags().StringVar(&speed, "speed-limit", "0", "speed limit in bytes per second, with K, M, or G suffix; 0 for none")
	cmd.Flags().StringVar(&proxy, "proxy", "system", "system, none, or a proxy URL (http://, https://, socks5://)")
	return cmd
}

func writeJSON(cmd *cobra.Command, value any) error {
	return json.NewEncoder(cmd.OutOrStdout()).Encode(value)
}

func formatBytes(n int64) string {
	if n < 0 {
		return "?"
	}
	const unit = 1024
	if n < unit {
		return strconv.FormatInt(n, 10) + " B"
	}
	div, exp := int64(unit), 0
	for value := n / unit; value >= unit && exp < 5; value /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
