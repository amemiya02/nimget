// Package store persists service state.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/secrets"
	"github.com/amemiya02/nimget/internal/settings"
	_ "modernc.org/sqlite"
)

var ErrNotFound = download.ErrNotFound

type SQLite struct {
	db     *sql.DB
	sealer *secrets.Sealer

	stmtGet            *sql.Stmt
	stmtCreate         *sql.Stmt
	stmtUpdate         *sql.Stmt
	stmtUpdateProgress *sql.Stmt
	stmtDelete         *sql.Stmt
}

// timestampLayout uses fixed-width 9-digit UTC nanoseconds so SQLite TEXT
// sorting (ORDER BY created_at, id) always matches chronological time.Compare.
// time.RFC3339Nano strips trailing fractional zeros (e.g. ".12345Z" vs
// ".123451Z"), where ASCII 'Z' > '1' would invert chronological order.
const timestampLayout = "2006-01-02T15:04:05.000000000Z"

// sqliteDSN constructs a SQLite URI with pragmas intact even if path contains
// URI-special characters such as '#', '%', or '?'.
func sqliteDSN(path string) string {
	const pragmas = "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)"
	if path == ":memory:" || strings.HasPrefix(path, "file:") {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		return path + sep + pragmas
	}
	slashed := filepath.ToSlash(path)
	if !strings.ContainsAny(slashed, "?#%") {
		return path + "?" + pragmas
	}
	u := &url.URL{Scheme: "file", RawQuery: pragmas}
	switch {
	case len(slashed) >= 3 && ((slashed[0] >= 'A' && slashed[0] <= 'Z') || (slashed[0] >= 'a' && slashed[0] <= 'z')) && slashed[1] == ':' && slashed[2] == '/':
		// Windows drive-letter path (e.g. C:/dir#1/queue.db) must have an empty
		// URI authority (file:///C:/dir%231/queue.db), not file://C:/...
		u.Path = "/" + slashed
	case strings.HasPrefix(slashed, "/"):
		// POSIX absolute (/dir#1/queue.db) or Windows UNC (//server/share/dir#1/queue.db).
		u.Path = slashed
	default:
		// Relative path (dir#1/queue.db) -> file:dir%231/queue.db with no authority.
		u.OmitHost = true
		u.Path = slashed
	}
	return u.String()
}

// Open opens the database, sealing request headers and site credentials with
// sealer; a nil sealer stores them in plain text (tests only).
func Open(path string, sealer *secrets.Sealer) (*SQLite, error) {
	// Pragmas in the DSN apply to every connection the pool opens. WAL with
	// synchronous=NORMAL stays durable across application crashes; only an OS
	// crash can lose the last transactions, which a resume re-downloads.
	dsn := sqliteDSN(path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open SQLite database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := migrate(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &SQLite{db: db, sealer: sealer}
	if err := s.prepareStatements(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func (s *SQLite) prepareStatements() error {
	stmts := []struct {
		dst   **sql.Stmt
		query string
	}{
		{&s.stmtGet, `SELECT ` + itemColumns + `, magnet_metadata FROM downloads WHERE id = ?`},
		{&s.stmtCreate, insertDownloadSQL},
		{&s.stmtUpdate, updateDownloadSQL},
		{&s.stmtUpdateProgress, `UPDATE downloads SET completed = ?, total = ? WHERE id = ? AND status = ?`},
		{&s.stmtDelete, `DELETE FROM downloads WHERE id = ?`},
	}
	for _, st := range stmts {
		prepared, err := s.db.Prepare(st.query)
		if err != nil {
			return fmt.Errorf("prepare SQLite statement: %w", err)
		}
		*st.dst = prepared
	}
	return nil
}

// migrations run in order; PRAGMA user_version records how many have run.
var migrations = []string{
	`CREATE TABLE IF NOT EXISTS downloads (
    id TEXT PRIMARY KEY,
    url TEXT NOT NULL,
    destination TEXT NOT NULL,
    status TEXT NOT NULL,
    completed INTEGER NOT NULL DEFAULT 0,
    total INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS downloads_created_at ON downloads(created_at, id);`,
	`ALTER TABLE downloads ADD COLUMN priority INTEGER NOT NULL DEFAULT 0;
ALTER TABLE downloads ADD COLUMN connections INTEGER NOT NULL DEFAULT 0;
ALTER TABLE downloads ADD COLUMN speed_limit INTEGER NOT NULL DEFAULT 0;
ALTER TABLE downloads ADD COLUMN checksum TEXT NOT NULL DEFAULT '';
ALTER TABLE downloads ADD COLUMN headers TEXT NOT NULL DEFAULT '';
CREATE TABLE settings (id INTEGER PRIMARY KEY CHECK (id = 1), value TEXT NOT NULL);`,
	`ALTER TABLE settings ADD COLUMN secrets TEXT NOT NULL DEFAULT '';`,
	`CREATE TABLE extension_pairings (
    id TEXT PRIMARY KEY,
    token_digest BLOB NOT NULL UNIQUE CHECK (length(token_digest) = 32),
    browser TEXT NOT NULL CHECK (browser IN ('chrome', 'edge')),
    status TEXT NOT NULL CHECK (status IN ('awaiting-approval', 'connected', 'denied', 'revoked')),
    code TEXT NOT NULL,
    requested_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);`,
	`ALTER TABLE downloads ADD COLUMN recovery TEXT NOT NULL DEFAULT '';`,
	`CREATE TABLE extension_handoffs (
    pairing_id TEXT NOT NULL REFERENCES extension_pairings(id),
    handoff_id TEXT NOT NULL,
    request_digest BLOB NOT NULL CHECK (length(request_digest) = 32),
    task_id TEXT NOT NULL,
    PRIMARY KEY (pairing_id, handoff_id)
) WITHOUT ROWID;`,
	`ALTER TABLE downloads ADD COLUMN failure TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE downloads ADD COLUMN website_session TEXT NOT NULL DEFAULT '';
ALTER TABLE extension_handoffs ADD COLUMN website_session_persistence TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE downloads ADD COLUMN source_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE downloads ADD COLUMN phase TEXT NOT NULL DEFAULT '';
ALTER TABLE downloads ADD COLUMN name TEXT NOT NULL DEFAULT '';
ALTER TABLE downloads ADD COLUMN magnet_state TEXT NOT NULL DEFAULT '';
ALTER TABLE downloads ADD COLUMN magnet_trackers TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE downloads ADD COLUMN magnet_metadata BLOB;`,
	`CREATE INDEX IF NOT EXISTS downloads_status_created_at ON downloads(status, created_at, id);
CREATE INDEX IF NOT EXISTS downloads_source_kind_status ON downloads(source_kind, status, created_at, id);`,
}

func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this nimget (%d)", version, len(migrations))
	}
	for i := version; i < len(migrations); i++ {
		tx, err := db.Begin()
		if err != nil {
			return fmt.Errorf("migrate SQLite database: %w", err)
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migrate SQLite database to version %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record schema version %d: %w", i+1, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migrate SQLite database to version %d: %w", i+1, err)
		}
	}
	return nil
}

func (s *SQLite) Close() error {
	for _, st := range []*sql.Stmt{
		s.stmtGet, s.stmtCreate, s.stmtUpdate, s.stmtUpdateProgress, s.stmtDelete,
	} {
		if st != nil {
			_ = st.Close()
		}
	}
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("close SQLite database: %w", err)
	}
	return nil
}

func (s *SQLite) Create(ctx context.Context, item download.Item) error {
	return s.create(ctx, s.stmtCreate, item)
}

func (s *SQLite) create(ctx context.Context, stmt *sql.Stmt, item download.Item) error {
	headers, err := s.encodeHeaders(item.Headers)
	if err != nil {
		return err
	}
	websiteSession, err := s.encodeWebsiteSession(item.WebsiteSession)
	if err != nil {
		return err
	}
	magnetState, err := encodeMagnetState(item)
	if err != nil {
		return err
	}
	trackers, err := s.encodeMagnetTrackers(item.Magnet)
	if err != nil {
		return err
	}
	ctx, err = settled(ctx)
	if err != nil {
		return err
	}
	if _, err := stmt.ExecContext(ctx, item.ID, item.URL, item.Destination, item.Status,
		item.Completed, item.Total, item.Error, item.Priority, item.Connections, item.SpeedLimit, item.Checksum, headers,
		item.CreatedAt.UTC().Format(timestampLayout), item.UpdatedAt.UTC().Format(timestampLayout), item.Recovery, item.Failure, websiteSession,
		item.SourceKind, item.Phase, item.Name, magnetState, trackers); err != nil {
		return fmt.Errorf("create download %s: %w", item.ID, err)
	}
	return nil
}

const itemColumns = `id, url, destination, status, completed, total, error, priority, connections, speed_limit, checksum, headers,
created_at, updated_at, recovery, failure, website_session, source_kind, phase, name, magnet_state, magnet_trackers`

const publicItemColumns = `id, url, destination, status, completed, total, error, priority, connections, speed_limit, checksum,
created_at, updated_at, recovery, failure, source_kind, phase, name, magnet_state`

const insertDownloadSQL = `INSERT INTO downloads (` + itemColumns + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

const updateDownloadSQL = `UPDATE downloads SET url = ?, destination = ?, status = ?, completed = ?, total = ?, error = ?,
priority = ?, connections = ?, speed_limit = ?, checksum = ?, updated_at = ?, recovery = ?, failure = ?,
headers = COALESCE(?, headers), website_session = COALESCE(?, website_session),
source_kind = ?, phase = ?, name = ?, magnet_state = ?, magnet_metadata = COALESCE(?, magnet_metadata) WHERE id = ?`

func (s *SQLite) Get(ctx context.Context, id string) (download.Item, error) {
	item, err := s.scanItem(s.stmtGet.QueryRowContext(ctx, id))
	if errors.Is(err, sql.ErrNoRows) {
		return download.Item{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return download.Item{}, fmt.Errorf("get download %s: %w", id, err)
	}
	return item, nil
}

// List returns all downloads, oldest first, without decrypting the sealed
// values (headers, website sessions, and tracker hints).
func (s *SQLite) List(ctx context.Context) ([]download.Item, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+publicItemColumns+` FROM downloads ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list downloads: %w", err)
	}
	defer rows.Close()
	var items []download.Item
	for rows.Next() {
		item, err := s.scanPublicItem(rows)
		if err != nil {
			return nil, fmt.Errorf("list downloads: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list downloads: %w", err)
	}
	return items, nil
}

// settled lets a write finish once it has begun. SQLite may commit although the
// context ends at the last moment, and the driver then reports the end of the
// context: the caller would believe that a stored change was never made.
func settled(ctx context.Context) (context.Context, error) {
	return context.WithoutCancel(ctx), ctx.Err()
}

// inTx runs fn in one transaction, so that it changes all rows or none.
func (s *SQLite) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	ctx, err := settled(ctx)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Update keeps sealed headers intact even when this process cannot open them.
func (s *SQLite) Update(ctx context.Context, items ...download.Item) error {
	if len(items) == 1 {
		return s.update(ctx, s.stmtUpdate, items[0], nil, nil)
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		stmt := tx.StmtContext(ctx, s.stmtUpdate)
		for _, item := range items {
			if err := s.update(ctx, stmt, item, nil, nil); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateWithHeaders also clears the previous browser session, which the
// user-supplied request context replaces.
func (s *SQLite) UpdateWithHeaders(ctx context.Context, item download.Item) error {
	headers, err := s.encodeHeaders(item.Headers)
	if err != nil {
		return err
	}
	return s.update(ctx, s.stmtUpdate, item, &headers, nil)
}

func (s *SQLite) update(ctx context.Context, stmt *sql.Stmt, item download.Item, headers *string, metadata []byte) error {
	magnetState, err := encodeMagnetState(item)
	if err != nil {
		return err
	}
	var websiteSession *string
	if headers != nil || item.Status == download.StatusCompleted {
		websiteSession = new(string)
	}
	ctx, err = settled(ctx)
	if err != nil {
		return err
	}
	result, err := stmt.ExecContext(ctx, item.URL, item.Destination, item.Status, item.Completed,
		item.Total, item.Error, item.Priority, item.Connections, item.SpeedLimit, item.Checksum,
		item.UpdatedAt.UTC().Format(timestampLayout), item.Recovery, item.Failure, headers, websiteSession,
		item.SourceKind, item.Phase, item.Name, magnetState, metadata, item.ID)
	if err != nil {
		return fmt.Errorf("update download %s: %w", item.ID, err)
	}
	return affected(result, item.ID)
}

func affected(result sql.Result, id string) error {
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count updated download %s: %w", id, err)
	}
	if rows == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return nil
}

func (s *SQLite) UpdateProgress(ctx context.Context, id string, completed, total int64) error {
	if _, err := s.stmtUpdateProgress.ExecContext(ctx, completed, total, id, download.StatusRunning); err != nil {
		return fmt.Errorf("update download progress %s: %w", id, err)
	}
	return nil
}

func (s *SQLite) Delete(ctx context.Context, ids ...string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		stmt := tx.StmtContext(ctx, s.stmtDelete)
		for _, id := range ids {
			result, err := stmt.ExecContext(ctx, id)
			if err != nil {
				return fmt.Errorf("delete download %s: %w", id, err)
			}
			if err := affected(result, id); err != nil {
				return err
			}
		}
		return nil
	})
}

type scanner interface {
	Scan(...any) error
}

func (s *SQLite) hydrateItem(item *download.Item, createdAt, updatedAt, magnetState, trackers string, metadata []byte) error {
	if magnetState != "" {
		source, err := s.decodeMagnet(magnetState, trackers)
		if err != nil {
			return err
		}
		item.Magnet = source.Magnet
		item.DirectConnectionAllowed = source.DirectConnectionAllowed
		if item.Magnet != nil {
			item.Directory = item.Magnet.Directory
			item.Magnet.Metadata = metadata
			item.DuplicateOf = item.Magnet.DuplicateOf
		}
	}
	var err error
	if item.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return fmt.Errorf("parse created_at: %w", err)
	}
	if item.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt); err != nil {
		return fmt.Errorf("parse updated_at: %w", err)
	}
	return nil
}

func (s *SQLite) scanItem(row scanner) (download.Item, error) {
	var item download.Item
	var headers, createdAt, updatedAt, websiteSession, magnetState, trackers string
	var metadata []byte
	if err := row.Scan(&item.ID, &item.URL, &item.Destination, &item.Status, &item.Completed,
		&item.Total, &item.Error, &item.Priority, &item.Connections, &item.SpeedLimit, &item.Checksum, &headers,
		&createdAt, &updatedAt, &item.Recovery, &item.Failure, &websiteSession,
		&item.SourceKind, &item.Phase, &item.Name, &magnetState, &trackers, &metadata); err != nil {
		return download.Item{}, err
	}
	if headers != "" {
		var err error
		if item.Headers, err = s.decodeHeaders(headers); err != nil {
			return download.Item{}, err
		}
	}
	if websiteSession != "" {
		var err error
		if item.WebsiteSession, err = s.decodeWebsiteSession(websiteSession); err != nil {
			return download.Item{}, err
		}
		item.WebsiteSessionUnavailable = item.WebsiteSession == nil
	}
	if err := s.hydrateItem(&item, createdAt, updatedAt, magnetState, trackers, metadata); err != nil {
		return download.Item{}, err
	}
	return item, nil
}

func (s *SQLite) scanPublicItem(row scanner) (download.Item, error) {
	var item download.Item
	var createdAt, updatedAt, magnetState string
	if err := row.Scan(&item.ID, &item.URL, &item.Destination, &item.Status, &item.Completed,
		&item.Total, &item.Error, &item.Priority, &item.Connections, &item.SpeedLimit, &item.Checksum,
		&createdAt, &updatedAt, &item.Recovery, &item.Failure,
		&item.SourceKind, &item.Phase, &item.Name, &magnetState); err != nil {
		return download.Item{}, err
	}
	if err := s.hydrateItem(&item, createdAt, updatedAt, magnetState, "", nil); err != nil {
		return download.Item{}, err
	}
	return item, nil
}

func (s *SQLite) seal(plain string) (string, error) {
	if s.sealer == nil {
		return plain, nil
	}
	return s.sealer.Seal(plain)
}

// open reverses seal. A value sealed under a key that is gone, as after a
// restart without an OS keyring, reads as empty: the download then asks for
// its credentials again (DESIGN.md 7).
func (s *SQLite) open(value string) (string, error) {
	if s.sealer == nil || value == "" {
		return value, nil
	}
	plain, err := s.sealer.Open(value)
	if errors.Is(err, secrets.ErrUnreadable) {
		return "", nil
	}
	return plain, err
}

func (s *SQLite) sealJSON(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return s.seal(string(data))
}

func openJSON[T any](s *SQLite, value string, parseErr func(error) error) (T, bool, error) {
	var out T
	plain, err := s.open(value)
	if err != nil || plain == "" {
		return out, false, err
	}
	if err := json.Unmarshal([]byte(plain), &out); err != nil {
		return out, false, parseErr(err)
	}
	return out, true, nil
}

// encodeHeaders stores request headers as sealed JSON.
func (s *SQLite) encodeHeaders(h map[string]string) (string, error) {
	if len(h) == 0 {
		return "", nil
	}
	return s.sealJSON(h)
}

func (s *SQLite) decodeHeaders(value string) (map[string]string, error) {
	h, _, err := openJSON[map[string]string](s, value, func(err error) error {
		return fmt.Errorf("parse headers: %w", err)
	})
	return h, err
}

// sealedSettings is the sealed part of the settings: site headers and
// passwords by site index, and the proxy URL, which may carry credentials.
type sealedSettings struct {
	Sites    []siteSecret `json:"sites"`
	ProxyURL string       `json:"proxyURL,omitempty"`
}

type siteSecret struct {
	Headers  map[string]string `json:"headers,omitempty"`
	Password string            `json:"password,omitempty"`
}

func (s *SQLite) LoadSettings(ctx context.Context) (settings.Settings, bool, error) {
	var value, sealed string
	err := s.db.QueryRowContext(ctx, `SELECT value, secrets FROM settings WHERE id = 1`).Scan(&value, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return settings.Settings{}, false, nil
	}
	if err != nil {
		return settings.Settings{}, false, fmt.Errorf("load settings: %w", err)
	}
	// Start from the defaults so fields added later get sensible values.
	out := settings.Default()
	if err := json.Unmarshal([]byte(value), &out); err != nil {
		return settings.Settings{}, false, fmt.Errorf("parse settings: %w", err)
	}
	plain, err := s.open(sealed)
	if err != nil {
		return settings.Settings{}, false, err
	}
	if plain != "" {
		var secret sealedSettings
		if strings.HasPrefix(plain, "[") { // v0.3 stored the site list alone
			err = json.Unmarshal([]byte(plain), &secret.Sites)
		} else {
			err = json.Unmarshal([]byte(plain), &secret)
		}
		if err != nil {
			return settings.Settings{}, false, fmt.Errorf("parse sealed settings: %w", err)
		}
		for i := range out.Sites {
			if i < len(secret.Sites) {
				out.Sites[i].Headers, out.Sites[i].Password = secret.Sites[i].Headers, secret.Sites[i].Password
			}
		}
		if secret.ProxyURL != "" {
			out.Proxy.URL = secret.ProxyURL
		}
	}
	return out, true, nil
}

// SaveSettings stores the settings with site headers, site passwords, and
// the proxy URL sealed apart from the readable document. Sealed settings
// this process cannot open are kept with the site rules they belong to.
func (s *SQLite) SaveSettings(ctx context.Context, value settings.Settings) error {
	value.Sites = append([]settings.Site(nil), value.Sites...)
	secret := sealedSettings{Sites: make([]siteSecret, len(value.Sites)), ProxyURL: value.Proxy.URL}
	for i := range value.Sites {
		secret.Sites[i] = siteSecret{Headers: value.Sites[i].Headers, Password: value.Sites[i].Password}
		value.Sites[i].Headers, value.Sites[i].Password = nil, ""
	}
	value.Proxy.URL = ""
	doc, err := json.Marshal(value)
	if err != nil {
		return err
	}
	secretJSON, err := json.Marshal(secret)
	if err != nil {
		return err
	}
	sealed, err := s.seal(string(secretJSON))
	if err != nil {
		return err
	}
	ctx, err = settled(ctx)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var storedDoc, stored string
	err = tx.QueryRowContext(ctx, `SELECT value, secrets FROM settings WHERE id = 1`).Scan(&storedDoc, &stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("load settings: %w", err)
	}
	if !s.readable(stored) {
		var previous settings.Settings
		if err := json.Unmarshal([]byte(storedDoc), &previous); err != nil {
			return fmt.Errorf("parse saved settings: %w", err)
		}
		hasSiteSecrets := slices.ContainsFunc(secret.Sites, func(site siteSecret) bool {
			return site.Password != "" || len(site.Headers) > 0
		})
		// The saved secrets are indexed by rule position. Keep them only
		// alongside the same rules, and reject secrets we cannot persist.
		if !reflect.DeepEqual(value.Sites, previous.Sites) || hasSiteSecrets || secret.ProxyURL != "" {
			return fmt.Errorf("%w: saved credentials are unavailable; restart NimGet with access to credential storage before editing site rules or the proxy URL", download.ErrInvalidSettings)
		}
		sealed = stored
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO settings (id, value, secrets) VALUES (1, ?, ?)
ON CONFLICT(id) DO UPDATE SET value = excluded.value, secrets = excluded.secrets`, string(doc), sealed); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}
	return tx.Commit()
}

// readable reports whether a stored value can be opened with this key.
func (s *SQLite) readable(value string) bool {
	if s.sealer == nil || value == "" {
		return true
	}
	_, err := s.sealer.Open(value)
	return !errors.Is(err, secrets.ErrUnreadable)
}
