package rule

import "github.com/microsoft/TypeScript/tsc/shim/ast"

// DiagnosticSeverity represents the severity level of a diagnostic
type DiagnosticSeverity int

const (
	SeverityError DiagnosticSeverity = iota
	SeverityWarning
	SeverityOff
)

// String returns the string representation of the severity
func (s DiagnosticSeverity) String() string {
	switch s {
	case SeverityError:
		return "error"
	case SeverityWarning:
		return "warn"
	case SeverityOff:
		return "off"
	default:
		return "error"
	}
}

// Int returns the numeric representation of the severity.
func (s DiagnosticSeverity) Int() int {
	switch s {
	case SeverityError:
		return 1
	case SeverityWarning:
		return 2
	case SeverityOff:
		return 0
	default:
		return 0
	}
}

// ParseSeverity converts a string to DiagnosticSeverity
func ParseSeverity(level string) DiagnosticSeverity {
	switch level {
	case "error":
		return SeverityError
	case "warn", "warning":
		return SeverityWarning
	case "off":
		return SeverityOff
	default:
		return SeverityError // Default to error for unknown values
	}
}

// NormalizeOptions returns a rule's options in ESLint context.options form
// ([]any): an array value passes through as-is, and a bare value is wrapped
// as a single-element array so every caller reads options[0] uniformly.
//
// It returns an empty (non-nil) slice when no options were configured, so both
// native rules (which key on `len == 0 → defaults`) and the eslint-plugin host
// (which serializes context.options to JSON and needs `[]`, not `null`) share a
// single normalization path.
func NormalizeOptions(raw any) []any {
	if raw == nil {
		return []any{}
	}
	if arr, ok := raw.([]interface{}); ok {
		return arr
	}
	return []any{raw}
}

const (
	listenerPhaseStrideShift = 9
	// ListenerPhaseStride separates the six listener dispatch phases
	// (enter, exit, allow-pattern enter/exit, not-allow-pattern enter/exit)
	// in synthetic ast.Kind space.
	ListenerPhaseStride ast.Kind = 1 << listenerPhaseStrideShift
	ListenerPhaseCount           = 6
	ListenerSlotCount            = ListenerPhaseCount << listenerPhaseStrideShift
)

// Compile-time check that native ast.Kind values fit strictly within one phase stride.
const _ = uint(ListenerPhaseStride - ast.KindCount - 1)

const (
	listenerOnExitOffset            ast.Kind = ListenerPhaseStride
	listenerOnAllowPatternOffset    ast.Kind = 2 * ListenerPhaseStride
	listenerOnNotAllowPatternOffset ast.Kind = 4 * ListenerPhaseStride
)

func ListenerOnExit(kind ast.Kind) ast.Kind {
	return kind + listenerOnExitOffset
}

// TODO(port): better name
func ListenerOnAllowPattern(kind ast.Kind) ast.Kind {
	return kind + listenerOnAllowPatternOffset
}
func ListenerOnNotAllowPattern(kind ast.Kind) ast.Kind {
	return kind + listenerOnNotAllowPatternOffset
}

type RuleListeners map[ast.Kind](func(node *ast.Node))

type Rule struct {
	Name             string
	RequiresTypeInfo bool
	// RequiresCrossFileAST marks a non-type-aware rule whose execution inspects
	// sibling SourceFile ASTs or module-graph edges across the bound Program
	// (via program.FromContext). Rules with RequiresTypeInfo: true already
	// require a full Program and need not set this flag.
	RequiresCrossFileAST bool
	// IsEslintPluginRule marks a placeholder rule whose actual execution
	// happens in a Node worker — an ESLint-plugin rule mounted via the
	// config's object-form `plugins`. Its Run is a no-op in Go; the linter
	// splits these out and dispatches them to the plugin-lint host.
	IsEslintPluginRule bool
	// Schema validates the rule's resolved options array (ESLint's
	// context.options — the config array after the severity level) before
	// linting starts, filling schema-declared `default` values into the
	// options in place the way ajv's `useDefaults` does for ESLint (see
	// internal/rule/schema.Validate). Rules that take no options should set it
	// to the shared [EmptyArraySchema]. Every registered rule must declare a
	// schema; only ESLint-plugin placeholder rules (whose options the Node
	// worker's own ESLint validates) leave it nil.
	Schema *Schema
	Run    func(ctx RuleContext, options []any) RuleListeners
}

func CreateRule(r Rule) Rule {
	return Rule{
		Name:                 "@typescript-eslint/" + r.Name,
		RequiresTypeInfo:     r.RequiresTypeInfo,
		RequiresCrossFileAST: r.RequiresCrossFileAST,
		Schema:               r.Schema,
		Run:                  r.Run,
	}
}
