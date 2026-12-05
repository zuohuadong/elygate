package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/fasthttp/router"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type fakeRoutingShadowController struct {
	status       RoutingShadowStatus
	getErr       error
	configureErr error
	clearErr     error
	configured   []RoutingShadowConfig
	clearedCalls int
}

func (f *fakeRoutingShadowController) GetRoutingShadowStatus(context.Context) (RoutingShadowStatus, error) {
	if f.getErr != nil {
		return RoutingShadowStatus{}, f.getErr
	}
	return f.status, nil
}

func (f *fakeRoutingShadowController) ConfigureRoutingShadow(_ context.Context, store *Store, req RoutingShadowConfig, actor string) (RoutingShadowStatus, error) {
	if f.configureErr != nil {
		return RoutingShadowStatus{}, f.configureErr
	}
	f.configured = append(f.configured, req)
	f.status = RoutingShadowStatus{
		Active:      true,
		VersionID:   req.VersionID,
		VersionName: "candidate-v1",
		SampleRate:  req.SampleRate,
		QueueSize:   req.QueueSize,
		TotalReports: 1,
		MatchCount:  1,
		Reports: []RoutingShadowReportItem{{
			Timestamp:   time.Now().UTC(),
			RequestType: "chat_completion",
			Provider:    "openai",
			Model:       "gpt-4o",
			Match:       true,
		}},
	}
	if store != nil {
		_ = store.AppendAudit(context.Background(), actor, "routing-shadow.configure", "routing-shadow", req.VersionID)
	}
	return f.status, nil
}

func (f *fakeRoutingShadowController) ClearRoutingShadow(_ context.Context, store *Store, actor string) (RoutingShadowStatus, error) {
	if f.clearErr != nil {
		return RoutingShadowStatus{}, f.clearErr
	}
	f.clearedCalls++
	prevID := f.status.VersionID
	if prevID == "" {
		prevID = "none"
	}
	f.status = RoutingShadowStatus{Reports: []RoutingShadowReportItem{}}
	if store != nil {
		_ = store.AppendAudit(context.Background(), actor, "routing-shadow.clear", "routing-shadow", prevID)
	}
	return f.status, nil
}

func routingShadowRouter(store *Store, controller RoutingShadowController) *router.Router {
	r := router.New()
	h := NewHandler(store, nil)
	h.SetRoutingShadowController(controller)
	h.RegisterRoutingShadowRoutes(r)
	return r
}

func TestRoutingShadowHTTPGuardsValidationAndLifecycle(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	controller := &fakeRoutingShadowController{}
	r := routingShadowRouter(store, controller)

	// Unauthenticated / bypassed / wrong media type / wrong origin must all fail closed.
	serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "GET", path: "/api/control-plane/routing/shadow", status: 401,
	})
	serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "PUT", path: "/api/control-plane/routing/shadow", body: `{}`, mediaType: "application/json", status: 401,
	})
	serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "PUT", path: "/api/control-plane/routing/shadow", body: `{}`, mediaType: "application/json",
		admin: true, bypass: true, status: 403,
	})
	serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "PUT", path: "/api/control-plane/routing/shadow", body: `{}`, mediaType: "text/plain",
		admin: true, status: 415,
	})
	serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "DELETE", path: "/api/control-plane/routing/shadow", body: `{}`, mediaType: "application/json",
		admin: true, origin: "https://evil.example", status: 403,
	})

	// Invalid payloads fail with 400.
	validID := uuid.NewString()
	for _, body := range []string{
		"",
		`{`,
		`{"version_id":"not-a-uuid","sample_rate":0.5}`,
		`{"version_id":"` + validID + `","sample_rate":0}`,
		`{"version_id":"` + validID + `","sample_rate":1.5}`,
		`{"version_id":"` + validID + `","sample_rate":0.25,"queue_size":-1}`,
		`{"version_id":"` + validID + `","sample_rate":0.25,"queue_size":5000}`,
		`{"version_id":"` + validID + `","sample_rate":0.25,"unknown":true}`,
	} {
		serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
			method: "PUT", path: "/api/control-plane/routing/shadow", body: body,
			mediaType: "application/json", admin: true, status: 400,
		})
	}
	require.Empty(t, controller.configured)

	// Valid PUT defaults queue_size=128 and updates status + audit log.
	putCtx := serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "PUT", path: "/api/control-plane/routing/shadow",
		body: `{"version_id":"` + validID + `","sample_rate":0.25}`,
		mediaType: "application/json", admin: true, status: 200,
	})
	var status RoutingShadowStatus
	require.NoError(t, json.Unmarshal(putCtx.Response.Body(), &status))
	require.True(t, status.Active)
	require.Equal(t, validID, status.VersionID)
	require.Equal(t, 0.25, status.SampleRate)
	require.Equal(t, defaultRoutingShadowQueueSize, status.QueueSize)
	require.Len(t, status.Reports, 1)

	getCtx := serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "GET", path: "/api/control-plane/routing/shadow", admin: true, status: 200,
	})
	var readBack RoutingShadowStatus
	require.NoError(t, json.Unmarshal(getCtx.Response.Body(), &readBack))
	require.Equal(t, status, readBack)

	delCtx := serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "DELETE", path: "/api/control-plane/routing/shadow",
		body: `{}`, mediaType: "application/json", admin: true, status: 200,
	})
	var cleared RoutingShadowStatus
	require.NoError(t, json.Unmarshal(delCtx.Response.Body(), &cleared))
	require.False(t, cleared.Active)
	require.Equal(t, 1, controller.clearedCalls)

	events, err := store.ListAudit(t.Context(), 10)
	require.NoError(t, err)
	require.Len(t, events, 2)
	require.Equal(t, "routing-shadow.clear", events[0].Action)
	require.Equal(t, "routing-shadow.configure", events[1].Action)
}

func TestRoutingShadowHTTPUnavailableController(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	r := routingShadowRouter(store, nil)

	getCtx := serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "GET", path: "/api/control-plane/routing/shadow", admin: true, status: 200,
	})
	var idle RoutingShadowStatus
	require.NoError(t, json.Unmarshal(getCtx.Response.Body(), &idle))
	require.False(t, idle.Active)
	require.NotNil(t, idle.Reports)

	serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "PUT", path: "/api/control-plane/routing/shadow",
		body: `{"version_id":"` + uuid.NewString() + `","sample_rate":1}`,
		mediaType: "application/json", admin: true, status: 503,
	})
	serveRoutingDraftRequest(t, r, routingDraftHTTPRequest{
		method: "DELETE", path: "/api/control-plane/routing/shadow",
		body: `{}`, mediaType: "application/json", admin: true, status: 503,
	})

	errController := &fakeRoutingShadowController{
		configureErr: errors.Join(ErrRoutingShadowRequest, errors.New("compile failed")),
	}
	errRouter := routingShadowRouter(store, errController)
	serveRoutingDraftRequest(t, errRouter, routingDraftHTTPRequest{
		method: "PUT", path: "/api/control-plane/routing/shadow",
		body: `{"version_id":"` + uuid.NewString() + `","sample_rate":1}`,
		mediaType: "application/json", admin: true, status: 400,
	})
}
