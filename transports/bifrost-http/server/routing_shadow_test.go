package server

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/plugins/governance"
	"github.com/maximhq/bifrost/plugins/routing"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/controlplane"
	"github.com/stretchr/testify/require"
)

type shadowTestGovernancePlugin struct {
	governance.BaseGovernancePlugin
	store governance.GovernanceStore
}

func (p *shadowTestGovernancePlugin) GetName() string { return governance.PluginName }

func (p *shadowTestGovernancePlugin) GetGovernanceStore() governance.GovernanceStore {
	return p.store
}

func (p *shadowTestGovernancePlugin) GetBudgetAndRateLimitStatus(
	_ *schemas.BifrostContext,
	_ schemas.ModelProvider,
	_ string,
	_ map[string]float64,
	_ map[string]int64,
	_ map[string]int64,
) *governance.BudgetAndRateLimitStatus {
	return nil
}

func TestRoutingShadowLifecycleAndRingBuffer(t *testing.T) {
	srv, releases, _, _ := pendingRoutingActivation(t, activationRoutingRules)
	gs, err := governance.NewLocalGovernanceStore(t.Context(), governance.NewMockLogger(), nil, srv.Config.LiveStore, nil)
	require.NoError(t, err)
	t.Cleanup(gs.Close)

	existing := *srv.Config.BasePlugins.Load()
	withGov := append(existing, &shadowTestGovernancePlugin{store: gs})
	srv.Config.BasePlugins.Store(&withGov)

	// Seed a candidate routing policy version with a different target model so
	// live-vs-candidate mismatch can be observed cleanly on traffic.
	draft, err := releases.CreateRoutingDraft(t.Context(), controlplane.RoutingDraftContent{
		Name: "Shadow candidate",
		RulesJSON: `[{
			"name":"Candidate rule",
			"cel_expression":"model == \"gpt-4o-mini\"",
			"targets":[{"provider":"anthropic","model":"claude-3-5-sonnet","weight":1}]
		}]`,
		ChainMaxDepth: 4,
	})
	require.NoError(t, err)
	version, err := releases.CreateRoutingPolicyVersion(t.Context(), draft.ID, 1, "shadow-admin")
	require.NoError(t, err)

	status, err := srv.ConfigureRoutingShadow(t.Context(), releases, controlplane.RoutingShadowConfig{
		VersionID:  version.ID,
		SampleRate: 1.0,
		QueueSize:  64,
	}, "shadow-admin")
	require.NoError(t, err)
	require.True(t, status.Active)
	require.Equal(t, version.ID, status.VersionID)
	require.Equal(t, "Shadow candidate", status.VersionName)
	require.Equal(t, 1.0, status.SampleRate)
	require.Equal(t, 64, status.QueueSize)

	// Send one request through the live RoutingPlugin; it evaluates live rules
	// and asynchronously queues the candidate comparison.
	plugin, err := srv.getRoutingPlugin()
	require.NoError(t, err)
	reqCtx := schemas.NewBifrostContext(t.Context(), schemas.NoDeadline)
	defer reqCtx.Cancel()
	req := &schemas.BifrostRequest{
		RequestType: schemas.ChatCompletionRequest,
		ChatRequest: &schemas.BifrostChatRequest{
			Provider: schemas.OpenAI,
			Model:    "gpt-4o-mini",
		},
	}
	hookErr := plugin.PreRequestHook(reqCtx, req)
	require.NoError(t, hookErr)
	// Live request model must never be mutated by shadow evaluation; here live has
	// only "old-live" rule matching everything? Check that asynchronous report arrives.
	require.Eventually(t, func() bool {
		st, stErr := srv.GetRoutingShadowStatus(t.Context())
		return stErr == nil && st.TotalReports >= 1
	}, 3*time.Second, 20*time.Millisecond)

	// Clearing shadow detaches the evaluator and returns an inactive status.
	cleared, err := srv.ClearRoutingShadow(t.Context(), releases, "shadow-admin")
	require.NoError(t, err)
	require.False(t, cleared.Active)

	// Direct ring buffer overflow test verifies bounded capacity and newest-first order.
	srv.routingShadow.mu.Lock()
	srv.routingShadow.active = true
	srv.routingShadow.reports = nil
	srv.routingShadow.head = 0
	srv.routingShadow.count = 0
	srv.routingShadow.totalReports = 0
	srv.routingShadow.matchCount = 0
	srv.routingShadow.mismatchCount = 0
	srv.routingShadow.errorCount = 0
	srv.routingShadow.mu.Unlock()

	for i := 0; i < routingShadowHistoryCapacity+25; i++ {
		srv.recordRoutingShadowReport(routingPluginReportFixture(i))
	}
	overflowStatus, err := srv.GetRoutingShadowStatus(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, routingShadowHistoryCapacity+25, overflowStatus.TotalReports)
	require.Len(t, overflowStatus.Reports, routingShadowHistoryCapacity)
	require.Equal(t, "model-224", overflowStatus.Reports[0].Model)
	require.Equal(t, "model-025", overflowStatus.Reports[routingShadowHistoryCapacity-1].Model)

	// Unknown version returns ErrRecordNotFound.
	_, missingErr := srv.ConfigureRoutingShadow(t.Context(), releases, controlplane.RoutingShadowConfig{
		VersionID:  uuid.NewString(),
		SampleRate: 1.0,
		QueueSize:  32,
	}, "shadow-admin")
	require.Error(t, missingErr)
}

func routingPluginReportFixture(index int) routing.ShadowReport {
	return routing.ShadowReport{
		Timestamp:   time.Unix(1_700_000_000+int64(index), 0).UTC(),
		RequestType: string(schemas.ChatCompletionRequest),
		Provider:    schemas.OpenAI,
		Model:       "model-" + string(rune('0'+index/100)) + string(rune('0'+(index/10)%10)) + string(rune('0'+index%10)),
		Match:       index%2 == 0,
	}
}
