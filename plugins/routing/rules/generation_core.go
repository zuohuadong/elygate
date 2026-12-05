package rules

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/google/cel-go/cel"
	"github.com/maximhq/bifrost/core/schemas"
	configstoreTables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/routing"
)

// globalScope is the scope name for rules that apply to every request.
const globalScope = "global"

// ErrPolicyConflict means a prepared policy no longer has the current generation
// as its base. Callers must revalidate their publication preconditions before
// re-preparing; a conflict is not authorization to overwrite concurrent edits.
var ErrPolicyConflict = errors.New("routing policy generation changed")

var ErrPolicyAdmissionClosed = errors.New("routing policy admission is closed")
var ErrPolicyManaged = errors.New("routing policy is managed by complete releases")

// ReadStore is the read-only part of RuleStore used by one routing evaluation.
// Returned slices and rule objects are borrowed and must not be modified.
type ReadStore interface {
	GetScopedRules(ctx context.Context, scope string, scopeID string) []*configstoreTables.TableRoutingRule
	GetProgram(ctx context.Context, rule *configstoreTables.TableRoutingRule) (cel.Program, error)
}

// RuleStore serves routing rules and compiled CEL programs for the engine and shadow evaluator.
type RuleStore interface {
	ReadStore
	HasRules(ctx context.Context) bool
	GetAllRules(ctx context.Context) []*configstoreTables.TableRoutingRule
	Close()
}

// Snapshotter lets an evaluator pin one immutable rule/program generation.
// Stores that do not implement it retain the historical per-read behavior.
type Snapshotter interface {
	Snapshot() ReadStore
}

// ChainMaxDepthUpdater opts a RuleStore into generation-managed depth updates.
// Stores that do not implement it retain the Engine pointer contract.
type ChainMaxDepthUpdater interface {
	UpdateChainMaxDepth(depth int) error
}

type routingGenerationContextKey struct{}

type compiledProgram struct {
	id                   string
	expression           string
	program              cel.Program
	referencesComplexity bool
	err                  error
}

type scopeBucket struct {
	key   string
	rules []*configstoreTables.TableRoutingRule
}

// ruleGeneration is an immutable point-in-time snapshot of routing rules and their
// compiled CEL programs. Lookups use sorted slices instead of raw maps so
// atomic.Pointer publication adds zero raw-map footprint.
type ruleGeneration struct {
	owner         *generationCore
	enabledScopes []scopeBucket
	allRules      []*configstoreTables.TableRoutingRule
	programs      []compiledProgram
	chainMaxDepth int // zero leaves depth management to the Engine caller
}

// PreparedPolicy owns an unpublished complete policy. It is bound to one store
// and base generation; retaining it also retains that base until it is released.
type PreparedPolicy struct {
	owner *generationCore
	base  *ruleGeneration
	next  *ruleGeneration
}

func (generation *ruleGeneration) ChainMaxDepth() int {
	return generation.chainMaxDepth
}

func (generation *ruleGeneration) GetScopedRules(_ context.Context, scope string, scopeID string) []*configstoreTables.TableRoutingRule {
	key := scopeKey(scope, scopeID)
	idx, ok := slices.BinarySearchFunc(generation.enabledScopes, key, func(b scopeBucket, target string) int {
		return cmp.Compare(b.key, target)
	})
	if !ok {
		return nil
	}
	return generation.enabledScopes[idx].rules
}

func (generation *ruleGeneration) lookupProgram(id string) (compiledProgram, bool) {
	idx, ok := slices.BinarySearchFunc(generation.programs, id, func(p compiledProgram, target string) int {
		return cmp.Compare(p.id, target)
	})
	if !ok {
		return compiledProgram{}, false
	}
	return generation.programs[idx], true
}

func (generation *ruleGeneration) GetProgram(_ context.Context, rule *configstoreTables.TableRoutingRule) (cel.Program, error) {
	if rule == nil {
		return nil, fmt.Errorf("routing rule cannot be nil")
	}
	cached, ok := generation.lookupProgram(rule.ID)
	if !ok {
		return nil, fmt.Errorf("routing rule %q is not part of this generation", rule.ID)
	}
	return cached.program, cached.err
}

func (generation *ruleGeneration) getCompiledProgram(_ context.Context, rule *configstoreTables.TableRoutingRule) (cel.Program, bool, error) {
	if rule == nil {
		return nil, false, fmt.Errorf("routing rule cannot be nil")
	}
	cached, ok := generation.lookupProgram(rule.ID)
	if !ok {
		return nil, false, fmt.Errorf("routing rule %q is not part of this generation", rule.ID)
	}
	return cached.program, cached.referencesComplexity, cached.err
}

// generationCore implements copy-on-write immutable rule generations, admission control,
// and atomic policy swaps shared by Store (livestore-backed) and LocalStore (in-memory).
type generationCore struct {
	current        atomic.Pointer[ruleGeneration]
	writer         sync.Mutex
	admissionOpen  bool
	policyManaged  bool
	celEnv         *cel.Env
	logger         schemas.Logger
	programOptions []cel.ProgramOption
}

func newGenerationCore(celEnv *cel.Env, logger schemas.Logger, options ...cel.ProgramOption) *generationCore {
	gc := &generationCore{
		admissionOpen:  true,
		celEnv:         celEnv,
		logger:         logger,
		programOptions: append([]cel.ProgramOption(nil), options...),
	}
	gc.current.Store(&ruleGeneration{owner: gc})
	return gc
}

func (gc *generationCore) compileRule(rule *configstoreTables.TableRoutingRule) compiledProgram {
	program, refsComplexity, err := gc.compileProgram(rule.CelExpression)
	return compiledProgram{
		id:                   rule.ID,
		expression:           rule.CelExpression,
		program:              program,
		referencesComplexity: refsComplexity,
		err:                  err,
	}
}

func (gc *generationCore) compileProgram(expr string) (cel.Program, bool, error) {
	if expr == "" {
		expr = "true"
	}
	expr = routing.NormalizeMapKeysInCEL(expr)
	if err := routing.ValidateCELExpression(expr); err != nil {
		return nil, false, fmt.Errorf("invalid CEL expression: %w", err)
	}
	ast, issues := gc.celEnv.Compile(expr)
	if issues != nil && issues.Err() != nil {
		return nil, false, fmt.Errorf("CEL compile error: %s", issues.Err().Error())
	}
	refsComplexity := celASTReferencesIdentifier(ast, "complexity_tier")
	options := append([]cel.ProgramOption(nil), gc.programOptions...)
	if refsComplexity {
		options = append(options, cel.EvalOptions(cel.OptPartialEval))
	}
	program, err := gc.celEnv.Program(ast, options...)
	if err != nil {
		return nil, false, fmt.Errorf("CEL program creation error: %w", err)
	}
	return program, refsComplexity, nil
}

func (gc *generationCore) buildGeneration(rules []*configstoreTables.TableRoutingRule, previous *ruleGeneration) *ruleGeneration {
	generation := &ruleGeneration{
		owner:    gc,
		allRules: rules,
	}
	if previous != nil {
		generation.chainMaxDepth = previous.chainMaxDepth
	}
	sort.SliceStable(generation.allRules, func(i, j int) bool {
		if generation.allRules[i].Priority != generation.allRules[j].Priority {
			return generation.allRules[i].Priority < generation.allRules[j].Priority
		}
		if !generation.allRules[i].CreatedAt.Equal(generation.allRules[j].CreatedAt) {
			return generation.allRules[i].CreatedAt.After(generation.allRules[j].CreatedAt)
		}
		return generation.allRules[i].ID < generation.allRules[j].ID
	})

	scopeMap := make(map[string][]*configstoreTables.TableRoutingRule)
	programs := make([]compiledProgram, 0, len(generation.allRules))
	for _, rule := range generation.allRules {
		key := scopeKeyFromRule(rule)
		if rule.EnabledValue() {
			scopeMap[key] = append(scopeMap[key], rule)
		}
		if previous != nil {
			if cached, ok := previous.lookupProgram(rule.ID); ok && cached.expression == rule.CelExpression {
				programs = append(programs, cached)
				continue
			}
		}
		compiled := gc.compileRule(rule)
		if compiled.err != nil {
			gc.logger.Warn("Failed to pre-compile routing program for rule %s: %v", rule.Name, compiled.err)
		}
		programs = append(programs, compiled)
	}

	if len(scopeMap) > 0 {
		generation.enabledScopes = make([]scopeBucket, 0, len(scopeMap))
		for k, v := range scopeMap {
			generation.enabledScopes = append(generation.enabledScopes, scopeBucket{key: k, rules: v})
		}
		slices.SortFunc(generation.enabledScopes, func(a, b scopeBucket) int {
			return cmp.Compare(a.key, b.key)
		})
	}
	slices.SortFunc(programs, func(a, b compiledProgram) int {
		return cmp.Compare(a.id, b.id)
	})
	generation.programs = programs
	return generation
}

func (gc *generationCore) HasRules(ctx context.Context) bool {
	if ctx != nil {
		if generation, _ := ctx.Value(routingGenerationContextKey{}).(*ruleGeneration); generation != nil && generation.owner == gc {
			return len(generation.allRules) > 0
		}
	}
	return len(gc.current.Load().allRules) > 0
}

func (gc *generationCore) GetAllRules() []*configstoreTables.TableRoutingRule {
	all := gc.current.Load().allRules
	if len(all) == 0 {
		return nil
	}
	out := make([]*configstoreTables.TableRoutingRule, len(all))
	copy(out, all)
	return out
}

func (gc *generationCore) GetScopedRules(ctx context.Context, scope, scopeID string) []*configstoreTables.TableRoutingRule {
	return gc.current.Load().GetScopedRules(ctx, scope, scopeID)
}

func (gc *generationCore) GetProgram(ctx context.Context, rule *configstoreTables.TableRoutingRule) (cel.Program, error) {
	if rule == nil {
		return nil, fmt.Errorf("routing rule cannot be nil")
	}
	if cached, ok := gc.current.Load().lookupProgram(rule.ID); ok && cached.expression == rule.CelExpression {
		return cached.program, cached.err
	}
	program, _, err := gc.compileProgram(rule.CelExpression)
	return program, err
}

func (gc *generationCore) getCompiledProgram(ctx context.Context, rule *configstoreTables.TableRoutingRule) (cel.Program, bool, error) {
	if rule == nil {
		return nil, false, fmt.Errorf("routing rule cannot be nil")
	}
	if cached, ok := gc.current.Load().lookupProgram(rule.ID); ok && cached.expression == rule.CelExpression {
		return cached.program, cached.referencesComplexity, cached.err
	}
	return gc.compileProgram(rule.CelExpression)
}

func (gc *generationCore) Snapshot() ReadStore {
	return gc.current.Load()
}

func (gc *generationCore) SnapshotForRequest(ctx *schemas.BifrostContext) ReadStore {
	if ctx != nil {
		if generation := gc.pinnedGeneration(ctx); generation != nil {
			return generation
		}
	}
	return gc.current.Load()
}

func (gc *generationCore) pinnedGeneration(ctx *schemas.BifrostContext) *ruleGeneration {
	generation, _ := ctx.Value(routingGenerationContextKey{}).(*ruleGeneration)
	if generation != nil && generation.owner == gc {
		return generation
	}
	return nil
}

func (gc *generationCore) Admit(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) bool {
	if ctx == nil {
		return false
	}
	if gc.pinnedGeneration(ctx) != nil {
		return true
	}
	gc.writer.Lock()
	defer gc.writer.Unlock()
	if !gc.admissionOpen {
		return false
	}
	if req != nil && (req.RequestType == schemas.RealtimeRequest || req.RequestType == schemas.LiveRequest) {
		ctx.SetValueForRealtimeTurns(routingGenerationContextKey{}, gc.current.Load())
	} else {
		ctx.SetValue(routingGenerationContextKey{}, gc.current.Load())
	}
	return true
}

func (gc *generationCore) CloseAdmission() bool {
	gc.writer.Lock()
	wasOpen := gc.admissionOpen
	gc.admissionOpen = false
	gc.writer.Unlock()
	return wasOpen
}

func (gc *generationCore) OpenAdmission() {
	gc.writer.Lock()
	gc.admissionOpen = true
	gc.writer.Unlock()
}

func (gc *generationCore) ManagePolicy() {
	gc.writer.Lock()
	gc.policyManaged = true
	gc.writer.Unlock()
}

func (gc *generationCore) CheckPolicyWritable() error {
	gc.writer.Lock()
	defer gc.writer.Unlock()
	return gc.policyWriteError()
}

func (gc *generationCore) policyWriteError() error {
	if !gc.admissionOpen {
		return ErrPolicyAdmissionClosed
	}
	if gc.policyManaged {
		return ErrPolicyManaged
	}
	return nil
}

func (gc *generationCore) UpdateChainMaxDepth(depth int) error {
	if depth <= 0 {
		return fmt.Errorf("chainMaxDepth must be greater than 0")
	}
	gc.writer.Lock()
	defer gc.writer.Unlock()
	if !gc.admissionOpen {
		return ErrPolicyAdmissionClosed
	}
	current := gc.current.Load()
	if current.chainMaxDepth == depth {
		return nil
	}
	if gc.policyManaged {
		return ErrPolicyManaged
	}
	next := *current
	next.chainMaxDepth = depth
	gc.current.Store(&next)
	return nil
}

func (gc *generationCore) PreparePolicy(ctx context.Context, rules []*configstoreTables.TableRoutingRule, depth int) (*PreparedPolicy, error) {
	if depth <= 0 {
		return nil, fmt.Errorf("chainMaxDepth must be greater than 0")
	}
	base := gc.current.Load()
	owned, err := cloneRoutingPolicy(ctx, rules)
	if err != nil {
		return nil, err
	}
	next := gc.buildGeneration(owned, base)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	next.chainMaxDepth = depth
	return &PreparedPolicy{owner: gc, base: base, next: next}, nil
}

func (gc *generationCore) InstallPreparedPolicy(ctx context.Context, prepared *PreparedPolicy) error {
	if prepared == nil || prepared.owner != gc || prepared.next == nil {
		return fmt.Errorf("prepared routing policy does not belong to this store")
	}
	gc.writer.Lock()
	defer gc.writer.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if gc.current.Load() != prepared.base {
		return ErrPolicyConflict
	}
	gc.current.Store(prepared.next)
	return nil
}

func (gc *generationCore) replaceUnmanagedFromLive(rules []*configstoreTables.TableRoutingRule) {
	gc.writer.Lock()
	defer gc.writer.Unlock()
	if gc.policyManaged {
		return
	}
	gc.current.Store(gc.buildGeneration(rules, gc.current.Load()))
}

func cloneRoutingPolicy(ctx context.Context, rules []*configstoreTables.TableRoutingRule) ([]*configstoreTables.TableRoutingRule, error) {
	owned := make([]*configstoreTables.TableRoutingRule, 0, len(rules))
	ids := make(map[string]struct{}, len(rules))
	for _, rule := range rules {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if rule == nil {
			return nil, fmt.Errorf("routing rule cannot be nil")
		}
		if _, duplicate := ids[rule.ID]; duplicate {
			return nil, fmt.Errorf("duplicate routing rule ID %q", rule.ID)
		}
		ids[rule.ID] = struct{}{}
		ownedRule, err := cloneRoutingRule(rule)
		if err != nil {
			return nil, err
		}
		owned = append(owned, ownedRule)
	}
	return owned, nil
}

func cloneRoutingRule(rule *configstoreTables.TableRoutingRule) (*configstoreTables.TableRoutingRule, error) {
	encoded, err := json.Marshal(rule)
	if err != nil {
		return nil, fmt.Errorf("failed to copy routing rule: %w", err)
	}
	var owned configstoreTables.TableRoutingRule
	if err := json.Unmarshal(encoded, &owned); err != nil {
		return nil, fmt.Errorf("failed to decode routing rule copy: %w", err)
	}
	owned.Fallbacks = copyRoutingPointer(rule.Fallbacks)
	owned.Query = copyRoutingPointer(rule.Query)
	for index := range owned.Targets {
		owned.Targets[index].RuleID = rule.Targets[index].RuleID
		owned.Targets[index].Position = copyRoutingPointer(rule.Targets[index].Position)
	}
	return &owned, nil
}

func copyRoutingPointer[T any](source *T) *T {
	if source == nil {
		return nil
	}
	owned := *source
	return &owned
}

func scopeKeyFromRule(rule *configstoreTables.TableRoutingRule) string {
	scopeID := ""
	if rule.ScopeID != nil {
		scopeID = *rule.ScopeID
	}
	return scopeKey(rule.Scope, scopeID)
}
