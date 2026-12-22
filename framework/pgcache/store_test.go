package pgcache

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maximhq/bifrost/framework/livestore/livestoretest"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func openSharedTestSQLite(t *testing.T, name string) *gorm.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", name)
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func TestCreateTableSQL_PostgresUsesUnloggedTableAndPartialIndex(t *testing.T) {
	stmts := createTableSQL("postgres", "bifrost_shared_cache")
	require.Len(t, stmts, 2)
	require.Contains(t, stmts[0], `CREATE UNLOGGED TABLE IF NOT EXISTS "bifrost_shared_cache"`)
	require.Contains(t, stmts[0], `value BYTEA NOT NULL`)
	require.Contains(t, stmts[1], `CREATE INDEX IF NOT EXISTS "idx_bifrost_shared_cache_expires"`)
	require.Contains(t, stmts[1], `WHERE expires_at > 0`)
}

func TestStore_SetGetTTLDeleteAndSweep(t *testing.T) {
	ctx := t.Context()
	db := openSharedTestSQLite(t, "pgcache_ttl_"+strings.ReplaceAll(t.Name(), "/", "_"))
	live := livestoretest.New(t)

	now := time.Unix(1_700_000_000, 0).UTC()
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	store, err := New(ctx, db,
		WithLiveStore(live, "test_cache_l1"),
		WithSweepInterval(0),
		WithClock(clock),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	payload := []byte("alpha-value")
	require.NoError(t, store.Set(ctx, "k1", payload, 10*time.Second))
	// Mutating caller slice must not mutate cached L1 copy.
	payload[0] = 'Z'

	got, ok, err := store.Get(ctx, "k1")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []byte("alpha-value"), got)
	got[0] = 'X'

	gotAgain, ok, err := store.Get(ctx, "k1")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []byte("alpha-value"), gotAgain)

	// Advance past TTL -> Get misses both L1 and SQL, SweepExpired removes SQL row.
	advance(11 * time.Second)
	_, ok, err = store.Get(ctx, "k1")
	require.NoError(t, err)
	require.False(t, ok)

	swept, err := store.SweepExpired(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, swept)

	// Persistent entry (ttl == 0) survives advance + SweepExpired, removed by Delete.
	require.NoError(t, store.Set(ctx, "persist", []byte("forever"), 0))
	advance(time.Hour)
	swept, err = store.SweepExpired(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 0, swept)
	got, ok, err = store.Get(ctx, "persist")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []byte("forever"), got)

	require.NoError(t, store.Delete(ctx, "persist"))
	_, ok, err = store.Get(ctx, "persist")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestStore_SetNXAndDeletePrefixEscaping(t *testing.T) {
	ctx := t.Context()
	db := openSharedTestSQLite(t, "pgcache_setnx_"+strings.ReplaceAll(t.Name(), "/", "_"))

	now := time.Unix(1_700_000_000, 0).UTC()
	clock := func() time.Time { return now }

	store, err := New(ctx, db, WithSweepInterval(0), WithClock(clock))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	acquired, err := store.SetNX(ctx, "lease:1", []byte("owner-a"), 5*time.Second)
	require.NoError(t, err)
	require.True(t, acquired)

	acquired, err = store.SetNX(ctx, "lease:1", []byte("owner-b"), 5*time.Second)
	require.NoError(t, err)
	require.False(t, acquired)

	// Expired SetNX can be re-acquired atomically.
	now = now.Add(6 * time.Second)
	acquired, err = store.SetNX(ctx, "lease:1", []byte("owner-b"), 5*time.Second)
	require.NoError(t, err)
	require.True(t, acquired)
	got, ok, err := store.Get(ctx, "lease:1")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []byte("owner-b"), got)

	// DeletePrefix must escape SQL LIKE wildcards '%' and '_'.
	require.NoError(t, store.Set(ctx, "100%_exact:a", []byte("1"), 0))
	require.NoError(t, store.Set(ctx, "100%_exact:b", []byte("2"), 0))
	require.NoError(t, store.Set(ctx, "1009_exact:c", []byte("3"), 0))

	deleted, err := store.DeletePrefix(ctx, "100%_exact:")
	require.NoError(t, err)
	require.EqualValues(t, 2, deleted)

	_, ok, err = store.Get(ctx, "100%_exact:a")
	require.NoError(t, err)
	require.False(t, ok)
	got, ok, err = store.Get(ctx, "1009_exact:c")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []byte("3"), got)
}

func TestStore_MultiNodeInvalidationEvictsPeerL1(t *testing.T) {
	ctx := t.Context()
	db := openSharedTestSQLite(t, "pgcache_multinode")
	notifier := NewMemoryNotifier()

	liveA := livestoretest.New(t)
	liveB := livestoretest.New(t)

	nodeA, err := New(ctx, db,
		WithLiveStore(liveA, "l1_a"),
		WithNodeID("node-a"),
		WithNotifier(notifier),
		WithSweepInterval(0),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = nodeA.Close() })

	nodeB, err := New(ctx, db,
		WithLiveStore(liveB, "l1_b"),
		WithNodeID("node-b"),
		WithNotifier(notifier),
		WithSweepInterval(0),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = nodeB.Close() })

	// Wait briefly so Listen goroutines have registered on MemoryNotifier.
	require.Eventually(t, func() bool {
		notifier.mu.Lock()
		defer notifier.mu.Unlock()
		return len(notifier.subs) == 2
	}, time.Second, 5*time.Millisecond)

	var selfEvents atomic.Int64
	var peerEvents atomic.Int64
	unsubA := nodeA.Subscribe(func(InvalidationEvent) { selfEvents.Add(1) })
	defer unsubA()
	unsubB := nodeB.Subscribe(func(InvalidationEvent) { peerEvents.Add(1) })
	defer unsubB()

	// Node A writes v1; Node B reads and warms its L1 cache.
	require.NoError(t, nodeA.Set(ctx, "cfg:model", []byte("v1"), 0))
	gotB, ok, err := nodeB.Get(ctx, "cfg:model")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []byte("v1"), gotB)

	// Node A updates to v2 -> LISTEN/NOTIFY must evict Node B's L1 entry immediately.
	require.NoError(t, nodeA.Set(ctx, "cfg:model", []byte("v2"), 0))
	gotB, ok, err = nodeB.Get(ctx, "cfg:model")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []byte("v2"), gotB)

	// Node A deletes prefix -> Node B sees deletion immediately.
	require.NoError(t, nodeA.Set(ctx, "cfg:extra", []byte("v3"), 0))
	_, _, err = nodeB.Get(ctx, "cfg:extra")
	require.NoError(t, err)

	_, err = nodeA.DeletePrefix(ctx, "cfg:")
	require.NoError(t, err)
	_, ok, err = nodeB.Get(ctx, "cfg:model")
	require.NoError(t, err)
	require.False(t, ok)
	_, ok, err = nodeB.Get(ctx, "cfg:extra")
	require.NoError(t, err)
	require.False(t, ok)

	// Self-originated events must NOT reach nodeA's Subscribe callback.
	require.EqualValues(t, 0, selfEvents.Load())
	require.GreaterOrEqual(t, peerEvents.Load(), int64(3))
}

func TestStore_ConcurrentRace(t *testing.T) {
	ctx := t.Context()
	db := openSharedTestSQLite(t, "pgcache_race")
	notifier := NewMemoryNotifier()
	live := livestoretest.New(t)

	store, err := New(ctx, db,
		WithLiveStore(live, "l1_race"),
		WithNotifier(notifier),
		WithSweepInterval(10*time.Millisecond),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 25 {
				key := fmt.Sprintf("k:%d:%d", worker, i%5)
				_ = store.Set(ctx, key, []byte("payload"), 50*time.Millisecond)
				_, _, _ = store.Get(ctx, key)
				_, _ = store.SetNX(ctx, "nx:"+key, []byte("owner"), 20*time.Millisecond)
				if i%7 == 0 {
					_ = store.Delete(ctx, key)
				}
			}
		}(g)
	}
	wg.Wait()
	require.NoError(t, store.Close())
}
