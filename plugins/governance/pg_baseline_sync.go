package governance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	configstoreTables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/pgcache"
	"gorm.io/gorm"
)

const (
	baselineKindBudget           = "budget"
	baselineKindRateLimitToken   = "rl_token"
	baselineKindRateLimitRequest = "rl_request"

	defaultBaselineSyncInterval = 2 * time.Second
	defaultBaselineSyncChannel  = "bifrost_gov_baseline"
	baselineSyncShutdownTimeout = 5 * time.Second
)

// BaselineSyncOptions configures PostgreSQL cross-node baseline synchronization.
type BaselineSyncOptions struct {
	Interval time.Duration
	Channel  string
	NodeID   string
	Notifier pgcache.Notifier
}

type budgetSyncRow struct {
	id         string
	seed       float64
	selfDelta  float64
	boundary   int64
	resetEpoch int64
	resetGen   uint64
}

type rateLimitSyncRow struct {
	id              string
	tokenSeed       int64
	tokenDelta      int64
	tokenBoundary   int64
	tokenResetEpoch int64
	reqSeed         int64
	reqDelta        int64
	reqBoundary     int64
	reqResetEpoch   int64
}

type baselineMergeInput struct {
	entityKind string
	entityID   string
	seedFloat  float64
	deltaFloat float64
	seedInt    int64
	deltaInt   int64
	boundary   int64
	resetEpoch int64
}

type baselineMergeOutput struct {
	totalUsage float64
	totalCount int64
	boundary   int64
	resetEpoch int64
	staleInput bool
}

func baselineTableSQL(dialect string) []string {
	if dialect == "postgres" {
		return []string{
			`CREATE UNLOGGED TABLE IF NOT EXISTS governance_usage_baselines (
				entity_kind TEXT NOT NULL,
				entity_id TEXT NOT NULL,
				total_usage DOUBLE PRECISION NOT NULL DEFAULT 0,
				total_count BIGINT NOT NULL DEFAULT 0,
				window_boundary BIGINT NOT NULL DEFAULT 0,
				reset_epoch BIGINT NOT NULL DEFAULT 0,
				updated_at BIGINT NOT NULL DEFAULT 0,
				PRIMARY KEY (entity_kind, entity_id)
			)`,
		}
	}
	return []string{
		`CREATE TABLE IF NOT EXISTS governance_usage_baselines (
			entity_kind TEXT NOT NULL,
			entity_id TEXT NOT NULL,
			total_usage REAL NOT NULL DEFAULT 0,
			total_count INTEGER NOT NULL DEFAULT 0,
			window_boundary INTEGER NOT NULL DEFAULT 0,
			reset_epoch INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (entity_kind, entity_id)
		)`,
	}
}

func pgUpsertBaselineSQL() string {
	const newerWindow = `(EXCLUDED.window_boundary > governance_usage_baselines.window_boundary OR (EXCLUDED.window_boundary = governance_usage_baselines.window_boundary AND EXCLUDED.reset_epoch > governance_usage_baselines.reset_epoch))`
	const sameWindow = `(EXCLUDED.window_boundary = governance_usage_baselines.window_boundary AND EXCLUDED.reset_epoch = governance_usage_baselines.reset_epoch)`
	return `INSERT INTO governance_usage_baselines (
			entity_kind, entity_id, total_usage, total_count, window_boundary, reset_epoch, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (entity_kind, entity_id) DO UPDATE SET
			total_usage = CASE
				WHEN ` + newerWindow + ` THEN $8::double precision
				WHEN ` + sameWindow + ` THEN governance_usage_baselines.total_usage + $8::double precision
				ELSE governance_usage_baselines.total_usage
			END,
			total_count = CASE
				WHEN ` + newerWindow + ` THEN $9::bigint
				WHEN ` + sameWindow + ` THEN governance_usage_baselines.total_count + $9::bigint
				ELSE governance_usage_baselines.total_count
			END,
			window_boundary = CASE
				WHEN ` + newerWindow + ` THEN EXCLUDED.window_boundary
				ELSE governance_usage_baselines.window_boundary
			END,
			reset_epoch = CASE
				WHEN ` + newerWindow + ` THEN EXCLUDED.reset_epoch
				ELSE governance_usage_baselines.reset_epoch
			END,
			updated_at = CASE
				WHEN ` + newerWindow + ` OR ` + sameWindow + ` THEN EXCLUDED.updated_at
				ELSE governance_usage_baselines.updated_at
			END
		RETURNING total_usage, total_count, window_boundary, reset_epoch`
}

func (gs *LocalGovernanceStore) snapshotBudgetSyncRows() []budgetSyncRow {
	var rows []budgetSyncRow
	gs.budgetUsage.Range(func(id string, st *LimitState) bool {
		if _, ok := gs.budgetSettings(id); !ok || st == nil {
			return true
		}
		usage := st.Usage[BudgetSlot].Dollars()
		lastDB := st.LastDBUsage[BudgetSlot].Dollars()
		rows = append(rows, budgetSyncRow{
			id:         id,
			seed:       lastDB,
			selfDelta:  max(0, usage-lastDB),
			boundary:   st.LastReset[BudgetSlot],
			resetEpoch: st.ResetEpoch[BudgetSlot],
			resetGen:   st.ResetGen,
		})
		return true
	})
	sort.Slice(rows, func(i, j int) bool { return rows[i].id < rows[j].id })
	return rows
}

func (gs *LocalGovernanceStore) snapshotRateLimitSyncRows() []rateLimitSyncRow {
	var rows []rateLimitSyncRow
	gs.rateLimitUsage.Range(func(id string, st *LimitState) bool {
		if _, ok := gs.rateLimitSettings(id); !ok || st == nil {
			return true
		}
		tokUsage := st.Usage[TokenSlot].Whole()
		tokLastDB := st.LastDBUsage[TokenSlot].Whole()
		reqUsage := st.Usage[RequestSlot].Whole()
		reqLastDB := st.LastDBUsage[RequestSlot].Whole()
		rows = append(rows, rateLimitSyncRow{
			id:              id,
			tokenSeed:       tokLastDB,
			tokenDelta:      max(0, tokUsage-tokLastDB),
			tokenBoundary:   st.LastReset[TokenSlot],
			tokenResetEpoch: st.ResetEpoch[TokenSlot],
			reqSeed:         reqLastDB,
			reqDelta:        max(0, reqUsage-reqLastDB),
			reqBoundary:     st.LastReset[RequestSlot],
			reqResetEpoch:   st.ResetEpoch[RequestSlot],
		})
		return true
	})
	sort.Slice(rows, func(i, j int) bool { return rows[i].id < rows[j].id })
	return rows
}

func syncedBaselineClearsUsage(localBoundaryNanos, incomingBoundaryNanos, localEpoch, incomingEpoch int64) bool {
	if localBoundaryNanos < incomingBoundaryNanos {
		return incomingEpoch == 0 || incomingEpoch > localEpoch
	}
	return localBoundaryNanos == incomingBoundaryNanos && incomingEpoch > localEpoch
}

// ApplySyncedBudgetBaseline merges a cluster-wide budget total from PG while preserving
// any local usage charged while the sync RPC was in flight.
func (gs *LocalGovernanceStore) ApplySyncedBudgetBaseline(
	_ context.Context,
	budgetID string,
	clusterTotal float64,
	appliedSelfDelta float64,
	boundaryNanos int64,
	usageResetEpoch int64,
	expectedResetGen uint64,
) bool {
	boundary := timeOfNanos(boundaryNanos, time.UTC)
	_, _, ok := gs.changeBudget(budgetID, func(_ *configstoreTables.TableBudget, s LimitState) (LimitState, bool) {
		localBoundaryNanos := s.LastReset[BudgetSlot]
		if localBoundaryNanos > boundaryNanos {
			return s, false
		}
		clears := syncedBaselineClearsUsage(localBoundaryNanos, boundaryNanos, s.ResetEpoch[BudgetSlot], usageResetEpoch)
		if !clears && expectedResetGen != 0 && s.ResetGen != expectedResetGen {
			return s, false
		}
		if clears {
			s.Usage[BudgetSlot] = DollarCount(clusterTotal)
		} else {
			peerDelta := clusterTotal - appliedSelfDelta - s.LastDBUsage[BudgetSlot].Dollars()
			s.Usage[BudgetSlot] = DollarCount(max(0, s.Usage[BudgetSlot].Dollars()+peerDelta))
		}
		if localBoundaryNanos < boundaryNanos {
			s.setLastReset(BudgetSlot, boundary)
		}
		s.ResetEpoch[BudgetSlot] = max(s.ResetEpoch[BudgetSlot], usageResetEpoch)
		s.LastDBUsage[BudgetSlot] = DollarCount(clusterTotal)
		return s, true
	})
	return ok
}

// ApplySyncedRateLimitBaseline merges one rate-limit counter's cluster-wide total from PG
// while preserving local usage charged while the sync RPC was in flight.
func (gs *LocalGovernanceStore) ApplySyncedRateLimitBaseline(
	_ context.Context,
	rateLimitID string,
	slot int,
	clusterTotal int64,
	appliedSelfDelta int64,
	boundaryNanos int64,
	usageResetEpoch int64,
) bool {
	boundary := timeOfNanos(boundaryNanos, time.UTC)
	_, _, ok := gs.changeRateLimit(rateLimitID, func(_ *configstoreTables.TableRateLimit, s LimitState) (LimitState, bool) {
		localBoundaryNanos := s.LastReset[slot]
		if localBoundaryNanos > boundaryNanos {
			return s, false
		}
		if syncedBaselineClearsUsage(localBoundaryNanos, boundaryNanos, s.ResetEpoch[slot], usageResetEpoch) {
			s.Usage[slot] = WholeCount(clusterTotal)
		} else {
			peerDelta := clusterTotal - appliedSelfDelta - s.LastDBUsage[slot].Whole()
			s.Usage[slot] = WholeCount(max(0, s.Usage[slot].Whole()+peerDelta))
		}
		if localBoundaryNanos < boundaryNanos {
			s.setLastReset(slot, boundary)
		}
		s.ResetEpoch[slot] = max(s.ResetEpoch[slot], usageResetEpoch)
		s.LastDBUsage[slot] = WholeCount(clusterTotal)
		return s, true
	})
	return ok
}

// PGBaselineSyncer synchronizes local governance budget and rate-limit usage deltas
// across gateway replicas using PostgreSQL tables and LISTEN/NOTIFY wakeups.
type PGBaselineSyncer struct {
	store    *LocalGovernanceStore
	db       *gorm.DB
	logger   schemas.Logger
	notifier pgcache.Notifier
	interval time.Duration
	channel  string
	nodeID   string

	syncMu sync.Mutex
	wakeCh chan struct{}

	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	startOnce sync.Once
	closeOnce sync.Once
}

// NewPGBaselineSyncer initializes the baseline table and returns a sync coordinator.
func NewPGBaselineSyncer(
	ctx context.Context,
	store *LocalGovernanceStore,
	db *gorm.DB,
	logger schemas.Logger,
	opts BaselineSyncOptions,
) (*PGBaselineSyncer, error) {
	if store == nil {
		return nil, errors.New("pg baseline syncer: governance store is required")
	}
	if db == nil {
		return nil, errors.New("pg baseline syncer: database handle is required")
	}
	interval := opts.Interval
	if interval <= 0 {
		interval = defaultBaselineSyncInterval
	}
	channel := strings.TrimSpace(opts.Channel)
	if channel == "" {
		channel = defaultBaselineSyncChannel
	}
	if err := pgcache.ValidateIdentifier(channel); err != nil {
		return nil, fmt.Errorf("pg baseline syncer notify channel: %w", err)
	}
	nodeID := strings.TrimSpace(opts.NodeID)
	if nodeID == "" {
		nodeID = uuid.NewString()
	}
	notifier := opts.Notifier
	if notifier == nil {
		notifier = pgcache.NewPGNotifier(db, logger)
	}

	for _, stmt := range baselineTableSQL(db.Dialector.Name()) {
		if err := db.WithContext(ctx).Exec(stmt).Error; err != nil {
			return nil, fmt.Errorf("pg baseline syncer: create baseline table: %w", err)
		}
	}

	runCtx, cancel := context.WithCancel(context.Background())
	return &PGBaselineSyncer{
		store:    store,
		db:       db,
		logger:   logger,
		notifier: notifier,
		interval: interval,
		channel:  channel,
		nodeID:   nodeID,
		wakeCh:   make(chan struct{}, 1),
		ctx:      runCtx,
		cancel:   cancel,
	}, nil
}

// NodeID returns this syncer instance's unique node identifier.
func (s *PGBaselineSyncer) NodeID() string {
	return s.nodeID
}

// Start launches the periodic baseline sync loop and LISTEN/NOTIFY wakeup listener.
func (s *PGBaselineSyncer) Start(ctx context.Context) {
	if s == nil {
		return
	}
	s.startOnce.Do(func() {
		if ctx != nil {
			go func() {
				select {
				case <-ctx.Done():
					s.cancel()
				case <-s.ctx.Done():
				}
			}()
		}
		s.wg.Add(2)
		go s.syncLoop()
		go s.listenLoop()
	})
}

func (s *PGBaselineSyncer) syncLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wakeCh:
			s.runSyncTick()
		case <-ticker.C:
			s.runSyncTick()
		}
	}
}

func (s *PGBaselineSyncer) runSyncTick() {
	syncCtx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	if err := s.SyncOnce(syncCtx); err != nil && s.logger != nil && s.ctx.Err() == nil {
		s.logger.Warn("[governance] PG baseline sync failed: %v", err)
	}
}

func (s *PGBaselineSyncer) listenLoop() {
	defer s.wg.Done()
	_ = s.notifier.Listen(s.ctx, s.channel, func(payload string) {
		if payload == s.nodeID {
			return
		}
		select {
		case s.wakeCh <- struct{}{}:
		default:
		}
	})
}

// SyncOnce flushes unsent local deltas to PostgreSQL and pulls cluster-wide baselines.
func (s *PGBaselineSyncer) SyncOnce(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	budgets := s.store.snapshotBudgetSyncRows()
	rateLimits := s.store.snapshotRateLimitSyncRows()
	if len(budgets) == 0 && len(rateLimits) == 0 {
		return nil
	}

	nowUnix := time.Now().UnixNano()
	hasLocalDelta := false
	budgetOutputs := make([]baselineMergeOutput, len(budgets))
	tokOutputs := make([]baselineMergeOutput, len(rateLimits))
	reqOutputs := make([]baselineMergeOutput, len(rateLimits))

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i, row := range budgets {
			if row.selfDelta > 0 {
				hasLocalDelta = true
			}
			out, err := mergeBaselineRow(ctx, tx, nowUnix, baselineMergeInput{
				entityKind: baselineKindBudget,
				entityID:   row.id,
				seedFloat:  row.seed,
				deltaFloat: row.selfDelta,
				boundary:   row.boundary,
				resetEpoch: row.resetEpoch,
			})
			if err != nil {
				return err
			}
			budgetOutputs[i] = out
		}
		for i, row := range rateLimits {
			if row.tokenDelta > 0 || row.reqDelta > 0 {
				hasLocalDelta = true
			}
			tokOut, err := mergeBaselineRow(ctx, tx, nowUnix, baselineMergeInput{
				entityKind: baselineKindRateLimitToken,
				entityID:   row.id,
				seedInt:    row.tokenSeed,
				deltaInt:   row.tokenDelta,
				boundary:   row.tokenBoundary,
				resetEpoch: row.tokenResetEpoch,
			})
			if err != nil {
				return err
			}
			tokOutputs[i] = tokOut

			reqOut, err := mergeBaselineRow(ctx, tx, nowUnix, baselineMergeInput{
				entityKind: baselineKindRateLimitRequest,
				entityID:   row.id,
				seedInt:    row.reqSeed,
				deltaInt:   row.reqDelta,
				boundary:   row.reqBoundary,
				resetEpoch: row.reqResetEpoch,
			})
			if err != nil {
				return err
			}
			reqOutputs[i] = reqOut
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sync governance baselines: %w", err)
	}

	for i, row := range budgets {
		out := budgetOutputs[i]
		appliedSelf := row.selfDelta
		if out.staleInput {
			appliedSelf = 0
		}
		s.store.ApplySyncedBudgetBaseline(ctx, row.id, out.totalUsage, appliedSelf, out.boundary, out.resetEpoch, row.resetGen)
	}
	for i, row := range rateLimits {
		tokOut := tokOutputs[i]
		appliedTok := row.tokenDelta
		if tokOut.staleInput {
			appliedTok = 0
		}
		s.store.ApplySyncedRateLimitBaseline(ctx, row.id, TokenSlot, tokOut.totalCount, appliedTok, tokOut.boundary, tokOut.resetEpoch)

		reqOut := reqOutputs[i]
		appliedReq := row.reqDelta
		if reqOut.staleInput {
			appliedReq = 0
		}
		s.store.ApplySyncedRateLimitBaseline(ctx, row.id, RequestSlot, reqOut.totalCount, appliedReq, reqOut.boundary, reqOut.resetEpoch)
	}

	if hasLocalDelta && s.notifier != nil {
		_ = s.notifier.Notify(ctx, s.channel, s.nodeID)
	}
	return nil
}

// PushResetBudgets advances budget windows in the shared baseline table and wakes peers.
func (s *PGBaselineSyncer) PushResetBudgets(ctx context.Context, budgets []*configstoreTables.TableBudget) {
	if s == nil || len(budgets) == 0 {
		return
	}
	sorted := make([]*configstoreTables.TableBudget, 0, len(budgets))
	for _, b := range budgets {
		if b != nil {
			sorted = append(sorted, b)
		}
	}
	if len(sorted) == 0 {
		return
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	nowUnix := time.Now().UnixNano()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, b := range sorted {
			_, err := mergeBaselineRow(ctx, tx, nowUnix, baselineMergeInput{
				entityKind: baselineKindBudget,
				entityID:   b.ID,
				boundary:   unixNanos(b.LastReset),
				resetEpoch: b.UsageResetEpoch,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if s.logger != nil && ctx.Err() == nil {
			s.logger.Warn("[governance] failed to push budget reset baselines: %v", err)
		}
		return
	}
	if s.notifier != nil {
		_ = s.notifier.Notify(ctx, s.channel, s.nodeID)
	}
}

// PushResetRateLimits advances rate-limit windows in the shared baseline table and wakes peers.
func (s *PGBaselineSyncer) PushResetRateLimits(ctx context.Context, rateLimits []*configstoreTables.TableRateLimit) {
	if s == nil || len(rateLimits) == 0 {
		return
	}
	sorted := make([]*configstoreTables.TableRateLimit, 0, len(rateLimits))
	for _, rl := range rateLimits {
		if rl != nil {
			sorted = append(sorted, rl)
		}
	}
	if len(sorted) == 0 {
		return
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	nowUnix := time.Now().UnixNano()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, rl := range sorted {
			if _, err := mergeBaselineRow(ctx, tx, nowUnix, baselineMergeInput{
				entityKind: baselineKindRateLimitToken,
				entityID:   rl.ID,
				boundary:   unixNanos(rl.TokenLastReset),
				resetEpoch: rl.TokenUsageResetEpoch,
			}); err != nil {
				return err
			}
			if _, err := mergeBaselineRow(ctx, tx, nowUnix, baselineMergeInput{
				entityKind: baselineKindRateLimitRequest,
				entityID:   rl.ID,
				boundary:   unixNanos(rl.RequestLastReset),
				resetEpoch: rl.RequestUsageResetEpoch,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if s.logger != nil && ctx.Err() == nil {
			s.logger.Warn("[governance] failed to push rate-limit reset baselines: %v", err)
		}
		return
	}
	if s.notifier != nil {
		_ = s.notifier.Notify(ctx, s.channel, s.nodeID)
	}
}

// Close stops background workers and performs a final best-effort delta flush.
func (s *PGBaselineSyncer) Close() error {
	if s == nil {
		return nil
	}
	var flushErr error
	s.closeOnce.Do(func() {
		s.cancel()
		s.wg.Wait()
		flushCtx, cancel := context.WithTimeout(context.Background(), baselineSyncShutdownTimeout)
		defer cancel()
		flushErr = s.SyncOnce(flushCtx)
	})
	return flushErr
}

func mergeBaselineRow(ctx context.Context, tx *gorm.DB, nowUnix int64, in baselineMergeInput) (baselineMergeOutput, error) {
	if tx.Dialector.Name() == "postgres" {
		initialFloat := in.seedFloat + in.deltaFloat
		initialInt := in.seedInt + in.deltaInt
		var out baselineMergeOutput
		err := tx.WithContext(ctx).Raw(
			pgUpsertBaselineSQL(),
			in.entityKind,
			in.entityID,
			initialFloat,
			initialInt,
			in.boundary,
			in.resetEpoch,
			nowUnix,
			in.deltaFloat,
			in.deltaInt,
		).Row().Scan(&out.totalUsage, &out.totalCount, &out.boundary, &out.resetEpoch)
		if err != nil {
			return baselineMergeOutput{}, err
		}
		out.staleInput = out.boundary > in.boundary || (out.boundary == in.boundary && out.resetEpoch > in.resetEpoch)
		return out, nil
	}

	var cur baselineMergeOutput
	err := tx.WithContext(ctx).Raw(
		`SELECT total_usage, total_count, window_boundary, reset_epoch
		FROM governance_usage_baselines WHERE entity_kind = ? AND entity_id = ?`,
		in.entityKind, in.entityID,
	).Row().Scan(&cur.totalUsage, &cur.totalCount, &cur.boundary, &cur.resetEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		out := baselineMergeOutput{
			totalUsage: in.seedFloat + in.deltaFloat,
			totalCount: in.seedInt + in.deltaInt,
			boundary:   in.boundary,
			resetEpoch: in.resetEpoch,
		}
		if execErr := tx.WithContext(ctx).Exec(
			`INSERT INTO governance_usage_baselines (
				entity_kind, entity_id, total_usage, total_count, window_boundary, reset_epoch, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			in.entityKind, in.entityID, out.totalUsage, out.totalCount, out.boundary, out.resetEpoch, nowUnix,
		).Error; execErr != nil {
			return baselineMergeOutput{}, execErr
		}
		return out, nil
	}
	if err != nil {
		return baselineMergeOutput{}, err
	}

	newer := in.boundary > cur.boundary || (in.boundary == cur.boundary && in.resetEpoch > cur.resetEpoch)
	same := in.boundary == cur.boundary && in.resetEpoch == cur.resetEpoch
	switch {
	case newer:
		out := baselineMergeOutput{
			totalUsage: in.deltaFloat,
			totalCount: in.deltaInt,
			boundary:   in.boundary,
			resetEpoch: in.resetEpoch,
		}
		if execErr := tx.WithContext(ctx).Exec(
			`UPDATE governance_usage_baselines
			SET total_usage = ?, total_count = ?, window_boundary = ?, reset_epoch = ?, updated_at = ?
			WHERE entity_kind = ? AND entity_id = ?`,
			out.totalUsage, out.totalCount, out.boundary, out.resetEpoch, nowUnix, in.entityKind, in.entityID,
		).Error; execErr != nil {
			return baselineMergeOutput{}, execErr
		}
		return out, nil
	case same:
		out := baselineMergeOutput{
			totalUsage: cur.totalUsage + in.deltaFloat,
			totalCount: cur.totalCount + in.deltaInt,
			boundary:   cur.boundary,
			resetEpoch: cur.resetEpoch,
		}
		if execErr := tx.WithContext(ctx).Exec(
			`UPDATE governance_usage_baselines
			SET total_usage = ?, total_count = ?, updated_at = ?
			WHERE entity_kind = ? AND entity_id = ?`,
			out.totalUsage, out.totalCount, nowUnix, in.entityKind, in.entityID,
		).Error; execErr != nil {
			return baselineMergeOutput{}, execErr
		}
		return out, nil
	default:
		cur.staleInput = true
		return cur, nil
	}
}
