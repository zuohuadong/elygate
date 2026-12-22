package governance

import (
	"fmt"
	"sync"
	"testing"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	configstoreTables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/grant"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/pgcache"
	"github.com/stretchr/testify/require"
)

func loadNodeStoreForBaselineTest(t *testing.T, cs configstore.ConfigStore) *LocalGovernanceStore {
	t.Helper()
	live, err := livestore.New()
	require.NoError(t, err)
	t.Cleanup(live.Close)
	require.NoError(t, live.LoadAll(t.Context(), cs.DB()))
	gs, err := NewLocalGovernanceStore(t.Context(), bifrost.NewDefaultLogger(schemas.LogLevelError), cs, live, nil)
	require.NoError(t, err)
	t.Cleanup(gs.Close)
	return gs
}

func TestBaselineSyncSQL_PostgresUsesUnloggedTableAndReturningUpsert(t *testing.T) {
	stmts := baselineTableSQL("postgres")
	require.Len(t, stmts, 1)
	require.Contains(t, stmts[0], "CREATE UNLOGGED TABLE IF NOT EXISTS governance_usage_baselines")

	sql := pgUpsertBaselineSQL()
	require.Contains(t, sql, "ON CONFLICT (entity_kind, entity_id) DO UPDATE SET")
	require.Contains(t, sql, "RETURNING total_usage, total_count, window_boundary, reset_epoch")
}

func TestPGBaselineSync_TwoNodesBudgetConvergenceAndNotifyWake(t *testing.T) {
	ctx := t.Context()
	cs, err := newTestConfigStore(t)
	require.NoError(t, err)
	logger := bifrost.NewDefaultLogger(schemas.LogLevelError)

	boundary := time.Now().UTC().Truncate(time.Second)
	budget := &configstoreTables.TableBudget{
		ID:              "budget-shared-1",
		MaxLimit:        10.0,
		ResetDuration:   "1h",
		LastReset:       boundary,
		UsageResetEpoch: boundary.UnixNano(),
		CurrentUsage:    0,
	}
	require.NoError(t, cs.DB().Create(budget).Error)

	storeA := loadNodeStoreForBaselineTest(t, cs)
	storeB := loadNodeStoreForBaselineTest(t, cs)

	notifier := pgcache.NewMemoryNotifier()
	// Long polling interval proves nodeB wakes from nodeA's NOTIFY, not timer polling.
	syncA, err := NewPGBaselineSyncer(ctx, storeA, cs.DB(), logger, BaselineSyncOptions{
		NodeID:   "node-a",
		Interval: time.Hour,
		Notifier: notifier,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = syncA.Close() })

	syncB, err := NewPGBaselineSyncer(ctx, storeB, cs.DB(), logger, BaselineSyncOptions{
		NodeID:   "node-b",
		Interval: time.Hour,
		Notifier: notifier,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = syncB.Close() })

	syncA.Start(ctx)
	syncB.Start(ctx)

	limits := []schemas.Limit{{ID: budget.ID, HolderKind: string(grant.LimitHolderVirtualKey), HolderName: "vk-test"}}

	// Node A charges $6, Node B charges $5: neither exceeds $10 locally before sync.
	require.NoError(t, storeA.BumpBudgetUsage(ctx, budget.ID, 6.0))
	require.NoError(t, storeB.BumpBudgetUsage(ctx, budget.ID, 5.0))
	dec, checkErr := storeA.CheckBudgets(ctx, limits, nil)
	require.NoError(t, checkErr)
	require.Equal(t, DecisionAllow, dec)

	// Flush Node A -> DB gets $6. Flush Node B -> DB gets $6 + $5 = $11 and NOTIFY wakes Node A!
	require.NoError(t, syncA.SyncOnce(ctx))
	require.NoError(t, syncB.SyncOnce(ctx))

	require.InDelta(t, 11.0, storeB.LoadBudget(ctx, budget.ID).CurrentUsage, 1e-6)
	require.Eventually(t, func() bool {
		b := storeA.LoadBudget(ctx, budget.ID)
		return b != nil && b.CurrentUsage >= 11.0-1e-6
	}, 2*time.Second, 10*time.Millisecond)

	// Both nodes now reject further requests because cluster total ($11) > max ($10).
	_, errA := storeA.CheckBudgets(ctx, limits, nil)
	require.Error(t, errA)
	_, errB := storeB.CheckBudgets(ctx, limits, nil)
	require.Error(t, errB)
}

func TestPGBaselineSync_ColdStartSeedNotDoubleCountedAndPreservesInflight(t *testing.T) {
	ctx := t.Context()
	cs, err := newTestConfigStore(t)
	require.NoError(t, err)
	logger := bifrost.NewDefaultLogger(schemas.LogLevelError)

	boundary := time.Now().UTC().Truncate(time.Second)
	budget := &configstoreTables.TableBudget{
		ID:              "budget-seed-1",
		MaxLimit:        100.0,
		ResetDuration:   "1h",
		LastReset:       boundary,
		UsageResetEpoch: boundary.UnixNano(),
		CurrentUsage:    10.0,
	}
	require.NoError(t, cs.DB().Create(budget).Error)

	storeA := loadNodeStoreForBaselineTest(t, cs)
	storeB := loadNodeStoreForBaselineTest(t, cs)

	syncA, err := NewPGBaselineSyncer(ctx, storeA, cs.DB(), logger, BaselineSyncOptions{NodeID: "a", Interval: time.Hour})
	require.NoError(t, err)
	t.Cleanup(func() { _ = syncA.Close() })
	syncB, err := NewPGBaselineSyncer(ctx, storeB, cs.DB(), logger, BaselineSyncOptions{NodeID: "b", Interval: time.Hour})
	require.NoError(t, err)
	t.Cleanup(func() { _ = syncB.Close() })

	require.NoError(t, storeA.BumpBudgetUsage(ctx, budget.ID, 4.0))
	require.NoError(t, storeB.BumpBudgetUsage(ctx, budget.ID, 3.0))

	require.NoError(t, syncA.SyncOnce(ctx))
	require.NoError(t, syncB.SyncOnce(ctx))
	require.NoError(t, syncA.SyncOnce(ctx))

	// Expected cluster total: 10 (seed) + 4 (A) + 3 (B) = 17, NOT 27.
	require.InDelta(t, 17.0, storeA.LoadBudget(ctx, budget.ID).CurrentUsage, 1e-6)
	require.InDelta(t, 17.0, storeB.LoadBudget(ctx, budget.ID).CurrentUsage, 1e-6)

	// Simulate an in-flight local charge arriving between DB merge and ApplySyncedBudgetBaseline.
	stBefore, ok := storeA.BudgetState(budget.ID)
	require.True(t, ok)
	require.NoError(t, storeA.BumpBudgetUsage(ctx, budget.ID, 2.5))
	// Peer moved clusterTotal to 20 (3 added elsewhere, 0 from storeA).
	applied := storeA.ApplySyncedBudgetBaseline(ctx, budget.ID, 20.0, 0, stBefore.LastReset[BudgetSlot], stBefore.ResetEpoch[BudgetSlot], stBefore.ResetGen)
	require.True(t, applied)
	require.InDelta(t, 22.5, storeA.LoadBudget(ctx, budget.ID).CurrentUsage, 1e-6)
	stAfter, _ := storeA.BudgetState(budget.ID)
	require.InDelta(t, 20.0, stAfter.LastDBUsage[BudgetSlot].Dollars(), 1e-6)
}

func TestPGBaselineSync_RateLimitsAndWindowRolloverReset(t *testing.T) {
	ctx := t.Context()
	cs, err := newTestConfigStore(t)
	require.NoError(t, err)
	logger := bifrost.NewDefaultLogger(schemas.LogLevelError)

	w0 := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	tokDur := "1h"
	reqDur := "1h"
	tokMax := int64(100)
	reqMax := int64(5)
	rl := &configstoreTables.TableRateLimit{
		ID:                     "rl-shared-1",
		TokenMaxLimit:          &tokMax,
		TokenResetDuration:     &tokDur,
		TokenLastReset:         w0,
		TokenUsageResetEpoch:   w0.UnixNano(),
		RequestMaxLimit:        &reqMax,
		RequestResetDuration:   &reqDur,
		RequestLastReset:       w0,
		RequestUsageResetEpoch: w0.UnixNano(),
	}
	budget := &configstoreTables.TableBudget{
		ID:              "budget-roll-1",
		MaxLimit:        100.0,
		ResetDuration:   "24h",
		LastReset:       w0,
		UsageResetEpoch: w0.UnixNano(),
	}
	require.NoError(t, cs.DB().Create(rl).Error)
	require.NoError(t, cs.DB().Create(budget).Error)

	storeA := loadNodeStoreForBaselineTest(t, cs)
	storeB := loadNodeStoreForBaselineTest(t, cs)

	syncA, err := NewPGBaselineSyncer(ctx, storeA, cs.DB(), logger, BaselineSyncOptions{NodeID: "a", Interval: time.Hour})
	require.NoError(t, err)
	t.Cleanup(func() { _ = syncA.Close() })
	syncB, err := NewPGBaselineSyncer(ctx, storeB, cs.DB(), logger, BaselineSyncOptions{NodeID: "b", Interval: time.Hour})
	require.NoError(t, err)
	t.Cleanup(func() { _ = syncB.Close() })

	// Cross-node rate limits sum up and enforce caps.
	require.NoError(t, storeA.BumpRateLimitUsage(ctx, rl.ID, 60, true, true))
	require.NoError(t, storeB.BumpRateLimitUsage(ctx, rl.ID, 50, true, true))
	require.NoError(t, syncA.SyncOnce(ctx))
	require.NoError(t, syncB.SyncOnce(ctx))
	require.NoError(t, syncA.SyncOnce(ctx))

	rlViewA := storeA.LoadRateLimit(ctx, rl.ID)
	require.EqualValues(t, 110, rlViewA.TokenCurrentUsage)
	require.EqualValues(t, 2, rlViewA.RequestCurrentUsage)
	_, checkErr := storeA.CheckRateLimits(ctx, []schemas.Limit{{ID: rl.ID, HolderKind: string(grant.LimitHolderVirtualKey)}}, nil, nil)
	require.Error(t, checkErr)

	// Node A rolls budget over to w1, pushes reset, and charges $3 in w1.
	w1 := w0.Add(time.Hour)
	resetBudget, resetOK := storeA.ResetBudgetAt(ctx, budget.ID, w1)
	require.True(t, resetOK)
	syncA.PushResetBudgets(ctx, []*configstoreTables.TableBudget{resetBudget})
	require.NoError(t, storeA.BumpBudgetUsage(ctx, budget.ID, 3.0))
	require.NoError(t, syncA.SyncOnce(ctx))

	// Node B was still on w0 with stale local charges ($9); syncing must discard w0 delta and adopt (w1, $3).
	require.NoError(t, storeB.BumpBudgetUsage(ctx, budget.ID, 9.0))
	require.NoError(t, syncB.SyncOnce(ctx))

	bView := storeB.LoadBudget(ctx, budget.ID)
	require.InDelta(t, 3.0, bView.CurrentUsage, 1e-6)
	require.Equal(t, w1.UnixNano(), bView.LastReset.UnixNano())

	// Operator ResetBudgetUsageInMemory increments ResetGen -> stale sync snapshot cannot overwrite zeroed usage.
	stSnapshot, _ := storeB.BudgetState(budget.ID)
	_, manualOK := storeB.ResetBudgetUsageInMemory(ctx, budget.ID)
	require.True(t, manualOK)
	require.False(t, storeB.ApplySyncedBudgetBaseline(ctx, budget.ID, 99.0, 0, stSnapshot.LastReset[BudgetSlot], stSnapshot.ResetEpoch[BudgetSlot], stSnapshot.ResetGen))
	require.InDelta(t, 0.0, storeB.LoadBudget(ctx, budget.ID).CurrentUsage, 1e-6)
}

func TestGovernancePlugin_BaselineSyncLifecycleAndRace(t *testing.T) {
	ctx := t.Context()
	cs, err := newTestConfigStore(t)
	require.NoError(t, err)
	logger := bifrost.NewDefaultLogger(schemas.LogLevelError)

	boundary := time.Now().UTC().Truncate(time.Second)
	budget := &configstoreTables.TableBudget{
		ID:              "budget-plugin-race",
		MaxLimit:        1000.0,
		ResetDuration:   "1h",
		LastReset:       boundary,
		UsageResetEpoch: boundary.UnixNano(),
	}
	require.NoError(t, cs.DB().Create(budget).Error)
	require.NoError(t, cs.UpdateClientConfig(ctx, &configstore.ClientConfig{}))

	liveA, err := livestore.New()
	require.NoError(t, err)
	t.Cleanup(liveA.Close)
	require.NoError(t, liveA.LoadAll(ctx, cs.DB()))

	liveB, err := livestore.New()
	require.NoError(t, err)
	t.Cleanup(liveB.Close)
	require.NoError(t, liveB.LoadAll(ctx, cs.DB()))

	notifier := pgcache.NewMemoryNotifier()
	enabled := true
	pluginA, err := Init(ctx, &Config{
		EnableBaselineSync:   &enabled,
		BaselineSyncInterval: 15 * time.Millisecond,
		BaselineNotifier:     notifier,
	}, logger, cs, liveA, nil, nil)
	require.NoError(t, err)
	pluginB, err := Init(ctx, &Config{
		EnableBaselineSync:   &enabled,
		BaselineSyncInterval: 15 * time.Millisecond,
		BaselineNotifier:     notifier,
	}, logger, cs, liveB, nil, nil)
	require.NoError(t, err)

	pluginA.StartResetWorkers(ctx)
	pluginB.StartResetWorkers(ctx)

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			store := pluginA.GetGovernanceStore()
			if id%2 == 1 {
				store = pluginB.GetGovernanceStore()
			}
			for i := range 20 {
				_ = store.BumpBudgetUsage(ctx, budget.ID, 1.0)
				if i%5 == 0 {
					time.Sleep(2 * time.Millisecond)
				}
			}
		}(g)
	}
	wg.Wait()

	require.NoError(t, pluginA.Cleanup())
	require.NoError(t, pluginB.Cleanup())

	// Total across 4 workers x 20 requests x $1 = $80 persisted to configstore on shutdown.
	var persisted configstoreTables.TableBudget
	require.NoError(t, cs.DB().First(&persisted, "id = ?", budget.ID).Error)
	require.InDelta(t, 80.0, persisted.CurrentUsage, 1e-6)
	_ = fmt.Sprintf("verified total usage %.2f", persisted.CurrentUsage)
}
