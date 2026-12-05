package controlplane

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	configtables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/logstore"
	"github.com/maximhq/bifrost/plugins/logging"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

// snapshotLogManager is the test double the usage-reconciliation tests build
// on: it supplies only the optional reader interfaces and leaves the rest of
// the LogManager contract nil, which the handlers never call on this path.
type snapshotLogManager struct {
	logging.LogManager
	logstore.UsageLogReader
	logstore.UsageLogSnapshotReader
	logstore.UsageLogFingerprintReader
}

func (m *snapshotLogManager) ScanUsageLogs(ctx context.Context, visit func([]logstore.Log) error) error {
	return m.UsageLogReader.ScanUsageLogs(ctx, visit)
}

func (m *snapshotLogManager) UsageLogSnapshotComplete() bool {
	if m.UsageLogSnapshotReader == nil {
		return true
	}
	return m.UsageLogSnapshotReader.UsageLogSnapshotComplete()
}

func (m *snapshotLogManager) UsageLogFingerprint(ctx context.Context) (logstore.UsageLogFingerprint, error) {
	if m.UsageLogFingerprintReader == nil {
		return logstore.UsageLogFingerprint{}, logstore.ErrUsageLogFingerprintUnsupported
	}
	return m.UsageLogFingerprintReader.UsageLogFingerprint(ctx)
}

type fingerprintSnapshotLogManager struct {
	logging.LogManager
	logstore.UsageLogReader
	logstore.UsageLogFingerprintReader
}

func TestApplicationKeyRouterBodylessMutations(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	ctx := context.Background()
	project := &Project{Name: "Router contract"}
	require.NoError(t, store.CreateProject(ctx, project))
	app := &Application{ProjectID: project.ID, Name: "API"}
	require.NoError(t, store.CreateApplication(ctx, app))
	key, err := store.CreateApplicationKey(ctx, app.ID, "router-key", "", nil, "test")
	require.NoError(t, err)
	r := router.New()
	NewHandler(store, nil).RegisterRoutes(r, func(next fasthttp.RequestHandler) fasthttp.RequestHandler {
		return func(ctx *fasthttp.RequestCtx) {
			ctx.SetUserValue(schemas.IsLocalAdminContextKey, true)
			next(ctx)
		}
	})
	base := "/api/control-plane/applications/" + app.ID
	for _, operation := range []struct {
		method, path string
		status       int
	}{
		{"POST", base + "/keys/" + key.VirtualKeyID + "/rotate", 200},
		{"DELETE", base + "/keys/" + key.VirtualKeyID, 204},
		{"DELETE", base + "/virtual-key-binding", 204},
	} {
		if operation.path == base+"/virtual-key-binding" {
			_, err := store.CreateApplicationKey(ctx, app.ID, "binding-key", "", nil, "test")
			require.NoError(t, err)
		}
		request := &fasthttp.RequestCtx{}
		request.Request.SetRequestURI("http://admin.example.test" + operation.path)
		request.Request.Header.SetMethod(operation.method)
		request.Request.Header.SetContentType("application/json")
		request.Request.Header.Set("Origin", "http://admin.example.test")
		r.Handler(request)
		require.Equal(t, operation.status, request.Response.StatusCode(), string(request.Response.Body()))
	}
}

type recordingVirtualKeyLifecycle struct {
	reloaded  []string
	removed   []string
	reloadErr error
	removeErr error
}

func (r *recordingVirtualKeyLifecycle) ReloadVirtualKey(_ context.Context, id string, _ ...livestore.RefreshOption) (*configtables.TableVirtualKey, error) {
	r.reloaded = append(r.reloaded, id)
	return nil, r.reloadErr
}

func (r *recordingVirtualKeyLifecycle) RemoveVirtualKey(_ context.Context, id string) error {
	r.removed = append(r.removed, id)
	return r.removeErr
}

func TestAdminAccessMiddlewareRequiresAuthenticatedAdmin(t *testing.T) {
	h := &Handler{}
	called := false
	middleware := h.AdminAccessMiddleware()(func(ctx *fasthttp.RequestCtx) {
		called = true
		ctx.SetStatusCode(fasthttp.StatusNoContent)
	})

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetMethod(fasthttp.MethodPost)
	ctx.Request.Header.SetContentType("application/json")
	ctx.SetUserValue(schemas.BifrostContextKeyAuthBypassed, true)
	middleware(ctx)

	require.False(t, called)
	require.Equal(t, fasthttp.StatusForbidden, ctx.Response.StatusCode())
}

func TestAdminAccessMiddlewareRejectsCrossOriginAndNonJSONWrites(t *testing.T) {
	h := &Handler{}
	middleware := h.AdminAccessMiddleware()(func(ctx *fasthttp.RequestCtx) {
		ctx.SetStatusCode(fasthttp.StatusNoContent)
	})

	nonJSON := &fasthttp.RequestCtx{}
	nonJSON.Request.Header.SetMethod(fasthttp.MethodPost)
	nonJSON.Request.Header.SetContentType("text/plain")
	nonJSON.SetUserValue(schemas.IsLocalAdminContextKey, true)
	middleware(nonJSON)
	require.Equal(t, fasthttp.StatusUnsupportedMediaType, nonJSON.Response.StatusCode())

	crossOrigin := &fasthttp.RequestCtx{}
	crossOrigin.Request.Header.SetMethod(fasthttp.MethodPost)
	crossOrigin.Request.Header.SetContentType("application/json")
	crossOrigin.Request.SetHost("admin.example.test")
	crossOrigin.Request.Header.Set("Origin", "https://attacker.example.test")
	crossOrigin.SetUserValue(schemas.IsLocalAdminContextKey, true)
	middleware(crossOrigin)
	require.Equal(t, fasthttp.StatusForbidden, crossOrigin.Response.StatusCode())

	spoofedForwardedHost := &fasthttp.RequestCtx{}
	spoofedForwardedHost.Request.Header.SetMethod(fasthttp.MethodPost)
	spoofedForwardedHost.Request.Header.SetContentType("application/json")
	spoofedForwardedHost.Request.SetHost("admin.example.test")
	spoofedForwardedHost.Request.Header.Set("Origin", "https://attacker.example.test")
	spoofedForwardedHost.Request.Header.Set("X-Forwarded-Host", "attacker.example.test")
	spoofedForwardedHost.SetUserValue(schemas.IsLocalAdminContextKey, true)
	middleware(spoofedForwardedHost)
	require.Equal(t, fasthttp.StatusForbidden, spoofedForwardedHost.Response.StatusCode())

	sameOrigin := &fasthttp.RequestCtx{}
	sameOrigin.Request.Header.SetMethod(fasthttp.MethodPost)
	sameOrigin.Request.Header.SetContentType("application/json")
	sameOrigin.Request.SetHost("admin.example.test")
	sameOrigin.Request.Header.Set("Origin", "https://admin.example.test")
	sameOrigin.SetUserValue(schemas.IsLocalAdminContextKey, true)
	middleware(sameOrigin)
	require.Equal(t, fasthttp.StatusNoContent, sameOrigin.Response.StatusCode())
}

func TestUsageQueryReturnsEffectivePagination(t *testing.T) {
	h := &Handler{}
	ctx := &fasthttp.RequestCtx{}
	ctx.QueryArgs().Set("limit", "0")
	ctx.QueryArgs().Set("offset", "-3")

	query, err := h.usageQuery(ctx)
	require.NoError(t, err)
	require.Equal(t, 100, query.Limit)
	require.Zero(t, query.Offset)
}

func TestUsageQueryParsesFiltersAndRejectsMalformedTimes(t *testing.T) {
	h := &Handler{}
	ctx := &fasthttp.RequestCtx{}
	ctx.QueryArgs().Set("project_id", "project-1")
	ctx.QueryArgs().Set("application_id", "application-1")
	ctx.QueryArgs().Set("start_time", "2026-09-13T00:00:00+08:00")
	ctx.QueryArgs().Set("end_time", "2026-09-13T01:00:00+08:00")

	query, err := h.usageQuery(ctx)
	require.NoError(t, err)
	require.Equal(t, "project-1", query.ProjectID)
	require.Equal(t, "application-1", query.ApplicationID)
	require.Equal(t, "2026-09-12T16:00:00Z", query.StartTime.UTC().Format(time.RFC3339))
	require.Equal(t, "2026-09-12T17:00:00Z", query.EndTime.UTC().Format(time.RFC3339))

	ctx.QueryArgs().Set("start_time", "not-a-time")
	_, err = h.usageQuery(ctx)
	require.EqualError(t, err, "start_time must be RFC3339")

	ctx.QueryArgs().Set("start_time", "2026-09-13T02:00:00Z")
	ctx.QueryArgs().Set("end_time", "2026-09-13T01:00:00Z")
	_, err = h.usageQuery(ctx)
	require.EqualError(t, err, "start_time must be before end_time")
}

func TestUsageQueryParsesSessionTreeFilters(t *testing.T) {
	h := &Handler{}
	ctx := &fasthttp.RequestCtx{}
	ctx.QueryArgs().Set("session_id", "child-1")
	ctx.QueryArgs().Set("parent_session_id", "parent-1")
	ctx.QueryArgs().Set("agent_name", "reviewer")
	ctx.QueryArgs().Set("tree_session_id", "parent-1")
	ctx.QueryArgs().Set("is_subagent", "true")
	ctx.QueryArgs().Set("is_fork", "false")

	query, err := h.usageQuery(ctx)
	require.NoError(t, err)
	require.Equal(t, "child-1", query.SessionID)
	require.Equal(t, "parent-1", query.ParentSessionID)
	require.Equal(t, "reviewer", query.AgentName)
	require.Equal(t, "parent-1", query.TreeSessionID)
	require.NotNil(t, query.IsSubagent)
	require.True(t, *query.IsSubagent)
	require.NotNil(t, query.IsFork)
	require.False(t, *query.IsFork)

	ctx.QueryArgs().Set("is_subagent", "maybe")
	_, err = h.usageQuery(ctx)
	require.EqualError(t, err, "is_subagent must be a boolean")
}

func TestUsageSummaryRouterRequiresAdminAndValidFilters(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	require.NoError(t, store.db(context.Background()).Create(&UsageLedgerEntry{
		ID: "router-summary", SourceLogID: "router-summary", OccurredAt: time.Now().UTC(),
		ProjectID: "summary-project", ApplicationID: "summary-app", Status: "success", TotalTokens: 15, Cost: 0.42,
	}).Error)
	r := router.New()
	NewHandler(store, nil).RegisterRoutes(r)
	for _, tc := range []struct {
		name, query   string
		admin, bypass bool
		status        int
	}{
		{"anonymous", "", false, false, fasthttp.StatusUnauthorized},
		{"bypassed", "", true, true, fasthttp.StatusForbidden},
		{"malformed-time", "?start_time=not-a-time", true, false, fasthttp.StatusBadRequest},
		{"reversed-window", "?start_time=2026-09-14T00:00:00Z&end_time=2026-09-13T00:00:00Z", true, false, fasthttp.StatusBadRequest},
		{"invalid-boolean", "?is_fork=maybe", true, false, fasthttp.StatusBadRequest},
		{"summary", "?project_id=summary-project&limit=1&offset=1000", true, false, fasthttp.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := &fasthttp.RequestCtx{}
			request.Request.SetRequestURI("http://admin.example.test/api/control-plane/usage/summary" + tc.query)
			request.SetUserValue(schemas.IsLocalAdminContextKey, tc.admin)
			request.SetUserValue(schemas.BifrostContextKeyAuthBypassed, tc.bypass)
			r.Handler(request)
			require.Equal(t, tc.status, request.Response.StatusCode(), string(request.Response.Body()))
			if tc.status == fasthttp.StatusOK {
				var summary UsageSummary
				require.NoError(t, json.Unmarshal(request.Response.Body(), &summary))
				require.EqualValues(t, 1, summary.Requests)
				require.EqualValues(t, 15, summary.TotalTokens)
				require.InDelta(t, 0.42, summary.Cost, 0.000001)
			}
		})
	}
}

func TestUsageSummaryPropagatesSyncAndDatabaseFailures(t *testing.T) {
	t.Run("sync", func(t *testing.T) {
		store, _ := testControlPlaneStore(t)
		h := NewHandler(store, &failingFingerprintLogManager{
			snapshotLogManager: &snapshotLogManager{UsageLogReader: &countingUsageReader{}},
			err:                errors.New("usage source unavailable"),
		})
		request := &fasthttp.RequestCtx{}
		h.usageSummary(request)
		require.Equal(t, fasthttp.StatusInternalServerError, request.Response.StatusCode())
		require.Contains(t, string(request.Response.Body()), "usage source unavailable")
	})
	t.Run("database", func(t *testing.T) {
		store, _ := testControlPlaneStore(t)
		require.NoError(t, store.db(context.Background()).Migrator().DropTable(&UsageLedgerEntry{}))
		request := &fasthttp.RequestCtx{}
		NewHandler(store, nil).usageSummary(request)
		require.Equal(t, fasthttp.StatusInternalServerError, request.Response.StatusCode())
		require.NotContains(t, string(request.Response.Body()), `"requests":0`)
	})
}

func TestUsageDimensionFiltersMatchListSummaryAndExport(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	ctx := context.Background()
	start := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	rows := []UsageLedgerEntry{
		{ID: "a", UserID: ptr("alice"), Provider: "openai", Model: "mini", Cost: 1},
		{ID: "b", UserID: ptr("alice"), Provider: "openai", Model: "large", Cost: 2},
		{ID: "c", UserID: ptr("bob"), Provider: "other", Model: "mini", Cost: 4},
		{ID: "d", Provider: "openai", Model: "mini", Cost: 8},
		{ID: "e", UserID: ptr(" alice "), Provider: "custom%_provider", Model: "fine/tuned?x& y", Cost: 16},
		{ID: "f", UserID: ptr("=2+3"), Provider: "other", Model: "mini", Cost: 32},
	}
	for i := range rows {
		rows[i].SourceLogID = rows[i].ID
		rows[i].ProjectID, rows[i].ApplicationID = "project", "app"
		rows[i].OccurredAt = start.Add(time.Duration(i) * time.Second)
		rows[i].Status, rows[i].TotalTokens = "success", i+1
	}
	require.NoError(t, store.db(ctx).Create(&rows).Error)
	r := router.New()
	NewHandler(store, nil).RegisterRoutes(r)
	// 边界：缺省/空/独立/交集/无结果；大小写/空白/通配符/SQL 字面量；分页不限制汇总或导出。
	for _, tc := range []struct {
		name, query string
		ids         string
	}{
		{"omitted", "", "fedcba"},
		{"empty", "user_id=&provider=&model=", "fedcba"},
		{"user", "user_id=alice", "ba"},
		{"provider", "provider=openai", "dba"},
		{"model", "model=mini", "fdca"},
		{"intersection", "user_id=alice&provider=openai&model=mini", "a"},
		{"case sensitive", "user_id=ALICE", ""},
		{"opaque spaces", "user_id=" + url.QueryEscape(" alice "), "e"},
		{"special model", "model=" + url.QueryEscape("fine/tuned?x& y"), "e"},
		{"literal wildcard", "provider=" + url.QueryEscape("custom%_provider"), "e"},
		{"no wildcard expansion", "model=%25", ""},
		{"SQL literal", "user_id=" + url.QueryEscape("' OR 1=1 --"), ""},
		{"scope intersection", "user_id=alice&project_id=other", ""},
		{"time intersection", "model=mini&start_time=2026-10-27T00:00:01Z&end_time=2026-10-27T00:00:03Z", "c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := func(path string) *fasthttp.RequestCtx {
				request := &fasthttp.RequestCtx{}
				request.Request.SetRequestURI("http://admin.example.test/api/control-plane/usage" + path + "?" + tc.query + "&limit=1&offset=1")
				request.SetUserValue(schemas.IsLocalAdminContextKey, true)
				r.Handler(request)
				require.Equal(t, fasthttp.StatusOK, request.Response.StatusCode(), "%s", request.Response.Body())
				return request
			}
			var list struct {
				Data       []UsageLedgerEntry  `json:"data"`
				Pagination struct{ Total int } `json:"pagination"`
			}
			require.NoError(t, json.Unmarshal(call("").Response.Body(), &list))
			require.Equal(t, len(tc.ids), list.Pagination.Total)
			if len(tc.ids) > 1 {
				require.Len(t, list.Data, 1)
				require.Equal(t, tc.ids[1:2], list.Data[0].ID)
			} else {
				require.Empty(t, list.Data)
			}
			var summary UsageSummary
			require.NoError(t, json.Unmarshal(call("/summary").Response.Body(), &summary))
			require.EqualValues(t, len(tc.ids), summary.Requests)
			var expectedCost float64
			var expectedTokens int64
			for _, row := range rows {
				if strings.Contains(tc.ids, row.ID) {
					expectedCost += row.Cost
					expectedTokens += int64(row.TotalTokens)
				}
			}
			require.EqualValues(t, len(tc.ids), summary.SuccessfulRequests)
			require.Equal(t, expectedTokens, summary.TotalTokens)
			require.InDelta(t, expectedCost, summary.Cost, 0.000001)
			export := call("/export")
			require.Contains(t, string(export.Response.Header.ContentType()), "text/csv")
			records, err := csv.NewReader(strings.NewReader(string(export.Response.Body()))).ReadAll()
			require.NoError(t, err)
			require.Len(t, records, len(tc.ids)+1)
			require.Contains(t, records[0], "user_id")
			for i, id := range tc.ids {
				userColumn := -1
				for j, column := range records[0] {
					if column == "user_id" {
						userColumn = j
					}
				}
				original := rows[int(id-'a')].UserID
				wantUser := ""
				if original != nil {
					wantUser = *original
				}
				if wantUser == "=2+3" {
					wantUser = "'=2+3"
				}
				require.Equal(t, wantUser, records[i+1][userColumn])
			}
		})
	}
}

func TestUsageCSVTextProtectsFormulaCells(t *testing.T) {
	// 边界：空/普通/带引号逗号/原始空白；各公式前缀与前导控制符/BOM；可空字符串。
	for _, tc := range []struct{ raw, want string }{
		{"", ""}, {"alice", "alice"}, {" alice ", " alice "}, {"a,\"b\"", "a,\"b\""},
		{"=2+3", "'=2+3"}, {"+cmd", "'+cmd"}, {"-1", "'-1"}, {"@SUM(A1)", "'@SUM(A1)"},
		{" \t\r\n=cmd", "' \t\r\n=cmd"}, {"\ufeff=cmd", "'\ufeff=cmd"}, {"\tname", "\tname"}, {"'safe", "'safe"},
	} {
		require.Equal(t, tc.want, csvText(tc.raw))
		require.Equal(t, tc.want, csvOptionalString(&tc.raw))
	}
	require.Empty(t, csvOptionalString(nil))
}

func TestUsageCSVExportProtectsTextWithoutRewritingNumericCosts(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	require.NoError(t, store.db(context.Background()).Create(&UsageLedgerEntry{
		ID: "formula", SourceLogID: "formula", OccurredAt: time.Now().UTC(),
		ProjectID: "=project", ApplicationID: "+app", VirtualKeyID: "-key", UserID: ptr("@user"),
		Provider: " \t=provider", Model: "\ufeff=model", SessionID: ptr("+session"),
		ParentSessionID: ptr("-parent"), AgentName: ptr("@agent"), SessionClientType: ptr("=client"),
		Status: "=status", PromptTokens: 1, OutputTokens: 2, TotalTokens: 3, Cost: -0.1,
	}).Error)
	request := &fasthttp.RequestCtx{}
	NewHandler(store, nil).exportUsage(request)
	require.Equal(t, fasthttp.StatusOK, request.Response.StatusCode())
	records, err := csv.NewReader(strings.NewReader(string(request.Response.Body()))).ReadAll()
	require.NoError(t, err)
	require.Len(t, records, 2)
	require.Equal(t, []string{
		"'=project", "'+app", "'-key", "'@user", "' \t=provider", "'\ufeff=model",
		"'+session", "'-parent", "'@agent", "'=client", "false", "false", "'=status", "1", "2", "3", "-0.10000000",
	}, records[1][1:])
}

func TestCheckVirtualKeyAccessHonorsApplicationBindingLifecycle(t *testing.T) {
	store, cs := testControlPlaneStore(t)
	active := true
	require.NoError(t, cs.CreateVirtualKey(context.Background(), &configtables.TableVirtualKey{ID: "vk-handler", Name: "vk-handler", Value: *schemas.NewSecretVar("sk-handler"), IsActive: &active, CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	h := NewHandler(store, nil)

	// Unbound keys remain compatible with the existing OSS behavior.
	require.NoError(t, h.CheckVirtualKeyAccess(context.Background(), "vk-handler"))

	project := &Project{Name: "Gateway"}
	require.NoError(t, store.CreateProject(context.Background(), project))
	app := &Application{ProjectID: project.ID, Name: "Worker"}
	require.NoError(t, store.CreateApplication(context.Background(), app))
	_, err := store.BindVirtualKey(context.Background(), app.ID, "vk-handler", nil)
	require.NoError(t, err)
	require.NoError(t, h.CheckVirtualKeyAccess(context.Background(), "vk-handler"))
	require.NoError(t, store.RevokeBinding(context.Background(), app.ID))
	require.EqualError(t, h.CheckVirtualKeyAccess(context.Background(), "vk-handler"), "application credential binding is revoked or expired")

	expires := time.Now().UTC().Add(-time.Minute)
	_, err = store.BindVirtualKey(context.Background(), app.ID, "vk-handler", &expires)
	require.NoError(t, err)
	require.EqualError(t, h.CheckVirtualKeyValueAccess(context.Background(), "sk-handler"), "application credential binding is revoked or expired")
}

func TestApplicationKeyHandlersCreateRotateAndRevoke(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	project := &Project{Name: "Handlers"}
	require.NoError(t, store.CreateProject(context.Background(), project))
	app := &Application{ProjectID: project.ID, Name: "API"}
	require.NoError(t, store.CreateApplication(context.Background(), app))
	lifecycle := &recordingVirtualKeyLifecycle{}
	h := NewHandler(store, nil, lifecycle)

	createCtx := &fasthttp.RequestCtx{}
	createCtx.SetUserValue("application_id", app.ID)
	createCtx.Request.SetBodyString(`{"name":"api-key"}`)
	h.createApplicationKey(createCtx)
	require.Equal(t, fasthttp.StatusCreated, createCtx.Response.StatusCode())
	var created ApplicationKey
	require.NoError(t, json.Unmarshal(createCtx.Response.Body(), &created))
	require.NotEmpty(t, created.Value)
	require.Equal(t, []string{created.VirtualKeyID}, lifecycle.reloaded)

	rotateCtx := &fasthttp.RequestCtx{}
	rotateCtx.SetUserValue("application_id", app.ID)
	rotateCtx.SetUserValue("virtual_key_id", created.VirtualKeyID)
	h.rotateApplicationKey(rotateCtx)
	require.Equal(t, fasthttp.StatusOK, rotateCtx.Response.StatusCode())
	var rotated ApplicationKey
	require.NoError(t, json.Unmarshal(rotateCtx.Response.Body(), &rotated))
	require.NotEqual(t, created.Value, rotated.Value)

	revokeCtx := &fasthttp.RequestCtx{}
	revokeCtx.SetUserValue("application_id", app.ID)
	revokeCtx.SetUserValue("virtual_key_id", created.VirtualKeyID)
	h.revokeApplicationKey(revokeCtx)
	require.Equal(t, fasthttp.StatusNoContent, revokeCtx.Response.StatusCode())
	require.Equal(t, []string{created.VirtualKeyID, created.VirtualKeyID, created.VirtualKeyID}, lifecycle.reloaded)
}

func TestSyncVirtualKeyRemovesStaleInMemoryKeyAfterReloadFailure(t *testing.T) {
	lifecycle := &recordingVirtualKeyLifecycle{reloadErr: errors.New("reload failed")}
	h := NewHandler(nil, nil, lifecycle)
	err := h.syncVirtualKey(context.Background(), "vk-stale")
	require.EqualError(t, err, "reload failed")
	require.Equal(t, []string{"vk-stale"}, lifecycle.removed)
}

func TestRotationTombstoneRejectsOldValueWhenMemorySyncFails(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	project := &Project{Name: "Fail closed"}
	require.NoError(t, store.CreateProject(context.Background(), project))
	app := &Application{ProjectID: project.ID, Name: "API"}
	require.NoError(t, store.CreateApplication(context.Background(), app))
	created, err := store.CreateApplicationKey(context.Background(), app.ID, "api-key-fail-closed", "", nil, "admin")
	require.NoError(t, err)

	lifecycle := &recordingVirtualKeyLifecycle{reloadErr: errors.New("reload failed"), removeErr: errors.New("remove failed")}
	h := NewHandler(store, nil, lifecycle)
	rotateCtx := &fasthttp.RequestCtx{}
	rotateCtx.SetUserValue("application_id", app.ID)
	rotateCtx.SetUserValue("virtual_key_id", created.VirtualKeyID)
	h.rotateApplicationKey(rotateCtx)
	require.Equal(t, fasthttp.StatusInternalServerError, rotateCtx.Response.StatusCode())
	require.EqualError(t, store.CheckVirtualKeyValueAccess(context.Background(), created.Value), "virtual key has been revoked or rotated")
}

type blockingUsageReader struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (r *blockingUsageReader) ScanUsageLogs(_ context.Context, visit func([]logstore.Log) error) error {
	r.calls.Add(1)
	close(r.started)
	<-r.release
	return visit(nil)
}

type cancelableUsageReader struct {
	calls   atomic.Int32
	started chan struct{}
}

func (r *cancelableUsageReader) ScanUsageLogs(ctx context.Context, visit func([]logstore.Log) error) error {
	call := r.calls.Add(1)
	if call == 1 {
		close(r.started)
		<-ctx.Done()
		return ctx.Err()
	}
	return visit(nil)
}

type blockingFingerprintUsageManager struct {
	snapshotLogManager
	scans            atomic.Int32
	fingerprintCalls atomic.Int32
	started          chan struct{}
	release          chan struct{}
}

func (m *blockingFingerprintUsageManager) ScanUsageLogs(_ context.Context, visit func([]logstore.Log) error) error {
	call := m.scans.Add(1)
	if call == 1 {
		close(m.started)
		<-m.release
	}
	return visit(nil)
}

func (m *blockingFingerprintUsageManager) UsageLogFingerprint(context.Context) (logstore.UsageLogFingerprint, error) {
	m.fingerprintCalls.Add(1)
	return logstore.UsageLogFingerprint{Digest: "stable-snapshot"}, nil
}

type forceAwareUsageReader struct {
	calls        atomic.Int32
	firstStarted chan struct{}
	firstRelease chan struct{}
}

func (r *forceAwareUsageReader) ScanUsageLogs(_ context.Context, visit func([]logstore.Log) error) error {
	call := r.calls.Add(1)
	if call == 1 {
		close(r.firstStarted)
		<-r.firstRelease
	}
	return visit(nil)
}

type coalescedFingerprintUsageManager struct {
	*snapshotLogManager
	scans             atomic.Int32
	fingerprintCalls  atomic.Int32
	aggregateOnly     bool
	firstStarted      chan struct{}
	secondFingerprint chan struct{}
	releaseFirst      chan struct{}
}

func (m *coalescedFingerprintUsageManager) ScanUsageLogs(ctx context.Context, visit func([]logstore.Log) error) error {
	call := m.scans.Add(1)
	if call == 1 {
		close(m.firstStarted)
		<-m.releaseFirst
	}
	return visit(nil)
}

func (m *coalescedFingerprintUsageManager) UsageLogFingerprint(context.Context) (logstore.UsageLogFingerprint, error) {
	call := m.fingerprintCalls.Add(1)
	if m.aggregateOnly {
		if call == 2 {
			close(m.secondFingerprint)
		}
		return logstore.UsageLogFingerprint{Count: 1}, nil
	}
	if call == 1 {
		return logstore.UsageLogFingerprint{Digest: "snapshot-before"}, nil
	}
	if call == 2 {
		close(m.secondFingerprint)
	}
	return logstore.UsageLogFingerprint{Digest: "snapshot-after"}, nil
}

type aggregateOnlyFingerprintReader struct{}

func (aggregateOnlyFingerprintReader) UsageLogFingerprint(context.Context) (logstore.UsageLogFingerprint, error) {
	return logstore.UsageLogFingerprint{Count: 1}, nil
}

type postScanFailFingerprintLogManager struct {
	*snapshotLogManager
	calls atomic.Int32
	err   error
}

func (m *postScanFailFingerprintLogManager) UsageLogFingerprint(context.Context) (logstore.UsageLogFingerprint, error) {
	if m.calls.Add(1) == 1 {
		return logstore.UsageLogFingerprint{Digest: "pre-scan"}, nil
	}
	return logstore.UsageLogFingerprint{}, m.err
}

type countingUsageReader struct{ calls atomic.Int32 }

func (r *countingUsageReader) ScanUsageLogs(_ context.Context, visit func([]logstore.Log) error) error {
	r.calls.Add(1)
	return visit(nil)
}

type unsupportedFingerprintLogManager struct{ *snapshotLogManager }

func (*unsupportedFingerprintLogManager) UsageLogFingerprint(context.Context) (logstore.UsageLogFingerprint, error) {
	return logstore.UsageLogFingerprint{}, logstore.ErrUsageLogFingerprintUnsupported
}

type failingFingerprintLogManager struct {
	*snapshotLogManager
	err error
}

func (m *failingFingerprintLogManager) UsageLogFingerprint(context.Context) (logstore.UsageLogFingerprint, error) {
	return logstore.UsageLogFingerprint{}, m.err
}

func TestSyncUsageCoalescesConcurrentReconciliation(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	reader := &blockingUsageReader{started: make(chan struct{}), release: make(chan struct{})}
	h := NewHandler(store, &snapshotLogManager{UsageLogReader: reader})

	firstDone := make(chan error, 1)
	go func() { firstDone <- h.syncUsage(context.Background(), nil, nil, false) }()
	<-reader.started

	secondDone := make(chan error, 1)
	go func() { secondDone <- h.syncUsage(context.Background(), nil, nil, false) }()
	// The second request must wait for the in-flight source scan rather than
	// opening a second full reconciliation.
	time.Sleep(20 * time.Millisecond)
	require.EqualValues(t, 1, reader.calls.Load())
	close(reader.release)
	require.NoError(t, <-firstDone)
	require.NoError(t, <-secondDone)
	require.EqualValues(t, 1, reader.calls.Load())

	// A follow-up read inside the reuse window should not rescan the source.
	require.NoError(t, h.syncUsage(context.Background(), nil, nil, false))
	require.EqualValues(t, 1, reader.calls.Load())
}

func TestSyncUsageWaitersDoNotFingerprintWhileOwnerIsRunning(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	manager := &blockingFingerprintUsageManager{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	h := NewHandler(store, manager)

	firstDone := make(chan error, 1)
	go func() { firstDone <- h.syncUsage(context.Background(), nil, nil, false) }()
	<-manager.started
	require.EqualValues(t, 1, manager.fingerprintCalls.Load(), "only the owner should read the initial fingerprint")

	secondDone := make(chan error, 1)
	go func() { secondDone <- h.syncUsage(context.Background(), nil, nil, false) }()
	time.Sleep(20 * time.Millisecond)
	require.EqualValues(t, 1, manager.fingerprintCalls.Load(), "waiters must not scan the source fingerprint while a run is active")

	close(manager.release)
	require.NoError(t, <-firstDone)
	require.NoError(t, <-secondDone)
	require.EqualValues(t, 1, manager.scans.Load(), "the stable fingerprint should let the waiter reuse the completed projection")
}

func TestSyncUsageHealthyWaiterRetriesAfterOwnerCancellation(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	reader := &cancelableUsageReader{started: make(chan struct{})}
	h := NewHandler(store, &snapshotLogManager{UsageLogReader: reader})

	ownerCtx, cancelOwner := context.WithCancel(context.Background())
	ownerDone := make(chan error, 1)
	go func() { ownerDone <- h.syncUsage(ownerCtx, nil, nil, false) }()
	<-reader.started

	waiterDone := make(chan error, 1)
	go func() { waiterDone <- h.syncUsage(context.Background(), nil, nil, false) }()
	cancelOwner()

	require.ErrorIs(t, <-ownerDone, context.Canceled)
	require.NoError(t, <-waiterDone)
	require.EqualValues(t, 2, reader.calls.Load(), "a healthy waiter should take over after owner cancellation")
}

func TestSyncUsageForcedCallerRunsAfterCoalescedScan(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	reader := &forceAwareUsageReader{firstStarted: make(chan struct{}), firstRelease: make(chan struct{})}
	h := NewHandler(store, &snapshotLogManager{UsageLogReader: reader})

	firstDone := make(chan error, 1)
	go func() { firstDone <- h.syncUsage(context.Background(), nil, nil, false) }()
	<-reader.firstStarted

	forcedDone := make(chan error, 1)
	go func() { forcedDone <- h.syncUsage(context.Background(), nil, nil, true) }()
	time.Sleep(20 * time.Millisecond)
	require.EqualValues(t, 1, reader.calls.Load())
	close(reader.firstRelease)
	require.NoError(t, <-firstDone)
	require.NoError(t, <-forcedDone)
	require.EqualValues(t, 2, reader.calls.Load())
}

func TestSyncUsageRechecksFingerprintAfterCoalescedScan(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	manager := &coalescedFingerprintUsageManager{
		snapshotLogManager: &snapshotLogManager{},
		firstStarted:       make(chan struct{}),
		secondFingerprint:  make(chan struct{}),
		releaseFirst:       make(chan struct{}),
	}
	h := NewHandler(store, manager)

	firstDone := make(chan error, 1)
	go func() { firstDone <- h.syncUsage(context.Background(), nil, nil, false) }()
	<-manager.firstStarted

	secondDone := make(chan error, 1)
	go func() { secondDone <- h.syncUsage(context.Background(), nil, nil, false) }()
	close(manager.releaseFirst)
	// The owner records the changed post-scan fingerprint after the source scan
	// is released; the waiter then retries and performs the second projection.
	<-manager.secondFingerprint

	require.NoError(t, <-firstDone)
	require.NoError(t, <-secondDone)
	require.EqualValues(t, 2, manager.scans.Load())
}

func TestSyncUsageReconcilesAfterAggregateOnlyCoalescedScan(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	manager := &coalescedFingerprintUsageManager{
		snapshotLogManager: &snapshotLogManager{},
		aggregateOnly:      true,
		firstStarted:       make(chan struct{}),
		secondFingerprint:  make(chan struct{}),
		releaseFirst:       make(chan struct{}),
	}
	h := NewHandler(store, manager)

	firstDone := make(chan error, 1)
	go func() { firstDone <- h.syncUsage(context.Background(), nil, nil, false) }()
	<-manager.firstStarted

	secondDone := make(chan error, 1)
	go func() { secondDone <- h.syncUsage(context.Background(), nil, nil, false) }()
	close(manager.releaseFirst)
	<-manager.secondFingerprint

	require.NoError(t, <-firstDone)
	require.NoError(t, <-secondDone)
	require.EqualValues(t, 2, manager.scans.Load())
}

func TestSyncUsageFallsBackWhenFingerprintsAreUnsupported(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	reader := &countingUsageReader{}
	manager := &unsupportedFingerprintLogManager{snapshotLogManager: &snapshotLogManager{UsageLogReader: reader}}
	h := NewHandler(store, manager)

	require.NoError(t, h.syncUsage(context.Background(), nil, nil, false))
	require.NoError(t, h.syncUsage(context.Background(), nil, nil, false))
	require.EqualValues(t, 1, reader.calls.Load())

	// The no-fingerprint fallback is a checkpoint TTL, not a permanent cache.
	// Once the checkpoint is stale, the next read must reconcile again.
	stale := time.Now().UTC().Add(-(usageReconcileMinInterval + time.Second))
	require.NoError(t, store.db(context.Background()).Model(&UsageLedgerCheckpoint{}).
		Where("id = 1").Update("updated_at", stale).Error)
	require.NoError(t, h.syncUsage(context.Background(), nil, nil, false))
	require.EqualValues(t, 2, reader.calls.Load())
}

func TestSyncUsageDoesNotCacheAggregateOnlyFingerprints(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	reader := &countingUsageReader{}
	manager := &fingerprintSnapshotLogManager{
		UsageLogReader:            reader,
		UsageLogFingerprintReader: aggregateOnlyFingerprintReader{},
	}
	h := NewHandler(store, manager)

	require.NoError(t, h.syncUsage(context.Background(), nil, nil, false))
	require.NoError(t, h.syncUsage(context.Background(), nil, nil, false))
	require.EqualValues(t, 2, reader.calls.Load())
}

func TestSyncUsageSurfacesFingerprintStoreErrors(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	reader := &countingUsageReader{}
	expected := errors.New("fingerprint store unavailable")
	manager := &failingFingerprintLogManager{
		snapshotLogManager: &snapshotLogManager{UsageLogReader: reader},
		err:                expected,
	}
	h := NewHandler(store, manager)

	require.ErrorIs(t, h.syncUsage(context.Background(), nil, nil, false), expected)
	require.Zero(t, reader.calls.Load())
}

func TestSyncUsageSurfacesPostScanFingerprintErrors(t *testing.T) {
	store, _ := testControlPlaneStore(t)
	reader := &countingUsageReader{}
	expected := errors.New("post-scan fingerprint store unavailable")
	manager := &postScanFailFingerprintLogManager{
		snapshotLogManager: &snapshotLogManager{UsageLogReader: reader},
		err:                expected,
	}
	h := NewHandler(store, manager)

	require.ErrorIs(t, h.syncUsage(context.Background(), nil, nil, false), expected)
	require.EqualValues(t, 1, reader.calls.Load())
}
