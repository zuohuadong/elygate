package lib

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	configstoreTables "github.com/maximhq/bifrost/framework/configstore/tables"
)

// Routing rules are the only governance collection with a cross-row invariant: one rule per
// (scope, scope_id, priority). Rule IDs usually encode the model, so swapping a model mints a
// new ID that reuses the priority the old row is vacating. Pruning them in
// pruneGovernanceConfigToFile would delete in a later transaction, after the inserts have
// already collided with the rows being removed - so these are deleted in the sync transaction
// instead. The prune condition is unchanged: split keeps DB-only rows, only ordering differs.
func routingRulePruneCandidates(existing []configstoreTables.TableRoutingRule, configData *ConfigData) []string {
	if !configData.isConfigJSONSourceOfTruth() || !configData.governanceSectionPresent("routing_rules") {
		return nil
	}
	keep := make(map[string]bool, len(configData.Governance.RoutingRules))
	for _, rule := range configData.Governance.RoutingRules {
		keep[rule.ID] = true
	}
	candidates := make([]string, 0, len(existing))
	for _, rule := range existing {
		if rule.ID != "" && !keep[rule.ID] {
			candidates = append(candidates, rule.ID)
		}
	}
	return candidates
}

// dropRoutingRulesByID returns rules minus the given IDs, keeping the in-memory governance
// snapshot consistent with the deletes applied to the store in the same sync. The governance
// store is seeded from this slice, so a rule left here after being deleted from the DB would
// keep routing traffic until the next restart.
func dropRoutingRulesByID(rules []configstoreTables.TableRoutingRule, ids []string) []configstoreTables.TableRoutingRule {
	if len(ids) == 0 {
		return rules
	}
	removed := make(map[string]bool, len(ids))
	for _, id := range ids {
		removed[id] = true
	}
	kept := make([]configstoreTables.TableRoutingRule, 0, len(rules))
	for _, rule := range rules {
		if removed[rule.ID] {
			continue
		}
		kept = append(kept, rule)
	}
	return kept
}

// routingRuleLabel names a routing rule in logs and errors. Rules declared in config.json
// without an id have none until resolveRoutingRuleIDs runs, so they are named by name and scope.
func routingRuleLabel(rule configstoreTables.TableRoutingRule) string {
	if rule.ID != "" {
		return strconv.Quote(rule.ID)
	}
	return fmt.Sprintf("%q (%s, no id)", rule.Name, routingRuleScopeLabel(rule))
}

// routingRuleScopeLabel renders a rule's scope for log messages, e.g. `scope global` or `scope team "t1"`.
func routingRuleScopeLabel(rule configstoreTables.TableRoutingRule) string {
	scope := rule.Scope
	if scope == "" {
		scope = "global"
	}
	if rule.ScopeID == nil || *rule.ScopeID == "" {
		return "scope " + scope
	}
	return fmt.Sprintf("scope %s %q", scope, *rule.ScopeID)
}

// routingRuleNameKey is the identity of a config.json routing rule declared without an id:
// (scope, scope_id, name), the columns of the idx_routing_rule_scope_name unique index.
func routingRuleNameKey(rule configstoreTables.TableRoutingRule) string {
	scopeID := ""
	if rule.ScopeID != nil {
		scopeID = *rule.ScopeID
	}
	return rule.Scope + "\x00" + scopeID + "\x00" + rule.Name
}

// resolveRoutingRuleIDs assigns IDs to config.json routing rules that omit one. A rule with an
// id keeps it and is matched by ID as before. A rule without one adopts the ID of the stored
// rule with the same (scope, scope_id, name), or gets a new UUID when none exists, so editing
// such a rule updates it in place instead of inserting a second row at the same priority.
//
// It returns the rules to merge and the set of IDs that were filled in here. The caller hashes
// those rules with an empty ID, which keeps their stored config hash stable across restarts
// and leaves the hash of every rule that declares an id unchanged.
//
// A rule without an id is skipped with a warning when its name is ambiguous: another rule in
// the file has the same (scope, scope_id, name), or more than one stored rule does (possible
// only for global rules, whose NULL scope_id the unique index does not compare).
func resolveRoutingRuleIDs(fileRules, existing []configstoreTables.TableRoutingRule) ([]configstoreTables.TableRoutingRule, map[string]bool) {
	hasIDLess := false
	for _, rule := range fileRules {
		if rule.ID == "" {
			hasIDLess = true
			break
		}
	}
	if !hasIDLess {
		return fileRules, nil
	}

	// Drop file rules that share a name key with an ID-less rule declared before them, and
	// ID-less rules that share one with any earlier rule. Keys held only by rules with ids
	// keep today's behavior.
	seen := make(map[string]configstoreTables.TableRoutingRule, len(fileRules))
	seenIDLess := make(map[string]bool)
	kept := make([]configstoreTables.TableRoutingRule, 0, len(fileRules))
	for _, rule := range fileRules {
		key := routingRuleNameKey(rule)
		if first, ok := seen[key]; ok && (rule.ID == "" || seenIDLess[key]) {
			logger.Warn("routing rule %s: rule %s in config.json already uses name %q in %s; a rule without an id is matched by its name, so names must be unique within a scope. Skipping this rule", routingRuleLabel(rule), routingRuleLabel(first), rule.Name, routingRuleScopeLabel(rule))
			continue
		}
		if _, ok := seen[key]; !ok {
			seen[key] = rule
		}
		if rule.ID == "" {
			seenIDLess[key] = true
		}
		kept = append(kept, rule)
	}

	// A stored rule claimed by an explicit id in the file is never a name match.
	claimed := make(map[string]bool, len(kept))
	for _, rule := range kept {
		if rule.ID != "" {
			claimed[rule.ID] = true
		}
	}
	candidates := make(map[string][]string)
	for _, rule := range existing {
		if claimed[rule.ID] {
			continue
		}
		key := routingRuleNameKey(rule)
		candidates[key] = append(candidates[key], rule.ID)
	}

	resolved := make([]configstoreTables.TableRoutingRule, 0, len(kept))
	idOmitted := make(map[string]bool)
	for _, rule := range kept {
		if rule.ID != "" {
			resolved = append(resolved, rule)
			continue
		}
		matches := candidates[routingRuleNameKey(rule)]
		switch len(matches) {
		case 0:
			rule.ID = uuid.NewString()
		case 1:
			rule.ID = matches[0]
		default:
			logger.Warn("routing rule %s: %d stored rules (%s) share this name in %s, so the rule cannot be matched without an id. Add the id of the rule to update to config.json, or delete the duplicates. Skipping this rule", routingRuleLabel(rule), len(matches), strings.Join(matches, ", "), routingRuleScopeLabel(rule))
			continue
		}
		idOmitted[rule.ID] = true
		resolved = append(resolved, rule)
	}
	return resolved, idOmitted
}

// dropRoutingRulePriorityConflicts removes config.json routing rule adds and updates that would
// leave two rules at the same (scope, scope_id, priority), which SyncRoutingRules rejects and
// which would otherwise fail the whole governance sync and stop startup. The usual cause is a
// rule whose id (or, without an id, whose name) changed: in split mode the old row is not
// pruned and still holds the priority.
//
// The check runs on the state after the sync: stored rules minus deletes, with updates applied,
// plus adds. Rules the sync leaves as they are win over rules it would write; among rules it
// would write, the one declared first in config.json wins. A skipped add is not written; a
// skipped update leaves the stored version in place, restored into stored from storedByID (the
// pre-merge snapshot). Restoring can move a rule back onto a priority another write now takes,
// so the check repeats until nothing more is skipped.
func dropRoutingRulePriorityConflicts(
	stored []configstoreTables.TableRoutingRule,
	storedByID map[string]configstoreTables.TableRoutingRule,
	fileRules []configstoreTables.TableRoutingRule,
	toAdd, toUpdate []configstoreTables.TableRoutingRule,
	toDelete []string,
) ([]configstoreTables.TableRoutingRule, []configstoreTables.TableRoutingRule) {
	if len(toAdd) == 0 && len(toUpdate) == 0 {
		return toAdd, toUpdate
	}
	fileOrder := make(map[string]int, len(fileRules))
	for i, rule := range fileRules {
		fileOrder[rule.ID] = i
	}
	deleted := make(map[string]bool, len(toDelete))
	for _, id := range toDelete {
		deleted[id] = true
	}
	storedIndex := make(map[string]int, len(stored))
	for j, rule := range stored {
		storedIndex[rule.ID] = j
	}
	pending := make(map[string]bool, len(toAdd)+len(toUpdate))
	for _, rule := range toAdd {
		pending[rule.ID] = true
	}
	for _, rule := range toUpdate {
		pending[rule.ID] = true
	}
	skipped := make(map[string]bool)

	priorityKey := func(rule configstoreTables.TableRoutingRule) string {
		scopeID := ""
		if rule.ScopeID != nil {
			scopeID = *rule.ScopeID
		}
		return rule.Scope + "\x00" + scopeID + "\x00" + strconv.Itoa(rule.Priority)
	}
	skip := func(rule configstoreTables.TableRoutingRule, holder configstoreTables.TableRoutingRule) {
		pending[rule.ID] = false
		skipped[rule.ID] = true
		action := "not adding it"
		if j, ok := storedIndex[rule.ID]; ok {
			stored[j] = storedByID[rule.ID]
			action = "keeping its last persisted version"
		}
		if _, inFile := fileOrder[holder.ID]; inFile {
			logger.Warn("routing rule %s (%q) from config.json: priority %d in %s is also set on rule %s (%q) in config.json; %s. Give each rule in a scope its own priority", routingRuleLabel(rule), rule.Name, rule.Priority, routingRuleScopeLabel(rule), routingRuleLabel(holder), holder.Name, action)
			return
		}
		logger.Warn("routing rule %s (%q) from config.json: priority %d in %s is already held by stored rule %s (%q), which is not in config.json; %s. Delete rule %s, or restore the id or name the config entry had before, to apply it", routingRuleLabel(rule), rule.Name, rule.Priority, routingRuleScopeLabel(rule), routingRuleLabel(holder), holder.Name, action, routingRuleLabel(holder))
	}

	for {
		groups := make(map[string][]configstoreTables.TableRoutingRule)
		var order []string
		addToGroup := func(rule configstoreTables.TableRoutingRule) {
			key := priorityKey(rule)
			if _, ok := groups[key]; !ok {
				order = append(order, key)
			}
			groups[key] = append(groups[key], rule)
		}
		for _, rule := range stored {
			if !deleted[rule.ID] {
				addToGroup(rule)
			}
		}
		for _, rule := range toAdd {
			if pending[rule.ID] {
				addToGroup(rule)
			}
		}

		changed := false
		for _, key := range order {
			group := groups[key]
			if len(group) < 2 {
				continue
			}
			var writes, settled []configstoreTables.TableRoutingRule
			for _, rule := range group {
				if pending[rule.ID] {
					writes = append(writes, rule)
				} else {
					settled = append(settled, rule)
				}
			}
			if len(writes) == 0 {
				continue
			}
			if len(settled) > 0 {
				for _, rule := range writes {
					skip(rule, settled[0])
				}
				changed = true
				continue
			}
			sort.SliceStable(writes, func(a, b int) bool { return fileOrder[writes[a].ID] < fileOrder[writes[b].ID] })
			for _, rule := range writes[1:] {
				skip(rule, writes[0])
			}
			changed = true
		}
		if !changed {
			break
		}
	}

	if len(skipped) == 0 {
		return toAdd, toUpdate
	}
	keptAdds := make([]configstoreTables.TableRoutingRule, 0, len(toAdd))
	for _, rule := range toAdd {
		if !skipped[rule.ID] {
			keptAdds = append(keptAdds, rule)
		}
	}
	keptUpdates := make([]configstoreTables.TableRoutingRule, 0, len(toUpdate))
	for _, rule := range toUpdate {
		if !skipped[rule.ID] {
			keptUpdates = append(keptUpdates, rule)
		}
	}
	return keptAdds, keptUpdates
}
