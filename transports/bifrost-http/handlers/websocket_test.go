package handlers

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fasthttp/router"
	"github.com/fasthttp/websocket"
	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

// panicWatchLogger counts broadcast errors that carry a recovered panic.
//
// sendMessageSafely converts panics into errors, so a panic inside the websocket
// library is only observable through the message the broadcaster logs.
type panicWatchLogger struct {
	mockLogger

	mu       sync.Mutex
	panics   atomic.Int64
	messages []string
}

func TestBroadcastNotificationTargetsMatchingRole(t *testing.T) {
	h, addr, stop := startWebSocketTestServer(t)
	defer stop()

	matching := dialWebSocket(t, addr)
	defer matching.Close()
	waitForClientCount(t, h, 1)
	matchingServerClient := snapshotClients(h)[0]
	matchingServerClient.roleID = 7
	matchingServerClient.hasRole = true

	nonMatching := dialWebSocket(t, addr)
	defer nonMatching.Close()
	waitForClientCount(t, h, 2)
	for _, client := range snapshotClients(h) {
		if client != matchingServerClient {
			client.roleID = 8
			client.hasRole = true
		}
	}

	h.BroadcastNotification(&schemas.Notification{
		ID: "notification-1", Audience: schemas.NotificationAudienceRoles, RoleIDs: []uint{7}, Severity: schemas.NotificationSeverityInfo,
		Title: "For role seven", Message: "message", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	})

	requireReadDeadline := time.Now().Add(time.Second)
	if err := matching.SetReadDeadline(requireReadDeadline); err != nil {
		t.Fatal(err)
	}
	_, payload, err := matching.ReadMessage()
	if err != nil {
		t.Fatalf("matching role did not receive notification: %v", err)
	}
	if !strings.Contains(string(payload), `"type":"notification"`) || !strings.Contains(string(payload), `"id":"notification-1"`) {
		t.Fatalf("unexpected notification payload: %s", payload)
	}

	if err := nonMatching.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, payload, err := nonMatching.ReadMessage(); err == nil {
		t.Fatalf("non-matching role received notification: %s", payload)
	}
}

func TestNotificationPublishOnceWebSocketAdminOnly(t *testing.T) {
	h, addr, stop := startWebSocketTestServer(t)
	defer stop()
	admin := dialWebSocket(t, addr)
	defer admin.Close()
	waitForClientCount(t, h, 1)
	adminClient := snapshotClients(h)[0]
	h.mu.Lock()
	adminClient.localAdmin = true
	h.mu.Unlock()
	member := dialWebSocket(t, addr)
	defer member.Close()
	waitForClientCount(t, h, 2)
	h.mu.Lock()
	for _, client := range h.clients {
		if client != adminClient {
			client.roleID, client.hasRole = 7, true
		}
	}
	h.mu.Unlock()
	service := &NotificationService{store: &idempotentRecordingNotificationStore{}, websocket: h, now: time.Now}
	id := uuid.NewString()
	input := schemas.NotificationInput{Audience: schemas.NotificationAudienceAdmin,
		Severity: schemas.NotificationSeverityWarning, Title: "Budget", Message: "Private amount"}
	for range 2 {
		_, err := service.PublishOnce(context.Background(), id, input)
		require.NoError(t, err)
	}
	require.NoError(t, admin.SetReadDeadline(time.Now().Add(time.Second)))
	_, payload, err := admin.ReadMessage()
	require.NoError(t, err)
	require.Contains(t, string(payload), id)
	require.NoError(t, admin.SetReadDeadline(time.Now().Add(100*time.Millisecond)))
	_, _, err = admin.ReadMessage()
	require.Error(t, err, "replays must not broadcast a duplicate")
	require.NoError(t, member.SetReadDeadline(time.Now().Add(100*time.Millisecond)))
	_, _, err = member.ReadMessage()
	require.Error(t, err, "ordinary roles must not receive private budget amounts")
}

type notificationSessionStore struct {
	configstore.ConfigStore
}

func (*notificationSessionStore) GetSession(_ context.Context, token string) (*tables.SessionsTable, error) {
	switch token {
	case "admin-session":
		return &tables.SessionsTable{ExpiresAt: time.Now().Add(time.Hour)}, nil
	case "expired-session":
		return &tables.SessionsTable{ExpiresAt: time.Now().Add(-time.Hour)}, nil
	default:
		return nil, nil
	}
}

func TestNotificationWebSocketAuthenticatedSessionAudience(t *testing.T) {
	tickets, err := NewWSTicketStore(liveStoreForTest(t))
	require.NoError(t, err)
	defer tickets.Stop()
	auth := &AuthMiddleware{store: &notificationSessionStore{}, wsTicketStore: tickets}
	auth.authConfig.Store(&configstore.AuthConfig{IsEnabled: true})
	h, addr, stop := startWebSocketTestServer(t, auth.APIMiddleware())
	defer stop()
	for _, mode := range []string{"ticket", "token", "cookie"} {
		t.Run(mode, func(t *testing.T) {
			for _, session := range []string{"admin-session", "expired-session", "invalid-session"} {
				path := "/ws"
				headers := http.Header{}
				switch mode {
				case "ticket":
					ticket, err := tickets.Issue(session)
					require.NoError(t, err)
					path += "?ticket=" + ticket
				case "token":
					path += "?token=" + session
				case "cookie":
					headers.Set("Cookie", "token="+session)
				}
				conn, response, err := websocket.DefaultDialer.Dial("ws://"+addr+path, headers)
				if response != nil {
					require.NoError(t, response.Body.Close())
				}
				if session != "admin-session" {
					require.Error(t, err)
					require.NotNil(t, response)
					require.Equal(t, http.StatusUnauthorized, response.StatusCode)
					continue
				}
				require.NoError(t, err)
				defer conn.Close()
				waitForClientCount(t, h, 1)
				notification := &schemas.Notification{ID: uuid.NewString(), Audience: schemas.NotificationAudienceAdmin,
					Severity: schemas.NotificationSeverityWarning, Title: "Budget", Message: "Private amount"}
				h.BroadcastNotification(notification)
				require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Second)))
				_, payload, err := conn.ReadMessage()
				require.NoError(t, err, "validated dashboard sessions receive administrator notifications")
				require.Contains(t, string(payload), notification.ID)
				require.NoError(t, conn.Close())
				waitForClientCount(t, h, 0)
			}
		})
	}
}

func (l *panicWatchLogger) Error(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if !strings.Contains(msg, "panic") {
		return
	}
	l.panics.Add(1)
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.messages) < 10 {
		l.messages = append(l.messages, msg)
	}
}

func (l *panicWatchLogger) recorded() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.messages...)
}

// startWebSocketTestServer serves the real /ws route on a random local port.
func startWebSocketTestServer(t *testing.T, middlewares ...schemas.BifrostHTTPMiddleware) (*WebSocketHandler, string, func()) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	h, err := NewWebSocketHandler(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	r := router.New()
	h.RegisterRoutes(r, middlewares...)

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		cancel()
		t.Fatalf("listen: %v", err)
	}

	// Stop() waits on the heartbeat goroutine's done channel, so the heartbeat
	// has to be running for the handler to be stoppable at all.
	h.StartHeartbeat()

	srv := &fasthttp.Server{Handler: r.Handler}
	go func() { _ = srv.Serve(ln) }()

	// Shutting down drains the heartbeat goroutine before the test returns.
	// Without that, it outlives the test and races the next SetLogger call on
	// the package-level logger.
	var once sync.Once
	return h, ln.Addr().String(), func() {
		once.Do(func() {
			h.Stop()
			_ = srv.Shutdown()
			cancel()
		})
	}
}

// waitForClientCount blocks until the handler's client map reaches want.
func waitForClientCount(t *testing.T, h *WebSocketHandler, want int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.RLock()
		got := len(h.clients)
		h.mu.RUnlock()
		if got == want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d connected websocket clients", want)
}

// dialWebSocket opens a client connection to the test server's /ws route.
//
// The handshake response is closed rather than discarded: on a failed upgrade it carries
// the server's real body, and on a successful one it is an empty placeholder, so closing
// it unconditionally is both correct and what bodyclose expects. It is closed inline
// rather than deferred because the disconnect-storm test dials in a loop, where deferred
// closes would pile up until the test returns.
func dialWebSocket(t *testing.T, addr string) *websocket.Conn {
	t.Helper()

	client, resp, err := websocket.DefaultDialer.Dial("ws://"+addr+"/ws", nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return client
}

// snapshotClients mirrors the snapshot BroadcastMarshaledMessage takes before
// it writes outside the handler lock.
func snapshotClients(h *WebSocketHandler) []*WebSocketClient {
	h.mu.RLock()
	defer h.mu.RUnlock()

	clients := make([]*WebSocketClient, 0, len(h.clients))
	for _, client := range h.clients {
		clients = append(clients, client)
	}
	return clients
}

// TestWebSocketWriteAfterHandlerReturn covers a broadcaster that snapshotted a
// client just before that client disconnected.
//
// Once the upgrade closure returns, fasthttp calls releaseHijackConn on the
// hijacked connection, which nils the embedded net.Conn and returns the wrapper
// to a pool. A write issued after that point dereferences the nil net.Conn deep
// inside the websocket library, and the panic leaves the connection's isWriting
// flag latched so every later write reports a bogus "concurrent write".
func TestWebSocketWriteAfterHandlerReturn(t *testing.T) {
	SetLogger(&mockLogger{})

	h, addr, stop := startWebSocketTestServer(t)
	defer stop()

	client := dialWebSocket(t, addr)
	waitForClientCount(t, h, 1)

	stale := snapshotClients(h)
	if len(stale) != 1 {
		t.Fatalf("expected 1 client in snapshot, got %d", len(stale))
	}

	// The client vanishes, the read loop fails, and the upgrade closure returns.
	_ = client.UnderlyingConn().Close()
	waitForClientCount(t, h, 0)
	time.Sleep(250 * time.Millisecond) // let fasthttp recycle the hijacked conn

	// Three writes: the first would nil-deref, the rest would report a
	// "concurrent write" that never happened.
	for i := range 3 {
		err := h.sendMessageSafely(stale[0], websocket.TextMessage, []byte(`{"type":"store_update"}`))
		if err == nil {
			t.Fatalf("write %d to a disconnected client unexpectedly succeeded", i+1)
		}
		if strings.Contains(err.Error(), "panic") {
			t.Fatalf("write %d panicked inside the websocket library: %v", i+1, err)
		}
	}
}

// TestWebSocketBroadcastDuringDisconnectStorm exercises the real race: a
// broadcast loop running while clients connect and drop.
func TestWebSocketBroadcastDuringDisconnectStorm(t *testing.T) {
	watcher := &panicWatchLogger{}
	SetLogger(watcher)
	defer SetLogger(&mockLogger{})

	h, addr, stop := startWebSocketTestServer(t)
	defer stop()

	done := make(chan struct{})
	var broadcasters sync.WaitGroup
	// t.Fatalf stops the test goroutine with runtime.Goexit, which runs deferred calls
	// but not the statements below them, and explicitly does not stop other goroutines.
	// The dial and both waitForClientCount calls in the loop can each end the test that
	// way, so the shutdown has to be deferred -- otherwise four goroutines keep
	// broadcasting for the rest of the package run, racing the package-level SetLogger
	// the next test performs.
	var stopBroadcastersOnce sync.Once
	stopBroadcasters := func() {
		stopBroadcastersOnce.Do(func() {
			close(done)
			broadcasters.Wait()
		})
	}
	// Registered after defer stop(), so LIFO drains the broadcasters before the handler
	// shuts down and before the logger is restored.
	defer stopBroadcasters()

	for range 4 {
		broadcasters.Add(1)
		go func() {
			defer broadcasters.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				h.BroadcastUpdatesToClients([]string{"Providers"})
			}
		}()
	}

	for range 40 {
		client := dialWebSocket(t, addr)
		waitForClientCount(t, h, 1)
		_ = client.UnderlyingConn().Close()
		waitForClientCount(t, h, 0)
	}

	stopBroadcasters()

	if n := watcher.panics.Load(); n > 0 {
		t.Fatalf("broadcasting during disconnects recovered %d panic(s): %v", n, watcher.recorded())
	}
}

// TestWebSocketStopClosesClients checks that Stop marks live clients closed so
// no write can reach them afterwards.
func TestWebSocketStopClosesClients(t *testing.T) {
	SetLogger(&mockLogger{})

	h, addr, stop := startWebSocketTestServer(t)
	defer stop()

	client := dialWebSocket(t, addr)
	defer client.Close()
	waitForClientCount(t, h, 1)

	stale := snapshotClients(h)
	stop() // calls h.Stop()

	if err := h.sendMessageSafely(stale[0], websocket.TextMessage, []byte(`{"type":"store_update"}`)); err == nil {
		t.Fatal("write to a stopped handler's client unexpectedly succeeded")
	} else if strings.Contains(err.Error(), "panic") {
		t.Fatalf("write after Stop panicked inside the websocket library: %v", err)
	}
}

// TestWebSocketCheckOriginAllowsSameOriginWithoutAllowlist pins issue #197: a
// deployment whose client.allowed_origins is stored as an empty list (the
// default config.json shape) must still accept the dashboard's own same-origin
// upgrade. Only the localhost fallback used to be implicit, so the panel's own
// wss://<public host>/ws handshake was rejected with 403 and live log streaming
// never connected.
func TestWebSocketCheckOriginAllowsSameOriginWithoutAllowlist(t *testing.T) {
	handler, err := NewWebSocketHandler(context.Background(), nil)
	require.NoError(t, err)
	checkOrigin := handler.getUpgrader().CheckOrigin
	require.NotNil(t, checkOrigin)

	newCtx := func(host, origin string) *fasthttp.RequestCtx {
		ctx := &fasthttp.RequestCtx{}
		ctx.Request.SetRequestURI("/ws")
		ctx.Request.Header.SetHost(host)
		if origin != "" {
			ctx.Request.Header.Set("Origin", origin)
		}
		return ctx
	}

	cases := []struct {
		name   string
		host   string
		origin string
		want   bool
	}{
		{"same origin", "lingxi.xai.xigu.team", "https://lingxi.xai.xigu.team", true},
		{"same origin with port", "gateway.example.com:8443", "https://gateway.example.com:8443", true},
		{"same origin behind tls proxy", "gateway.example.com", "https://gateway.example.com:443", true},
		{"same origin case insensitive", "Gateway.Example.com", "https://gateway.example.com", true},
		{"cross origin rejected", "lingxi.xai.xigu.team", "https://evil.example.com", false},
		{"suffix spoof rejected", "lingxi.xai.xigu.team", "https://lingxi.xai.xigu.team.evil.com", false},
		{"different port rejected", "gateway.example.com:8443", "https://gateway.example.com:9443", false},
		{"malformed origin rejected", "gateway.example.com", "not-a-url", false},
		{"no origin falls back to localhost only", "gateway.example.com", "", false},
		{"no origin localhost", "127.0.0.1:18080", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, checkOrigin(newCtx(tc.host, tc.origin)))
		})
	}
}

// TestWebSocketCheckOriginHonoursAllowlistWhenConfigured keeps the cross-origin
// contract intact: an explicit allowlist still gates non-same-origin upgrades.
func TestWebSocketCheckOriginHonoursAllowlistWhenConfigured(t *testing.T) {
	handler, err := NewWebSocketHandler(context.Background(), []string{"https://console.example.com"})
	require.NoError(t, err)
	checkOrigin := handler.getUpgrader().CheckOrigin

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetHost("gateway.example.com")
	ctx.Request.Header.Set("Origin", "https://console.example.com")
	require.True(t, checkOrigin(ctx))

	ctx = &fasthttp.RequestCtx{}
	ctx.Request.Header.SetHost("gateway.example.com")
	ctx.Request.Header.Set("Origin", "https://elsewhere.example.com")
	require.False(t, checkOrigin(ctx))
}
