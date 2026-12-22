package rules

import (
	"testing"

	configstoreTables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// weightedRouterTargets builds one conditional router target per provider with the given weights.
func weightedRouterTargets(providers []string, weights []float64) []configstoreTables.TableModelRouterTarget {
	targets := make([]configstoreTables.TableModelRouterTarget, len(providers))
	for i := range providers {
		provider := providers[i]
		targets[i] = configstoreTables.TableModelRouterTarget{Provider: &provider, Weight: weights[i]}
	}
	return targets
}

// countRouterTargetPicks draws SelectModelRouterTarget n times and counts the picks by provider.
func countRouterTargetPicks(t *testing.T, targets []configstoreTables.TableModelRouterTarget, n int) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for range n {
		target, ok := SelectModelRouterTarget(targets, "")
		if !ok {
			t.Fatalf("no target selected from %d targets", len(targets))
		}
		counts[*target.Provider]++
	}
	return counts
}

// TestSelectModelRouterTargetSplitFollowsTheWeights checks the share each target gets against its
// weight.
func TestSelectModelRouterTargetSplitFollowsTheWeights(t *testing.T) {
	for _, tc := range []struct {
		name      string
		providers []string
		weights   []float64
	}{
		{name: "70/30", providers: []string{"openai", "anthropic"}, weights: []float64{0.7, 0.3}},
		{name: "50/30/20", providers: []string{"openai", "anthropic", "groq"}, weights: []float64{0.5, 0.3, 0.2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counts := countRouterTargetPicks(t, weightedRouterTargets(tc.providers, tc.weights), targetDraws)
			requireTargetSplit(t, tc.providers, counts, tc.weights)
		})
	}
}

// TestModelRouterConditionsCompile pins the condition language a router's routing is written in:
// comparisons, lists, regular expressions, headers, rate limit and budget usage, and their
// combinations compile; an empty condition takes every request (no program); a malformed one is
// refused.
func TestModelRouterConditionsCompile(t *testing.T) {
	matcher := newTestModelRouterMatcher(t)
	for _, tc := range []struct {
		expr    string
		program bool
		err     bool
	}{
		{expr: "model == 'gpt-4o'", program: true},
		{expr: "model in ['gpt-4o', 'gpt-4-turbo']", program: true},
		{expr: "model.matches('^gpt-4.*')", program: true},
		{expr: "headers['x-tier'] == 'premium'", program: true},
		{expr: "tokens_used >= 80.0", program: true},
		{expr: "budget_used < 100.0", program: true},
		{expr: "model == 'gpt-4o' && team_name == 'premium' && tokens_used >= 80.0", program: true},
		{expr: "", program: false},
		{expr: "model == gpt-4o'", err: true},
	} {
		program, err := matcher.compile(tc.expr)
		if tc.err {
			assert.Error(t, err, tc.expr)
			continue
		}
		require.NoError(t, err, tc.expr)
		assert.Equal(t, tc.program, program != nil, tc.expr)
	}
}

// TestBuildScopeChain_MultiTeamAndCustomer pins how a request attributed to several teams or customers matches
// at each of them: the primary one (TeamID, CustomerID) first, then the rest of the set in order, with
// empty ids dropped, so a rule for any of them is eligible and the winner is deterministic.
func TestBuildScopeChain_MultiTeamAndCustomer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		level string
		scope GovernanceScope
		want  []string
	}{
		{"primary team first, then the others in order", "team", GovernanceScope{TeamID: "team-b", TeamIDs: []string{"team-a", "team-b", "team-c"}}, []string{"team-b", "team-a", "team-c"}},
		{"no primary team: the set alone", "team", GovernanceScope{TeamIDs: []string{"team-a", "team-b"}}, []string{"team-a", "team-b"}},
		{"empty ids are dropped", "team", GovernanceScope{TeamID: "team-a", TeamIDs: []string{"", "team-a", "team-b"}}, []string{"team-a", "team-b"}},
		{"set naming only the primary team is unchanged", "team", GovernanceScope{TeamID: "team-a", TeamIDs: []string{"team-a"}}, []string{"team-a"}},
		{"no set is unchanged", "team", GovernanceScope{TeamID: "team-a"}, []string{"team-a"}},
		{"no teams", "team", GovernanceScope{}, nil},
		{"primary customer first, then the others in order", "customer", GovernanceScope{CustomerID: "cust-b", CustomerIDs: []string{"cust-a", "cust-b", "cust-c"}}, []string{"cust-b", "cust-a", "cust-c"}},
		{"a primary customer outside the set is kept", "customer", GovernanceScope{CustomerID: "cust-direct", CustomerIDs: []string{"cust-a"}}, []string{"cust-direct", "cust-a"}},
		{"no primary customer: the set alone", "customer", GovernanceScope{CustomerIDs: []string{"cust-a", "cust-b"}}, []string{"cust-a", "cust-b"}},
		{"empty customer ids are dropped", "customer", GovernanceScope{CustomerID: "cust-a", CustomerIDs: []string{"", "cust-a", "cust-b"}}, []string{"cust-a", "cust-b"}},
		{"no customer set is unchanged", "customer", GovernanceScope{CustomerID: "cust-a"}, []string{"cust-a"}},
		{"no customers", "customer", GovernanceScope{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, level := range buildScopeChain(tc.scope) {
				if level.ScopeName == tc.level {
					got = append(got, level.ScopeID)
				}
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestBuildScopeChain_MultiTeamAndCustomerKeepsScopeOrder pins that the extra teams and customers sit at their
// own levels: teams below the user, customers below the teams and above global.
func TestBuildScopeChain_MultiTeamAndCustomerKeepsScopeOrder(t *testing.T) {
	chain := buildScopeChain(GovernanceScope{
		UserID: "user-1", TeamID: "team-a", TeamIDs: []string{"team-a", "team-b"},
		CustomerID: "cust-1", CustomerIDs: []string{"cust-1", "cust-2"},
	})

	var got []string
	for _, level := range chain {
		got = append(got, level.ScopeName+":"+level.ScopeID)
	}
	assert.Equal(t, []string{"user:user-1", "team:team-a", "team:team-b", "customer:cust-1", "customer:cust-2", "global:"}, got)
}

// BenchmarkBuildScopeChain records what the team and customer scopes cost on the request path: a
// request with one of each (the common case, which must not allocate more than the chain itself)
// beside one attributed to several.
func BenchmarkBuildScopeChain(b *testing.B) {
	for _, bc := range []struct {
		name  string
		scope GovernanceScope
	}{
		{"single team", GovernanceScope{VirtualKeyID: "vk-1", TeamID: "team-a", TeamIDs: []string{"team-a"}, CustomerID: "cust-1"}},
		{"three teams", GovernanceScope{UserID: "user-1", TeamID: "team-a", TeamIDs: []string{"team-a", "team-b", "team-c"}, CustomerID: "cust-1"}},
		{"single customer", GovernanceScope{VirtualKeyID: "vk-1", TeamID: "team-a", CustomerID: "cust-1", CustomerIDs: []string{"cust-1"}}},
		{"three customers", GovernanceScope{VirtualKeyID: "vk-1", TeamID: "team-a", CustomerID: "cust-1", CustomerIDs: []string{"cust-1", "cust-2", "cust-3"}}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = buildScopeChain(bc.scope)
			}
		})
	}
}
