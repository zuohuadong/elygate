// Package pgcache provides a PostgreSQL-backed cross-node shared cache/KV store
// and LISTEN/NOTIFY invalidation bus built on native PostgreSQL primitives.
package pgcache

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/postgresconn"
	"gorm.io/gorm"
)

const (
	// MaxNotifyPayloadBytes caps LISTEN/NOTIFY payloads safely below PostgreSQL's 8000-byte limit.
	MaxNotifyPayloadBytes = 7800

	pgListenRetryInitial = time.Second
	pgListenRetryMax     = 30 * time.Second
	pgListenCloseTimeout = 5 * time.Second
)

var validPGIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// ValidateIdentifier reports whether name is a safe PostgreSQL table or channel identifier.
func ValidateIdentifier(name string) error {
	if !validPGIdentifier.MatchString(name) {
		return fmt.Errorf("invalid PostgreSQL identifier %q", name)
	}
	return nil
}

// Notifier broadcasts and subscribes to channel payloads across gateway nodes.
type Notifier interface {
	Notify(ctx context.Context, channel, payload string) error
	Listen(ctx context.Context, channel string, onPayload func(payload string)) error
}

// pgNotifier implements Notifier over PostgreSQL LISTEN/NOTIFY (and no-ops on non-Postgres dialects).
type pgNotifier struct {
	db     *gorm.DB
	logger schemas.Logger
}

// NewPGNotifier creates a Notifier backed by the given GORM DB connection.
// On non-PostgreSQL dialects (e.g., SQLite), Notify is a no-op and Listen waits for ctx cancellation.
func NewPGNotifier(db *gorm.DB, logger schemas.Logger) Notifier {
	return &pgNotifier{db: db, logger: logger}
}

func (n *pgNotifier) Notify(ctx context.Context, channel, payload string) error {
	if n == nil || n.db == nil || n.db.Dialector.Name() != "postgres" {
		return nil
	}
	if err := ValidateIdentifier(channel); err != nil {
		return err
	}
	if len(payload) > MaxNotifyPayloadBytes {
		return fmt.Errorf("notify payload exceeds %d bytes (%d)", MaxNotifyPayloadBytes, len(payload))
	}
	return n.db.WithContext(ctx).Exec("SELECT pg_notify(?, ?)", channel, payload).Error
}

func (n *pgNotifier) Listen(ctx context.Context, channel string, onPayload func(payload string)) error {
	if n == nil || n.db == nil || n.db.Dialector.Name() != "postgres" {
		<-ctx.Done()
		return ctx.Err()
	}
	if err := ValidateIdentifier(channel); err != nil {
		return err
	}
	sqlDB, err := n.db.DB()
	if err != nil {
		return fmt.Errorf("get underlying sql.DB for pg listener: %w", err)
	}
	if sqlDB == nil {
		return errors.New("underlying sql.DB is nil")
	}

	retry := pgListenRetryInitial
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := listenOnce(ctx, sqlDB, channel, onPayload, func() {
			retry = pgListenRetryInitial
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if n.logger != nil && err != nil {
			n.logger.Warn("[pgcache] pg LISTEN %s failed (retrying in %s): %v", channel, retry, err)
		}
		timer := time.NewTimer(retry)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		retry = min(retry*2, pgListenRetryMax)
	}
}

func listenOnce(ctx context.Context, sqlDB *sql.DB, channel string, onPayload func(payload string), onConnected func()) error {
	pc, err := pgListenConn(ctx, sqlDB)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgListenCloseTimeout)
		defer cancel()
		_ = pc.Close(closeCtx)
	}()
	if _, err := pc.Exec(ctx, "LISTEN "+quotePGIdentifier(channel)); err != nil {
		return err
	}
	if onConnected != nil {
		onConnected()
	}
	for {
		notification, err := pc.WaitForNotification(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if onPayload != nil {
			onPayload(notification.Payload)
		}
	}
}

func pgListenConn(ctx context.Context, sqlDB *sql.DB) (*pgx.Conn, error) {
	if pc, ok, err := postgresconn.ConnectUnpooled(ctx, sqlDB); ok {
		return pc, err
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var cfg *pgx.ConnConfig
	rawErr := conn.Raw(func(driverConn any) error {
		sc, ok := driverConn.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("unsupported postgres driver connection %T", driverConn)
		}
		copied := sc.Conn().Config().Copy()
		copied.OnNotification = nil
		cfg = copied
		return nil
	})
	_ = conn.Close()
	if rawErr != nil {
		return nil, rawErr
	}
	return pgx.ConnectConfig(ctx, cfg)
}

func quotePGIdentifier(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

type memorySub struct {
	id      uint64
	channel string
	fn      func(payload string)
}

// MemoryNotifier is an in-process Notifier intended for multi-node unit tests.
type MemoryNotifier struct {
	mu     sync.Mutex
	nextID uint64
	subs   []memorySub
}

// NewMemoryNotifier creates an in-process pub/sub notifier for tests.
func NewMemoryNotifier() *MemoryNotifier {
	return &MemoryNotifier{}
}

// Notify delivers payload synchronously to all registered listeners on channel.
func (m *MemoryNotifier) Notify(ctx context.Context, channel, payload string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := ValidateIdentifier(channel); err != nil {
		return err
	}
	if len(payload) > MaxNotifyPayloadBytes {
		return fmt.Errorf("notify payload exceeds %d bytes (%d)", MaxNotifyPayloadBytes, len(payload))
	}
	m.mu.Lock()
	callbacks := make([]func(string), 0, len(m.subs))
	for _, sub := range m.subs {
		if sub.channel == channel && sub.fn != nil {
			callbacks = append(callbacks, sub.fn)
		}
	}
	m.mu.Unlock()

	for _, fn := range callbacks {
		fn(payload)
	}
	return nil
}

// Listen registers onPayload on channel until ctx is cancelled.
func (m *MemoryNotifier) Listen(ctx context.Context, channel string, onPayload func(payload string)) error {
	if err := ValidateIdentifier(channel); err != nil {
		return err
	}
	m.mu.Lock()
	m.nextID++
	id := m.nextID
	m.subs = append(m.subs, memorySub{id: id, channel: channel, fn: onPayload})
	m.mu.Unlock()

	<-ctx.Done()

	m.mu.Lock()
	for i, sub := range m.subs {
		if sub.id == id {
			m.subs = append(m.subs[:i], m.subs[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
	return ctx.Err()
}
