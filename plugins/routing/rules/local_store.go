package rules

import (
	"context"
	"fmt"

	"github.com/google/cel-go/cel"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	configstoreTables "github.com/maximhq/bifrost/framework/configstore/tables"
)

// LocalStore is the in-memory RuleStore used for offline simulation, shadow candidate
// policies, and unit tests. Writers build a complete copy-on-write generation and
// publish it once; readers only load the atomic pointer.
type LocalStore struct {
	gen *generationCore
}

// NewSimulationStore creates an empty, isolated cache with bounded CEL evaluation.
// It is never installed in the live routing plugin.
func NewSimulationStore(ctx context.Context, logger schemas.Logger) (*LocalStore, error) {
	return newLocalStore(ctx, logger, nil, cel.CostLimit(10000))
}

// NewLocalStore builds the rule cache and warms it from configStore.
func NewLocalStore(ctx context.Context, logger schemas.Logger, configStore configstore.ConfigStore) (*LocalStore, error) {
	return newLocalStore(ctx, logger, configStore)
}

func newLocalStore(ctx context.Context, logger schemas.Logger, configStore configstore.ConfigStore, opts ...cel.ProgramOption) (*LocalStore, error) {
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	env, err := createCELEnvironment()
	if err != nil {
		return nil, fmt.Errorf("failed to create CEL environment: %w", err)
	}
	rs := &LocalStore{gen: newGenerationCore(env, logger, opts...)}
	if configStore != nil {
		dbRules, err := configStore.GetRoutingRules(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to load routing rules from config store: %w", err)
		}
		initial := make([]*configstoreTables.TableRoutingRule, 0, len(dbRules))
		for i := range dbRules {
			owned, err := cloneRoutingRule(&dbRules[i])
			if err != nil {
				return nil, err
			}
			initial = append(initial, owned)
		}
		rs.gen.current.Store(rs.gen.buildGeneration(initial, nil))
	}
	return rs, nil
}

func (rs *LocalStore) Close() {}

func (rs *LocalStore) HasRules(ctx context.Context) bool {
	return rs.gen.HasRules(ctx)
}

func (rs *LocalStore) GetAllRules(_ context.Context) []*configstoreTables.TableRoutingRule {
	return rs.gen.GetAllRules()
}

func (rs *LocalStore) GetScopedRules(ctx context.Context, scope, scopeID string) []*configstoreTables.TableRoutingRule {
	return rs.gen.GetScopedRules(ctx, scope, scopeID)
}

func (rs *LocalStore) GetProgram(ctx context.Context, rule *configstoreTables.TableRoutingRule) (cel.Program, error) {
	return rs.gen.GetProgram(ctx, rule)
}

func (rs *LocalStore) getCompiledProgram(ctx context.Context, rule *configstoreTables.TableRoutingRule) (cel.Program, bool, error) {
	return rs.gen.getCompiledProgram(ctx, rule)
}

func (rs *LocalStore) Snapshot() ReadStore {
	return rs.gen.Snapshot()
}

func (rs *LocalStore) SnapshotForRequest(ctx *schemas.BifrostContext) ReadStore {
	return rs.gen.SnapshotForRequest(ctx)
}

func (rs *LocalStore) Admit(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) bool {
	return rs.gen.Admit(ctx, req)
}

func (rs *LocalStore) CloseAdmission() bool {
	return rs.gen.CloseAdmission()
}

func (rs *LocalStore) OpenAdmission() {
	rs.gen.OpenAdmission()
}

func (rs *LocalStore) ManagePolicy() {
	rs.gen.ManagePolicy()
}

func (rs *LocalStore) CheckPolicyWritable() error {
	return rs.gen.CheckPolicyWritable()
}

func (rs *LocalStore) UpdateChainMaxDepth(depth int) error {
	return rs.gen.UpdateChainMaxDepth(depth)
}

func (rs *LocalStore) PreparePolicy(ctx context.Context, rules []*configstoreTables.TableRoutingRule, depth int) (*PreparedPolicy, error) {
	return rs.gen.PreparePolicy(ctx, rules, depth)
}

func (rs *LocalStore) InstallPreparedPolicy(ctx context.Context, prepared *PreparedPolicy) error {
	return rs.gen.InstallPreparedPolicy(ctx, prepared)
}

// UpsertRule updates a routing rule in the in-memory cache.
func (rs *LocalStore) UpsertRule(_ context.Context, rule *configstoreTables.TableRoutingRule) error {
	if rule == nil {
		return fmt.Errorf("routing rule cannot be nil")
	}
	rs.gen.writer.Lock()
	defer rs.gen.writer.Unlock()
	if err := rs.gen.policyWriteError(); err != nil {
		return err
	}
	owned, err := cloneRoutingRule(rule)
	if err != nil {
		return err
	}
	current := rs.gen.current.Load()
	nextRules := make([]*configstoreTables.TableRoutingRule, 0, len(current.allRules)+1)
	for _, existing := range current.allRules {
		if existing.ID != rule.ID {
			nextRules = append(nextRules, existing)
		}
	}
	nextRules = append(nextRules, owned)
	rs.gen.current.Store(rs.gen.buildGeneration(nextRules, current))
	return nil
}

// DeleteRule removes a routing rule from the in-memory cache.
func (rs *LocalStore) DeleteRule(_ context.Context, id string) error {
	rs.gen.writer.Lock()
	defer rs.gen.writer.Unlock()
	if err := rs.gen.policyWriteError(); err != nil {
		return err
	}
	current := rs.gen.current.Load()
	nextRules := make([]*configstoreTables.TableRoutingRule, 0, len(current.allRules))
	for _, existing := range current.allRules {
		if existing.ID != id {
			nextRules = append(nextRules, existing)
		}
	}
	rs.gen.current.Store(rs.gen.buildGeneration(nextRules, current))
	return nil
}
