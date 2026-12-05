package pgcache

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
	"gorm.io/gorm"
)

const (
	defaultTableName     = "bifrost_shared_cache"
	defaultNotifyChannel = "bifrost_shared_cache_inv"
	defaultSweepInterval = time.Minute
)

// InvalidationKind classifies a cross-node cache invalidation event.
type InvalidationKind string

const (
	InvalidationSet          InvalidationKind = "set"
	InvalidationDelete       InvalidationKind = "del"
	InvalidationDeletePrefix InvalidationKind = "prefix"
	InvalidationFlushAll     InvalidationKind = "all"
)

// InvalidationEvent is broadcast over PostgreSQL LISTEN/NOTIFY when a node mutates shared cache keys.
type InvalidationEvent struct {
	Kind   InvalidationKind `json:"kind"`
	Key    string           `json:"key,omitempty"`
	NodeID string           `json:"node_id"`
}

type cachedEntry struct {
	value     []byte
	expiresAt int64 // Unix nanoseconds; 0 means no expiration.
}

type subscriberEntry struct {
	id uint64
	fn func(InvalidationEvent)
}

type options struct {
	live          *livestore.Store
	l1TableName   string
	logger        schemas.Logger
	nodeID        string
	tableName     string
	notifyChannel string
	sweepInterval time.Duration
	notifier      Notifier
	nowFn         func() time.Time
}

// Option customizes a pgcache.Store.
type Option func(*options)

// WithLiveStore attaches an L1 in-memory livestore.Table kept coherent by LISTEN/NOTIFY invalidations.
func WithLiveStore(live *livestore.Store, tableName string) Option {
	return func(o *options) {
		o.live = live
		if strings.TrimSpace(tableName) != "" {
			o.l1TableName = strings.TrimSpace(tableName)
		}
	}
}

// WithLogger configures the logger for background listener/sweeper warnings.
func WithLogger(logger schemas.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithNodeID overrides the generated unique node identifier (useful in multi-node tests).
func WithNodeID(nodeID string) Option {
	return func(o *options) {
		if strings.TrimSpace(nodeID) != "" {
			o.nodeID = strings.TrimSpace(nodeID)
		}
	}
}

// WithTableName configures the backing SQL table name (default "bifrost_shared_cache").
func WithTableName(tableName string) Option {
	return func(o *options) {
		if strings.TrimSpace(tableName) != "" {
			o.tableName = strings.TrimSpace(tableName)
		}
	}
}

// WithNotifyChannel configures the PostgreSQL LISTEN/NOTIFY channel (default "bifrost_shared_cache_inv").
func WithNotifyChannel(channel string) Option {
	return func(o *options) {
		if strings.TrimSpace(channel) != "" {
			o.notifyChannel = strings.TrimSpace(channel)
		}
	}
}

// WithSweepInterval sets how often expired SQL rows and L1 entries are cleaned up. Zero disables background sweeping.
func WithSweepInterval(interval time.Duration) Option {
	return func(o *options) { o.sweepInterval = interval }
}

// WithNotifier injects a custom Notifier (for example NewMemoryNotifier in tests).
func WithNotifier(notifier Notifier) Option {
	return func(o *options) { o.notifier = notifier }
}

// WithClock overrides the clock used for TTL calculation and expiration checks.
func WithClock(nowFn func() time.Time) Option {
	return func(o *options) {
		if nowFn != nil {
			o.nowFn = nowFn
		}
	}
}

// Store provides a pgredis-style PostgreSQL UNLOGGED TABLE shared cache with TTL, SetNX,
// optional livestore L1 read caching, background TTL sweeping, and LISTEN/NOTIFY invalidation.
type Store struct {
	db            *gorm.DB
	live          *livestore.Store
	l1            *livestore.Table[string, cachedEntry]
	l1TableName   string
	tableName     string
	notifyChannel string
	nodeID        string
	logger        schemas.Logger
	notifier      Notifier
	nowFn         func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	subMu     sync.Mutex
	nextSubID uint64
	subs      []subscriberEntry

	closeOnce sync.Once
}

func createTableSQL(dialect, tableName string) []string {
	quotedTable := quotePGIdentifier(tableName)
	idxName := quotePGIdentifier("idx_" + tableName + "_expires")
	if dialect == "postgres" {
		return []string{
			fmt.Sprintf(
				`CREATE UNLOGGED TABLE IF NOT EXISTS %s (
					cache_key TEXT PRIMARY KEY,
					value BYTEA NOT NULL,
					expires_at BIGINT NOT NULL DEFAULT 0,
					updated_at BIGINT NOT NULL DEFAULT 0
				)`,
				quotedTable,
			),
			fmt.Sprintf(
				`CREATE INDEX IF NOT EXISTS %s ON %s (expires_at) WHERE expires_at > 0`,
				idxName, quotedTable,
			),
		}
	}
	return []string{
		fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s (
				cache_key TEXT PRIMARY KEY,
				value BLOB NOT NULL,
				expires_at INTEGER NOT NULL DEFAULT 0,
				updated_at INTEGER NOT NULL DEFAULT 0
			)`,
			quotedTable,
		),
		fmt.Sprintf(
			`CREATE INDEX IF NOT EXISTS %s ON %s (expires_at)`,
			idxName, quotedTable,
		),
	}
}

// New initializes the shared cache table, optional L1 livestore table, background sweeper,
// and LISTEN/NOTIFY invalidation subscriber.
func New(ctx context.Context, db *gorm.DB, opts ...Option) (*Store, error) {
	if db == nil {
		return nil, errors.New("pgcache: database handle is required")
	}
	cfg := options{
		l1TableName:   "shared_cache_l1",
		tableName:     defaultTableName,
		notifyChannel: defaultNotifyChannel,
		sweepInterval: defaultSweepInterval,
		nodeID:        uuid.NewString(),
		nowFn:         time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if err := ValidateIdentifier(cfg.tableName); err != nil {
		return nil, fmt.Errorf("pgcache table: %w", err)
	}
	if err := ValidateIdentifier(cfg.notifyChannel); err != nil {
		return nil, fmt.Errorf("pgcache notify channel: %w", err)
	}
	for _, stmt := range createTableSQL(db.Dialector.Name(), cfg.tableName) {
		if err := db.WithContext(ctx).Exec(stmt).Error; err != nil {
			return nil, fmt.Errorf("pgcache: initialize schema: %w", err)
		}
	}

	var l1 *livestore.Table[string, cachedEntry]
	if cfg.live != nil {
		var err error
		l1, err = cfg.live.NewTable[string, cachedEntry](ctx, cfg.l1TableName)
		if err != nil {
			return nil, fmt.Errorf("pgcache: initialize L1 table %q: %w", cfg.l1TableName, err)
		}
	}

	notifier := cfg.notifier
	if notifier == nil {
		notifier = NewPGNotifier(db, cfg.logger)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	s := &Store{
		db:            db,
		live:          cfg.live,
		l1:            l1,
		l1TableName:   cfg.l1TableName,
		tableName:     cfg.tableName,
		notifyChannel: cfg.notifyChannel,
		nodeID:        cfg.nodeID,
		logger:        cfg.logger,
		notifier:      notifier,
		nowFn:         cfg.nowFn,
		ctx:           runCtx,
		cancel:        cancel,
	}

	if cfg.sweepInterval > 0 {
		s.wg.Add(1)
		go s.sweepLoop(cfg.sweepInterval)
	}
	if cfg.notifier != nil || db.Dialector.Name() == "postgres" {
		s.wg.Add(1)
		go s.listenLoop()
	}
	return s, nil
}

// NodeID returns this store instance's unique node identifier.
func (s *Store) NodeID() string {
	return s.nodeID
}

// Get fetches a non-expired value for key, checking L1 first if configured.
func (s *Store) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if s == nil {
		return nil, false, errors.New("pgcache: store is nil")
	}
	nowUnix := s.nowFn().UnixNano()
	if s.l1 != nil {
		if entry, ok := s.l1.Get(key); ok {
			if entry.expiresAt == 0 || nowUnix < entry.expiresAt {
				return cloneBytes(entry.value), true, nil
			}
			s.l1.Delete(key)
		}
	}

	var row struct {
		Value     []byte
		ExpiresAt int64
	}
	query := fmt.Sprintf(
		`SELECT value, expires_at FROM %s WHERE cache_key = ? AND (expires_at = 0 OR expires_at > ?)`,
		quotePGIdentifier(s.tableName),
	)
	err := s.db.WithContext(ctx).Raw(query, key, nowUnix).Row().Scan(&row.Value, &row.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("pgcache get %q: %w", key, err)
	}

	copied := cloneBytes(row.Value)
	if s.l1 != nil {
		s.l1.Put(key, cachedEntry{value: copied, expiresAt: row.ExpiresAt})
	}
	return cloneBytes(copied), true, nil
}

// Set stores value under key with an optional TTL (<= 0 means no expiration).
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if s == nil {
		return errors.New("pgcache: store is nil")
	}
	nowUnix := s.nowFn().UnixNano()
	expiresAt := computeExpiresAt(nowUnix, ttl)
	stored := cloneBytes(value)

	stmt := fmt.Sprintf(
		`INSERT INTO %s (cache_key, value, expires_at, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (cache_key) DO UPDATE SET
			value = EXCLUDED.value,
			expires_at = EXCLUDED.expires_at,
			updated_at = EXCLUDED.updated_at`,
		quotePGIdentifier(s.tableName),
	)
	if err := s.db.WithContext(ctx).Exec(stmt, key, stored, expiresAt, nowUnix).Error; err != nil {
		return fmt.Errorf("pgcache set %q: %w", key, err)
	}
	if s.l1 != nil {
		s.l1.Put(key, cachedEntry{value: cloneBytes(stored), expiresAt: expiresAt})
	}
	s.broadcast(ctx, InvalidationEvent{Kind: InvalidationSet, Key: key, NodeID: s.nodeID})
	return nil
}

// SetNX sets key to value only if key does not exist or has already expired.
func (s *Store) SetNX(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	if s == nil {
		return false, errors.New("pgcache: store is nil")
	}
	nowUnix := s.nowFn().UnixNano()
	expiresAt := computeExpiresAt(nowUnix, ttl)
	stored := cloneBytes(value)
	quoted := quotePGIdentifier(s.tableName)

	stmt := fmt.Sprintf(
		`INSERT INTO %s (cache_key, value, expires_at, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (cache_key) DO UPDATE SET
			value = EXCLUDED.value,
			expires_at = EXCLUDED.expires_at,
			updated_at = EXCLUDED.updated_at
		WHERE %s.expires_at > 0 AND %s.expires_at <= ?`,
		quoted, quoted, quoted,
	)
	res := s.db.WithContext(ctx).Exec(stmt, key, stored, expiresAt, nowUnix, nowUnix)
	if res.Error != nil {
		return false, fmt.Errorf("pgcache setnx %q: %w", key, res.Error)
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	if s.l1 != nil {
		s.l1.Put(key, cachedEntry{value: cloneBytes(stored), expiresAt: expiresAt})
	}
	s.broadcast(ctx, InvalidationEvent{Kind: InvalidationSet, Key: key, NodeID: s.nodeID})
	return true, nil
}

// Delete removes key from the backing table and L1, then notifies peer nodes.
func (s *Store) Delete(ctx context.Context, key string) error {
	if s == nil {
		return errors.New("pgcache: store is nil")
	}
	stmt := fmt.Sprintf(`DELETE FROM %s WHERE cache_key = ?`, quotePGIdentifier(s.tableName))
	if err := s.db.WithContext(ctx).Exec(stmt, key).Error; err != nil {
		return fmt.Errorf("pgcache delete %q: %w", key, err)
	}
	if s.l1 != nil {
		s.l1.Delete(key)
	}
	s.broadcast(ctx, InvalidationEvent{Kind: InvalidationDelete, Key: key, NodeID: s.nodeID})
	return nil
}

// DeletePrefix deletes all keys matching prefix from SQL and L1, then notifies peer nodes.
func (s *Store) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	if s == nil {
		return 0, errors.New("pgcache: store is nil")
	}
	pattern := escapeLikePrefix(prefix) + "%"
	stmt := fmt.Sprintf(`DELETE FROM %s WHERE cache_key LIKE ? ESCAPE '\'`, quotePGIdentifier(s.tableName))
	res := s.db.WithContext(ctx).Exec(stmt, pattern)
	if res.Error != nil {
		return 0, fmt.Errorf("pgcache delete prefix %q: %w", prefix, res.Error)
	}
	if s.l1 != nil {
		s.evictL1Prefix(prefix)
	}
	s.broadcast(ctx, InvalidationEvent{Kind: InvalidationDeletePrefix, Key: prefix, NodeID: s.nodeID})
	return res.RowsAffected, nil
}

// FlushAll deletes every key in the shared cache and clears L1 on all nodes.
func (s *Store) FlushAll(ctx context.Context) error {
	if s == nil {
		return errors.New("pgcache: store is nil")
	}
	stmt := fmt.Sprintf(`DELETE FROM %s`, quotePGIdentifier(s.tableName))
	if err := s.db.WithContext(ctx).Exec(stmt).Error; err != nil {
		return fmt.Errorf("pgcache flush all: %w", err)
	}
	if s.l1 != nil {
		s.l1.Flush()
	}
	s.broadcast(ctx, InvalidationEvent{Kind: InvalidationFlushAll, NodeID: s.nodeID})
	return nil
}

// SweepExpired deletes expired rows from the backing table and prunes expired L1 entries.
func (s *Store) SweepExpired(ctx context.Context) (int64, error) {
	if s == nil {
		return 0, errors.New("pgcache: store is nil")
	}
	nowUnix := s.nowFn().UnixNano()
	stmt := fmt.Sprintf(`DELETE FROM %s WHERE expires_at > 0 AND expires_at <= ?`, quotePGIdentifier(s.tableName))
	res := s.db.WithContext(ctx).Exec(stmt, nowUnix)
	if res.Error != nil {
		return 0, fmt.Errorf("pgcache sweep expired: %w", res.Error)
	}
	if s.l1 != nil {
		var expired []string
		s.l1.Range(func(k string, entry cachedEntry) bool {
			if entry.expiresAt > 0 && entry.expiresAt <= nowUnix {
				expired = append(expired, k)
			}
			return true
		})
		for _, k := range expired {
			s.l1.Delete(k)
		}
	}
	return res.RowsAffected, nil
}

// Subscribe registers fn to receive remote invalidation events (events from this node are filtered out).
// Calling the returned function unregisters the subscriber.
func (s *Store) Subscribe(fn func(InvalidationEvent)) func() {
	if s == nil || fn == nil {
		return func() {}
	}
	s.subMu.Lock()
	s.nextSubID++
	id := s.nextSubID
	s.subs = append(s.subs, subscriberEntry{id: id, fn: fn})
	s.subMu.Unlock()

	return func() {
		s.subMu.Lock()
		defer s.subMu.Unlock()
		for i, sub := range s.subs {
			if sub.id == id {
				s.subs = append(s.subs[:i], s.subs[i+1:]...)
				return
			}
		}
	}
}

// Close stops background sweeping/listening and drops the L1 table if one was created.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.cancel()
		s.wg.Wait()
		if s.live != nil && s.l1 != nil {
			_ = s.live.DropTable(context.Background(), s.l1TableName)
		}
	})
	return nil
}

func (s *Store) sweepLoop(interval time.Duration) {
	defer s.wg.Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			sweepCtx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
			_, err := s.SweepExpired(sweepCtx)
			cancel()
			if err != nil && s.logger != nil && s.ctx.Err() == nil {
				s.logger.Warn("[pgcache] expired row sweep failed: %v", err)
			}
		}
	}
}

func (s *Store) listenLoop() {
	defer s.wg.Done()
	_ = s.notifier.Listen(s.ctx, s.notifyChannel, s.handleNotificationPayload)
}

func (s *Store) handleNotificationPayload(payload string) {
	var ev InvalidationEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		if s.logger != nil {
			s.logger.Warn("[pgcache] ignoring malformed invalidation payload: %v", err)
		}
		return
	}
	if ev.NodeID == s.nodeID {
		return
	}
	if s.l1 != nil {
		switch ev.Kind {
		case InvalidationSet, InvalidationDelete:
			s.l1.Delete(ev.Key)
		case InvalidationDeletePrefix:
			s.evictL1Prefix(ev.Key)
		case InvalidationFlushAll:
			s.l1.Flush()
		}
	}
	s.subMu.Lock()
	callbacks := make([]func(InvalidationEvent), 0, len(s.subs))
	for _, sub := range s.subs {
		if sub.fn != nil {
			callbacks = append(callbacks, sub.fn)
		}
	}
	s.subMu.Unlock()
	for _, fn := range callbacks {
		fn(ev)
	}
}

func (s *Store) evictL1Prefix(prefix string) {
	var matching []string
	s.l1.Range(func(k string, _ cachedEntry) bool {
		if strings.HasPrefix(k, prefix) {
			matching = append(matching, k)
		}
		return true
	})
	for _, k := range matching {
		s.l1.Delete(k)
	}
}

func (s *Store) broadcast(ctx context.Context, ev InvalidationEvent) {
	if s.notifier == nil {
		return
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	if len(raw) > MaxNotifyPayloadBytes {
		raw, _ = json.Marshal(InvalidationEvent{Kind: InvalidationFlushAll, NodeID: s.nodeID})
	}
	if err := s.notifier.Notify(ctx, s.notifyChannel, string(raw)); err != nil && s.logger != nil && ctx.Err() == nil {
		s.logger.Warn("[pgcache] failed to broadcast invalidation event: %v", err)
	}
}

func computeExpiresAt(nowUnix int64, ttl time.Duration) int64 {
	if ttl <= 0 {
		return 0
	}
	return nowUnix + ttl.Nanoseconds()
}

func escapeLikePrefix(prefix string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(prefix)
}

func cloneBytes(in []byte) []byte {
	if in == nil {
		return nil
	}
	out := make([]byte, len(in))
	copy(out, in)
	return out
}
