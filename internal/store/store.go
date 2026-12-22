package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
	sqlite "modernc.org/sqlite"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
	"github.com/kaktusss123/zavod-next/migrations"
)

const (
	sqliteConstraintUnique     = 2067
	sqliteConstraintPrimaryKey = 1555
	sqliteConstraintForeignKey = 787

	opCreateSession  = "create_session"
	opSubmitInput    = "submit_input"
	opEnqueueMessage = "enqueue_message"
	opRespondDialog  = "respond_dialog"
)

var (
	_ domain.Store         = (*Store)(nil)
	_ domain.AuthPeerStore = (*Store)(nil)
)

// Option configures Store creation in Open.
type Option func(*openConfig)

type openConfig struct {
	nodeID     string
	nodeEpoch  string
	maxReaders int
	clock      func() time.Time
}

// WithNodeID sets the initial node_id used when initializing a fresh database.
func WithNodeID(id string) Option {
	return func(c *openConfig) {
		c.nodeID = id
	}
}

// WithNodeEpoch sets the initial node_epoch used when initializing a fresh database.
func WithNodeEpoch(epoch string) Option {
	return func(c *openConfig) {
		c.nodeEpoch = epoch
	}
}

// WithMaxReaders overrides the reader pool size (default max(4, NumCPU)).
func WithMaxReaders(n int) Option {
	return func(c *openConfig) {
		if n > 0 {
			c.maxReaders = n
		}
	}
}

// WithClock overrides the clock used for timestamps (primarily for tests).
func WithClock(fn func() time.Time) Option {
	return func(c *openConfig) {
		if fn != nil {
			c.clock = fn
		}
	}
}

// Store is the SQLite WAL persistence adapter implementing domain.Store and domain.AuthPeerStore.
type Store struct {
	writer                *sql.DB
	readers               *sql.DB
	historyReaders        *sql.DB
	historySpoolBytes     atomic.Int64
	hasCRQs               atomic.Bool
	isMemoryDB            bool
	lastUserWriteUnixNano atomic.Int64
	reclaimPending        atomic.Bool
	clock                 func() time.Time
	intakeKeyPath         string

	compactMu              sync.Mutex
	compactQueue           []string
	compactPending         map[string]struct{}
	compactWake            chan struct{}
	compactCancel          context.CancelFunc
	compactDone            chan struct{}
	compactClosed          bool
	maintCfg               StorageMaintenanceConfig
	coldArchiveAgeOverride *time.Duration
	maintStartedAt         time.Time

	// sealCommitMu serializes ReadSessionHistory reader registration with
	// sealing/cold-archive transaction commits so compaction never mutates
	// chunks or prunes stream_events under an active paginated history read.
	sealCommitMu       sync.Mutex
	activeHistoryReads map[string]int
	deferredCompact    map[string]struct{}
}

// Open opens a SQLite WAL database with separated 1-writer and N-reader pools,
// runs embedded Goose migrations, and ensures node_meta is initialized.
func Open(ctx context.Context, path string, opts ...Option) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: empty database path", domain.ErrBadRequest)
	}

	cfg := openConfig{
		maxReaders: max(4, runtime.NumCPU()),
		clock:      func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	writerDSN, readerDSN, err := buildDSNs(path)
	if err != nil {
		return nil, err
	}

	writerDB, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		return nil, fmt.Errorf("open writer db: %w", err)
	}
	writerDB.SetMaxOpenConns(1)
	writerDB.SetMaxIdleConns(1)
	writerDB.SetConnMaxLifetime(0)

	if err := writerDB.PingContext(ctx); err != nil {
		_ = writerDB.Close()
		return nil, fmt.Errorf("ping writer db: %w", err)
	}

	if err := runMigrations(ctx, writerDB); err != nil {
		_ = writerDB.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}

	s := &Store{
		writer:        writerDB,
		isMemoryDB:    path == ":memory:",
		clock:         cfg.clock,
		intakeKeyPath: path + ".intake-key",
	}

	if err := s.initNodeMeta(ctx, cfg.nodeID, cfg.nodeEpoch); err != nil {
		_ = writerDB.Close()
		return nil, fmt.Errorf("init node meta: %w", err)
	}
	if err := s.backfillSessionResults(ctx); err != nil {
		_ = writerDB.Close()
		return nil, fmt.Errorf("backfill session results: %w", err)
	}

	readerDB, err := sql.Open("sqlite", readerDSN)
	if err != nil {
		_ = writerDB.Close()
		return nil, fmt.Errorf("open reader db: %w", err)
	}
	readerDB.SetMaxOpenConns(cfg.maxReaders)
	readerDB.SetMaxIdleConns(cfg.maxReaders)
	readerDB.SetConnMaxLifetime(0)

	if err := readerDB.PingContext(ctx); err != nil {
		_ = readerDB.Close()
		_ = writerDB.Close()
		return nil, fmt.Errorf("ping reader db: %w", err)
	}

	s.readers = readerDB
	historyReaders, err := sql.Open("sqlite", readerDSN)
	if err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("open history reader db: %w", err)
	}
	// Reserve ordinary read capacity while histories capture their baseline
	// or read event pages. Acknowledgements never hold these connections.
	historyReaders.SetMaxOpenConns(2)
	historyReaders.SetMaxIdleConns(2)
	s.historyReaders = historyReaders
	var hasCRQRows int
	if err := s.readers.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM session_crqs)").Scan(&hasCRQRows); err == nil && hasCRQRows != 0 {
		s.hasCRQs.Store(true)
	}
	return s, nil
}

// Close closes all SQLite connection pools.
func (s *Store) Close() error {
	s.stopBackgroundHistoryCompaction()
	var errs []error
	if s.historyReaders != nil {
		if err := s.historyReaders.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close history readers: %w", err))
		}
	}
	if s.readers != nil {
		if err := s.readers.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close readers: %w", err))
		}
	}
	if s.writer != nil {
		if err := s.writer.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close writer: %w", err))
		}
	}
	return errors.Join(errs...)
}

// CurrentSchemaVersion returns the highest applied Goose migration version recorded in SQLite.
func (s *Store) CurrentSchemaVersion(ctx context.Context) (int64, error) {
	var version int64
	err := s.readers.QueryRowContext(
		ctx,
		"SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version WHERE is_applied = 1",
	).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("read current schema version: %w", err)
	}
	return version, nil
}

// NodeMeta returns the persistent node identity and epoch metadata.
func (s *Store) NodeMeta(ctx context.Context) (domain.NodeMeta, error) {
	q := db.New(s.readers)
	row, err := q.GetNodeMeta(ctx)
	if err != nil {
		return domain.NodeMeta{}, fmt.Errorf("get node meta: %w", err)
	}
	createdAt, err := parseTime(row.CreatedAt)
	if err != nil {
		return domain.NodeMeta{}, fmt.Errorf("parse node_meta created_at: %w", err)
	}
	return domain.NodeMeta{
		NodeID:    row.NodeID,
		NodeEpoch: row.NodeEpoch,
		CreatedAt: createdAt,
	}, nil
}

func (s *Store) initNodeMeta(ctx context.Context, nodeID, nodeEpoch string) error {
	if nodeID == "" {
		nodeID = uuid.NewString()
	}
	if nodeEpoch == "" {
		nodeEpoch = uuid.NewString()
	}
	return s.withWriterTx(ctx, func(q *db.Queries) error {
		return q.InitNodeMeta(ctx, db.InitNodeMetaParams{
			NodeID:    nodeID,
			NodeEpoch: nodeEpoch,
			CreatedAt: formatTime(s.now()),
		})
	})
}

func (s *Store) now() time.Time {
	return s.clock().UTC()
}

func (s *Store) withWriterTx(ctx context.Context, fn func(q *db.Queries) error) error {
	return s.withWriterTxSQL(ctx, func(_ *sql.Tx, q *db.Queries) error {
		return fn(q)
	})
}

func (s *Store) withWriterTxSQL(ctx context.Context, fn func(tx *sql.Tx, q *db.Queries) error) error {
	if err := s.withMaintenanceWriterTxSQL(ctx, fn); err != nil {
		return err
	}
	s.noteUserWrite()
	return nil
}

// withMaintenanceWriterTxSQL commits a writer transaction without updating the
// user-write idle timestamp so background sealing/cold-archive sweeps do not
// indefinitely postpone idle-window SQLite reclamation.
func (s *Store) withMaintenanceWriterTxSQL(ctx context.Context, fn func(tx *sql.Tx, q *db.Queries) error) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin write tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if err := fn(tx, db.New(tx)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit write tx: %w", err)
	}
	return nil
}

func (s *Store) withReaderTx(ctx context.Context, fn func(q *db.Queries) error) error {
	return s.withReaderTxSQL(ctx, func(_ *sql.Tx, q *db.Queries) error {
		return fn(q)
	})
}

func (s *Store) withReaderTxSQL(ctx context.Context, fn func(tx *sql.Tx, q *db.Queries) error) error {
	tx, err := s.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin read tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	return fn(tx, db.New(tx))
}

func (s *Store) appendEventTx(
	ctx context.Context,
	q *db.Queries,
	sessionID, streamID, turnID string,
	kind domain.StreamEventKind,
	payload any,
	createdAt time.Time,
) (domain.StreamEvent, error) {
	return s.appendEventWithSecretMetaTx(ctx, nil, q, sessionID, streamID, turnID, kind, payload, createdAt, "")
}

func (s *Store) appendEventWithSecretMetaTx(
	ctx context.Context,
	tx *sql.Tx,
	q *db.Queries,
	sessionID, streamID, turnID string,
	kind domain.StreamEventKind,
	payload any,
	createdAt time.Time,
	secretToolCallID string,
) (domain.StreamEvent, error) {
	seq, err := q.IncrementLastSeq(ctx)
	if err != nil {
		return domain.StreamEvent{}, fmt.Errorf("increment last seq: %w", err)
	}
	raw, err := marshalPayload(payload)
	if err != nil {
		return domain.StreamEvent{}, fmt.Errorf("marshal event payload: %w", err)
	}
	resolvedStream := resolveStreamID(sessionID, streamID)
	if createdAt.IsZero() {
		createdAt = s.now()
	}
	if secretToolCallID == "" {
		if err := q.InsertStreamEvent(ctx, db.InsertStreamEventParams{
			Seq:         seq,
			SessionID:   sessionID,
			StreamID:    resolvedStream,
			TurnID:      turnID,
			Kind:        string(kind),
			PayloadJson: string(raw),
			CreatedAt:   formatTime(createdAt),
		}); err != nil {
			return domain.StreamEvent{}, mapSQLiteErr(err, "insert stream event")
		}
	} else {
		if err := q.InsertSecretStreamEvent(ctx, db.InsertSecretStreamEventParams{
			Seq:              seq,
			SessionID:        sessionID,
			StreamID:         resolvedStream,
			TurnID:           turnID,
			Kind:             string(kind),
			PayloadJson:      string(raw),
			CreatedAt:        formatTime(createdAt),
			SecretToolCallID: secretToolCallID,
		}); err != nil {
			return domain.StreamEvent{}, mapSQLiteErr(err, "insert secret stream event")
		}
		invalidateThrough := int64(0)
		if seq > 0 {
			invalidateThrough = seq - 1
		}
		if err := q.UpsertSessionSecretMark(ctx, db.UpsertSessionSecretMarkParams{
			SessionID:            sessionID,
			StreamID:             resolvedStream,
			TurnID:               turnID,
			ToolCallID:           secretToolCallID,
			InvalidateThroughSeq: invalidateThrough,
		}); err != nil {
			return domain.StreamEvent{}, mapSQLiteErr(err, "upsert session secret mark")
		}
		if kind == domain.StreamEventKindToolCall {
			var tc struct {
				ChildStreamID string `json:"childStreamId"`
			}
			if json.Unmarshal(raw, &tc) == nil && tc.ChildStreamID != "" {
				if err := q.InsertSessionSecretChildStream(ctx, db.InsertSessionSecretChildStreamParams{
					SessionID:     sessionID,
					ChildStreamID: tc.ChildStreamID,
				}); err != nil {
					return domain.StreamEvent{}, mapSQLiteErr(err, "record secret child stream")
				}
			}
		}
		childIDs, err := q.ListChildStreamsByToolCallAddress(ctx, db.ListChildStreamsByToolCallAddressParams{
			StreamID:   resolvedStream,
			SessionID:  sessionID,
			TurnID:     turnID,
			ToolCallID: secretToolCallID,
		})
		if err != nil {
			return domain.StreamEvent{}, fmt.Errorf("list child streams for secret mark: %w", err)
		}
		for _, childID := range childIDs {
			if childID == "" {
				continue
			}
			if err := q.InsertSessionSecretChildStream(ctx, db.InsertSessionSecretChildStreamParams{
				SessionID:     sessionID,
				ChildStreamID: childID,
			}); err != nil {
				return domain.StreamEvent{}, mapSQLiteErr(err, "record secret child stream")
			}
		}
		if err := q.DeleteUnsealedSessionHistoryChunks(ctx, sessionID); err != nil {
			return domain.StreamEvent{}, mapSQLiteErr(err, "invalidate unsealed history chunks on secret mark")
		}
		if tx != nil {
			if err := s.redactSecretToolCallsInSealedChunksTx(ctx, tx, q, sessionID); err != nil {
				return domain.StreamEvent{}, fmt.Errorf("redact sealed history chunks on secret mark: %w", err)
			}
		}
	}

	ev := domain.StreamEvent{
		Seq:         seq,
		SessionID:   sessionID,
		StreamID:    resolvedStream,
		TurnID:      turnID,
		Kind:        kind,
		PayloadJSON: raw,
		CreatedAt:   createdAt.UTC(),
	}
	if kind == domain.StreamEventKindTurn {
		if err := recordScheduleTurnEventTx(ctx, q, ev); err != nil {
			return domain.StreamEvent{}, err
		}
	}
	if err := s.applyResultProjectionTx(ctx, q, ev); err != nil {
		return domain.StreamEvent{}, err
	}
	return ev, nil
}

func buildDSNs(path string) (writerDSN, readerDSN string, err error) {
	commonPragmas := "_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)"
	if path == ":memory:" {
		name := "zavod-mem-" + uuid.NewString()
		base := "file:" + name + "?mode=memory&cache=shared&" + commonPragmas
		return base + "&_txlock=immediate", base + "&_pragma=query_only(ON)", nil
	}

	if !strings.HasPrefix(path, "file:") {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
				return "", "", fmt.Errorf("create db directory %q: %w", dir, mkErr)
			}
		}
		u := &url.URL{
			Scheme: "file",
			Path:   filepath.ToSlash(path),
		}
		base := u.String() + "?" + commonPragmas + "&_pragma=journal_mode(WAL)"
		return base + "&_txlock=immediate", base + "&_pragma=query_only(ON)", nil
	}

	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	base := path + sep + commonPragmas + "&_pragma=journal_mode(WAL)"
	return base + "&_txlock=immediate", base + "&_pragma=query_only(ON)", nil
}

func newMigrationProvider(writerDB *sql.DB) (*goose.Provider, error) {
	return goose.NewProvider(
		goose.DialectSQLite3,
		writerDB,
		migrations.FS,
	)
}

func runMigrations(ctx context.Context, writerDB *sql.DB) error {
	provider, err := newMigrationProvider(writerDB)
	if err != nil {
		return fmt.Errorf("create goose provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply goose migrations: %w", err)
	}
	return nil
}

func rootStreamID(sessionID string) string {
	return sessionID + ":root"
}

func resolveStreamID(sessionID, streamID string) string {
	if streamID == "" || streamID == "root" {
		return rootStreamID(sessionID)
	}
	return streamID
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(raw string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func nullTimeToPtr(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid || ns.String == "" {
		return nil, nil
	}
	t, err := parseTime(ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func ptrTimeToNull(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: formatTime(*t), Valid: true}
}

func boolToInt64(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

func marshalPayload(payload any) (json.RawMessage, error) {
	if raw, ok := payload.(json.RawMessage); ok {
		if len(raw) == 0 {
			return json.RawMessage(`{}`), nil
		}
		return raw, nil
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

func normalizeJSONObject(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	return string(raw)
}

func marshalAttachments(items []domain.AttachmentRef) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func unmarshalAttachments(raw string) ([]domain.AttachmentRef, error) {
	if raw == "" || raw == "[]" || raw == "null" {
		return []domain.AttachmentRef{}, nil
	}
	var out []domain.AttachmentRef
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []domain.AttachmentRef{}
	}
	return out, nil
}

func isUniqueConstraintErr(err error) bool {
	var se *sqlite.Error
	if errors.As(err, &se) {
		code := se.Code()
		return code == sqliteConstraintUnique || code == sqliteConstraintPrimaryKey
	}
	return false
}

func isForeignKeyErr(err error) bool {
	var se *sqlite.Error
	if errors.As(err, &se) {
		return se.Code() == sqliteConstraintForeignKey
	}
	return false
}

func mapSQLiteErr(err error, op string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s: %w", op, domain.ErrNotFound)
	}
	if isUniqueConstraintErr(err) {
		return fmt.Errorf("%s: %w", op, domain.ErrConflict)
	}
	if isForeignKeyErr(err) {
		return fmt.Errorf("%s: %w", op, domain.ErrNotFound)
	}
	return fmt.Errorf("%s: %w", op, err)
}
