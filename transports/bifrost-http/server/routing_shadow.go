package server

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/maximhq/bifrost/framework/configstore"
	configtables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/plugins/governance"
	"github.com/maximhq/bifrost/plugins/routing"
	"github.com/maximhq/bifrost/plugins/routing/rules"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/controlplane"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
)

const routingShadowHistoryCapacity = 200

// routingShadowState stores the active process-local shadow evaluator configuration
// and a bounded ring buffer of recent reports using slices/scalars only (no raw maps).
type routingShadowState struct {
	mu            sync.Mutex
	active        bool
	versionID     string
	versionName   string
	sampleRate    float64
	queueSize     int
	totalReports  int64
	matchCount    int64
	mismatchCount int64
	errorCount    int64
	reports       []controlplane.RoutingShadowReportItem
	head          int
	count         int
}

// GetRoutingShadowStatus returns the active shadow configuration and most recent comparison reports.
func (s *BifrostHTTPServer) GetRoutingShadowStatus(_ context.Context) (controlplane.RoutingShadowStatus, error) {
	s.routingShadow.mu.Lock()
	defer s.routingShadow.mu.Unlock()
	return s.routingShadow.snapshotLocked(), nil
}

// ConfigureRoutingShadow compiles a sealed routing policy version and attaches it asynchronously
// as the routing plugin's shadow evaluator without altering live request routing.
func (s *BifrostHTTPServer) ConfigureRoutingShadow(
	ctx context.Context,
	store *controlplane.Store,
	req controlplane.RoutingShadowConfig,
	actor string,
) (controlplane.RoutingShadowStatus, error) {
	if s.Config == nil || !s.Config.IsPluginLoaded(routing.PluginName) {
		return controlplane.RoutingShadowStatus{}, fmt.Errorf("%w: routing plugin is not loaded", controlplane.ErrRoutingShadowUnavailable)
	}
	plugin, err := s.getRoutingPlugin()
	if err != nil {
		return controlplane.RoutingShadowStatus{}, fmt.Errorf("%w: %v", controlplane.ErrRoutingShadowUnavailable, err)
	}
	var govPlugin governance.BaseGovernancePlugin
	if s.Ctx != nil {
		govPlugin, err = s.getGovernancePlugin()
	} else {
		govPlugin, err = lib.FindPluginAs[governance.BaseGovernancePlugin](s.Config, governance.PluginName)
	}
	if err != nil {
		return controlplane.RoutingShadowStatus{}, fmt.Errorf("%w: governance plugin unavailable", controlplane.ErrRoutingShadowUnavailable)
	}
	if store == nil {
		return controlplane.RoutingShadowStatus{}, fmt.Errorf("%w: control-plane store unavailable", controlplane.ErrRoutingShadowUnavailable)
	}

	version, err := store.GetRoutingPolicyVersion(ctx, req.VersionID)
	if err != nil {
		return controlplane.RoutingShadowStatus{}, err
	}
	compiledRules, err := compileRoutingRelease(ctx, *version)
	if err != nil {
		return controlplane.RoutingShadowStatus{}, fmt.Errorf("%w: %v", controlplane.ErrRoutingShadowRequest, err)
	}
	snapshotRules := make([]configtables.TableRoutingRule, len(compiledRules))
	for i, rule := range compiledRules {
		if rule != nil {
			snapshotRules[i] = *rule
		}
	}
	candidateStore, err := preparedRoutingStore(ctx, &configstore.RoutingPolicySnapshot{
		Rules:         snapshotRules,
		ChainMaxDepth: version.ChainMaxDepth,
	})
	if err != nil {
		return controlplane.RoutingShadowStatus{}, fmt.Errorf("%w: %v", controlplane.ErrRoutingShadowRequest, err)
	}

	evaluator, err := routing.NewShadowEvaluator(
		candidateStore,
		govPlugin,
		logger,
		version.ChainMaxDepth,
		req.SampleRate,
		req.QueueSize,
		s.recordRoutingShadowReport,
	)
	if err != nil {
		return controlplane.RoutingShadowStatus{}, fmt.Errorf("%w: %v", controlplane.ErrRoutingShadowRequest, err)
	}

	plugin.SetShadowEvaluator(evaluator)

	s.routingShadow.mu.Lock()
	s.routingShadow.active = true
	s.routingShadow.versionID = version.ID
	s.routingShadow.versionName = version.Name
	s.routingShadow.sampleRate = req.SampleRate
	s.routingShadow.queueSize = req.QueueSize
	s.routingShadow.totalReports = 0
	s.routingShadow.matchCount = 0
	s.routingShadow.mismatchCount = 0
	s.routingShadow.errorCount = 0
	s.routingShadow.reports = nil
	s.routingShadow.head = 0
	s.routingShadow.count = 0
	status := s.routingShadow.snapshotLocked()
	s.routingShadow.mu.Unlock()

	if err := store.AppendAudit(ctx, actor, "routing-shadow.configure", "routing-shadow", version.ID); err != nil {
		logger.Warn("failed to record routing shadow configure audit event: %v", err)
	}
	return status, nil
}

// ClearRoutingShadow detaches any running shadow evaluator and resets active shadow state.
func (s *BifrostHTTPServer) ClearRoutingShadow(
	ctx context.Context,
	store *controlplane.Store,
	actor string,
) (controlplane.RoutingShadowStatus, error) {
	var clearedVersionID string
	s.routingShadow.mu.Lock()
	clearedVersionID = s.routingShadow.versionID
	s.routingShadow.mu.Unlock()

	if s.Config != nil && s.Config.IsPluginLoaded(routing.PluginName) {
		if plugin, err := s.getRoutingPlugin(); err == nil {
			plugin.SetShadowEvaluator(nil)
		}
	}
	status := s.clearRoutingShadowState()
	if store != nil {
		resourceID := clearedVersionID
		if resourceID == "" {
			resourceID = "none"
		}
		if err := store.AppendAudit(ctx, actor, "routing-shadow.clear", "routing-shadow", resourceID); err != nil && !errors.Is(err, context.Canceled) {
			logger.Warn("failed to record routing shadow clear audit event: %v", err)
		}
	}
	return status, nil
}

func (s *BifrostHTTPServer) clearRoutingShadowState() controlplane.RoutingShadowStatus {
	s.routingShadow.mu.Lock()
	defer s.routingShadow.mu.Unlock()
	s.routingShadow.active = false
	s.routingShadow.versionID = ""
	s.routingShadow.versionName = ""
	s.routingShadow.sampleRate = 0
	s.routingShadow.queueSize = 0
	return s.routingShadow.snapshotLocked()
}

func (s *BifrostHTTPServer) recordRoutingShadowReport(report routing.ShadowReport) {
	item := controlplane.RoutingShadowReportItem{
		Timestamp:    report.Timestamp.UTC(),
		RequestType:  report.RequestType,
		Provider:     string(report.Provider),
		Model:        report.Model,
		VirtualKeyID: report.VirtualKeyID,
		Match:        report.Match,
		CandidateErr: report.CandidateErr,
		Live:         snapshotShadowDecision(report.Live),
		Candidate:    snapshotShadowDecision(report.Candidate),
	}

	s.routingShadow.mu.Lock()
	defer s.routingShadow.mu.Unlock()
	if !s.routingShadow.active {
		return
	}
	s.routingShadow.totalReports++
	if item.CandidateErr != "" {
		s.routingShadow.errorCount++
	} else if item.Match {
		s.routingShadow.matchCount++
	} else {
		s.routingShadow.mismatchCount++
	}
	if len(s.routingShadow.reports) < routingShadowHistoryCapacity {
		s.routingShadow.reports = append(s.routingShadow.reports, item)
		s.routingShadow.count = len(s.routingShadow.reports)
		return
	}
	s.routingShadow.reports[s.routingShadow.head] = item
	s.routingShadow.head = (s.routingShadow.head + 1) % routingShadowHistoryCapacity
	s.routingShadow.count = routingShadowHistoryCapacity
}

func (st *routingShadowState) snapshotLocked() controlplane.RoutingShadowStatus {
	reports := make([]controlplane.RoutingShadowReportItem, 0, st.count)
	n := st.count
	capLen := len(st.reports)
	// Return newest-first so operators see latest sampled traffic immediately.
	for i := 0; i < n; i++ {
		var idx int
		if capLen < routingShadowHistoryCapacity {
			idx = n - 1 - i
		} else {
			idx = (st.head - 1 - i + capLen) % capLen
		}
		reports = append(reports, st.reports[idx])
	}
	return controlplane.RoutingShadowStatus{
		Active:        st.active,
		VersionID:     st.versionID,
		VersionName:   st.versionName,
		SampleRate:    st.sampleRate,
		QueueSize:     st.queueSize,
		TotalReports:  st.totalReports,
		MatchCount:    st.matchCount,
		MismatchCount: st.mismatchCount,
		ErrorCount:    st.errorCount,
		Reports:       reports,
	}
}

func snapshotShadowDecision(decision *rules.Decision) *controlplane.RoutingShadowDecisionSnapshot {
	if decision == nil {
		return nil
	}
	return &controlplane.RoutingShadowDecisionSnapshot{
		MatchedRuleID:   decision.MatchedRuleID,
		MatchedRuleName: decision.MatchedRuleName,
		Provider:        decision.Provider,
		Model:           decision.Model,
		KeyID:           decision.KeyID,
		Fallbacks:       configtables.RoutingFallbackStrings(decision.Fallbacks),
		TTFTTimeoutMs:   decision.TTFTTimeout.Milliseconds(),
	}
}
