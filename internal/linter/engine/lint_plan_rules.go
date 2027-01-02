package engine

import (
	"sync"
	"weak"

	"github.com/web-infra-dev/rslint/internal/rule"
)

// RuleSetKey identifies a prepared rule set's pre-filter input slice and
// checker capability without strongly retaining rule closures or compiler
// generations for cache lookups.
type RuleSetKey struct {
	first          weak.Pointer[rule.ConfiguredRule]
	length         int
	hasTypeChecker bool
}

// PreparedRuleSet is the immutable rule selection shared by file plans with
// the same configured rules and checker capability. Execution consumes these
// ordered projections without selecting or copying rules again. File contexts,
// checker instances, language defaults and plugin routing remain per-file.
//
// Construct PreparedRuleSet via PrepareRuleSet or PrepareLintPlan so its
// pre-filter RuleSetKey is populated. PreparedRuleSet contains an unexported
// rule.OptionCache (sync.Map) and must always be passed by pointer.
type PreparedRuleSet struct {
	All     []rule.ConfiguredRule
	Native  []rule.ConfiguredRule
	Plugins []rule.ConfiguredRule

	Environment           *rule.RuleEnvironment
	PluginLanguageOptions rule.LanguageOptions
	RequiresCrossFileAST  bool

	options rule.OptionCache
	key     ruleSetKey
}

// optionCache returns the prepared rule set's shared per-rule parsed-option
// cache, or nil when s is nil.
func (s *PreparedRuleSet) optionCache() *rule.OptionCache {
	if s == nil {
		return nil
	}
	return &s.options
}

// Key returns the weak-pointer-backed identity of the pre-filter input slice
// and checker capability used to build s, preserving cache identity even when
// FilterNonTypeAwareRules allocated a filtered projection. Key is nil-safe and
// returns the zero RuleSetKey when s is nil or was not constructed via
// PrepareRuleSet or PrepareLintPlan.
func (s *PreparedRuleSet) Key() RuleSetKey {
	if s == nil || s.key.first == nil {
		return RuleSetKey{}
	}
	return RuleSetKey{
		first:          weak.Make(s.key.first),
		length:         s.key.length,
		hasTypeChecker: s.key.hasTypeChecker,
	}
}

// ruleSetBuilder belongs only to plan preparation. Its identity table is
// discarded after workers join; published plans retain only prepared sets.
type ruleSetBuilder struct {
	sets sync.Map // ruleSetKey -> *PreparedRuleSet
}

type ruleSetKey struct {
	// A typed pointer keeps the input alive. Exact start and length distinguish
	// immutable slice ranges; equal names do not imply equal configurations.
	first          *rule.ConfiguredRule
	length         int
	hasTypeChecker bool
}

func (builder *ruleSetBuilder) prepare(rules []rule.ConfiguredRule, hasTypeChecker bool) *PreparedRuleSet {
	if len(rules) == 0 {
		return nil
	}
	key := ruleSetKey{first: &rules[0], length: len(rules), hasTypeChecker: hasTypeChecker}
	if cached, ok := builder.sets.Load(key); ok {
		return cached.(*PreparedRuleSet) //nolint:forcetypeassert // Private table stores only prepared sets, including nil.
	}
	// Preparation is pure. Concurrent misses may compute duplicate candidates,
	// but every reader receives the same complete winning set.
	prepared := PrepareRuleSet(rules, hasTypeChecker)
	actual, _ := builder.sets.LoadOrStore(key, prepared)
	return actual.(*PreparedRuleSet) //nolint:forcetypeassert // See the private table invariant above.
}

// PrepareRuleSet partitions rules into immutable native and JS-plugin
// projections for the given checker capability. When hasTypeChecker is false,
// rules with RequiresTypeInfo are filtered out via rule.FilterNonTypeAwareRules
// while retaining the pre-filter input slice identity for Key(). Returns nil
// when rules is empty or no eligible rules remain after filtering.
func PrepareRuleSet(rules []rule.ConfiguredRule, hasTypeChecker bool) *PreparedRuleSet {
	if len(rules) == 0 {
		return nil
	}
	key := ruleSetKey{first: &rules[0], length: len(rules), hasTypeChecker: hasTypeChecker}
	if !hasTypeChecker {
		rules = rule.FilterNonTypeAwareRules(rules)
	}
	if len(rules) == 0 {
		return nil
	}
	prepared := &PreparedRuleSet{All: rules, key: key}
	nativeCount := 0
	for _, configured := range rules {
		// Preserve the plugin projection's last configured environment, while
		// native execution uses the first native rule's non-nil environment.
		if configured.Environment != nil {
			prepared.PluginLanguageOptions = configured.Environment.LanguageOptions
		}
		if !configured.IsEslintPluginRule {
			nativeCount++
			prepared.RequiresCrossFileAST = prepared.RequiresCrossFileAST || configured.RequiresCrossFileAST
			if prepared.Environment == nil {
				prepared.Environment = configured.Environment
			}
		}
	}
	switch nativeCount {
	case len(rules):
		prepared.Native = rules
	case 0:
		prepared.Plugins = rules
	default:
		// Partition once, preserving order within each executor's projection.
		// Uniform sets reuse the eligible input without another allocation.
		partition := make([]rule.ConfiguredRule, len(rules))
		prepared.Native = partition[:nativeCount:nativeCount]
		prepared.Plugins = partition[nativeCount:]
		nativeIndex, pluginIndex := 0, 0
		for _, configured := range rules {
			if configured.IsEslintPluginRule {
				prepared.Plugins[pluginIndex] = configured
				pluginIndex++
			} else {
				prepared.Native[nativeIndex] = configured
				nativeIndex++
			}
		}
	}
	return prepared
}
