package rule

import "unsafe"

// ConfiguredRule is one enabled rule after configuration resolution. It is a
// rule-framework value: config produces it and linter consumes it.
type ConfiguredRule struct {
	Name                     string
	Environment              *RuleEnvironment
	Severity                 DiagnosticSeverity
	RequiresTypeInfo         bool
	RequiresCrossFileAST     bool
	RequiresModuleResolution bool
	// IsEslintPluginRule marks a rule that executes in the Node plugin-lint
	// worker rather than natively in Go. Run remains a no-op placeholder for
	// those entries.
	IsEslintPluginRule bool
	// Options is the raw user-configured rule options after severity. Native
	// rules capture it in Run; the Node worker consumes it directly.
	Options []any
	Run     func(ctx RuleContext) RuleListeners
}

// RuleEnvironment is the immutable file-level configuration shared by every
// configured rule in one resolved config shape.
type RuleEnvironment struct {
	Settings map[string]interface{}
	// LanguageOptions is normalized once and exposed through ctx.LanguageOptions;
	// it also selects the language-global catalog. Its zero value means latest
	// ECMAScript with module source semantics.
	LanguageOptions LanguageOptions
	// Globals contains config-declared language globals. Inline declarations
	// are merged once per source file during execution.
	Globals map[string]GlobalAccess
	// TypeServicesEnabled reports whether this file's effective config enables a
	// TypeScript project (`parserOptions.project` or `parserOptions.projectService`).
	// Paired with Program checker capability, it aligns native ESTree projection
	// (such as `no-restricted-syntax`) with typed ESLint plugin execution.
	TypeServicesEnabled bool

	// cache lazily points to an *environmentCache owned by this RuleEnvironment.
	// Stored as an unsafe.Pointer (rather than an embedded sync.Map or
	// atomic.Pointer) so value copies of RuleEnvironment do not trip go vet
	// lock-copying checks, while Go's GC traces the pointer and reclaims the
	// cache automatically when the RuleEnvironment becomes unreachable.
	cache unsafe.Pointer
}

// InitCache eagerly initializes the environment's backing cache pointer so
// subsequent concurrent readers (including value copies of *RuleEnvironment)
// observe a fixed, already-initialized pointer without mutating the struct.
// Safe for concurrent calls and nil receivers.
func (e *RuleEnvironment) InitCache() {
	if e == nil {
		return
	}
	e.ensureCache()
}

// FilterNonTypeAwareRules returns the entries that do not require a checker.
// The input is immutable shared config state and is never compacted in place.
func FilterNonTypeAwareRules(rules []ConfiguredRule) []ConfiguredRule {
	filtered := make([]ConfiguredRule, 0, len(rules))
	for _, configured := range rules {
		if !configured.RequiresTypeInfo {
			filtered = append(filtered, configured)
		}
	}
	return filtered
}
