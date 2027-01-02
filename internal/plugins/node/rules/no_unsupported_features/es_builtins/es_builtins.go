package es_builtins

import (
	"cmp"
	_ "embed"
	"maps"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/npmsemver"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

//go:embed es_builtins.schema.json
var schemaJSON []byte

// The upstream table is constant. Parse each support range once rather than
// repeating semver parsing for every file, including files with no API reads.
var supportRanges = func() map[string]npmsemver.Range {
	ranges := map[string]npmsemver.Range{}
	for _, builtin := range builtins {
		if _, exists := ranges[builtin.since]; exists {
			continue
		}
		parsed, ok := npmsemver.Parse(">=" + builtin.since)
		if !ok {
			panic("invalid ES builtin support version: " + builtin.since)
		}
		ranges[builtin.since] = parsed
	}
	return ranges
}()

var allESBuiltinPreFilter = func() []string {
	roots := make(map[string]struct{}, len(builtins))
	for _, builtin := range builtins {
		root, _, _ := strings.Cut(builtin.name, ".")
		roots[root] = struct{}{}
	}
	for _, g := range referencetracker.GlobalObjectNames {
		delete(roots, g)
	}
	preFilter := make([]string, 0, len(referencetracker.GlobalObjectNames)+len(roots))
	preFilter = append(preFilter, referencetracker.GlobalObjectNames[:]...)
	preFilter = append(preFilter, slices.Sorted(maps.Keys(roots))...)
	return preFilter
}()

type esBuiltinInfo struct {
	name  string
	since string
}

type compiledESBuiltins struct {
	globals   *referencetracker.GlobalTraceSpec[*esBuiltinInfo]
	preFilter []string
}

type esBuiltinsCacheKey struct {
	versionRaw string
	ignoresKey string
}

const maxCachedESBuiltinsPerGen = 64

var esBuiltinsCache = utils.NewRotatingCache[esBuiltinsCacheKey, *compiledESBuiltins](maxCachedESBuiltinsPerGen)

func getCompiledESBuiltins(version npmsemver.Range, ignores []any) *compiledESBuiltins {
	key := esBuiltinsCacheKey{
		versionRaw: version.Raw(),
		ignoresKey: nodeutil.NormalizeIgnoreKey(ignores),
	}
	if cached, ok := esBuiltinsCache.Get(key); ok {
		return cached
	}
	var ignored map[string]struct{}
	if key.ignoresKey != "" {
		ignored = nodeutil.IgnoreSet(ignores)
	}
	compiled := compileESBuiltins(version, ignored)
	key.versionRaw = strings.Clone(key.versionRaw)
	actual, _ := esBuiltinsCache.LoadOrStore(key, compiled)
	return actual
}

func compileESBuiltins(version npmsemver.Range, ignored map[string]struct{}) *compiledESBuiltins {
	globals := map[string]*referencetracker.TraceSpec[*esBuiltinInfo]{}
	supported := make(map[string]bool, len(supportRanges))
	for _, builtin := range builtins {
		if _, skip := ignored[builtin.name]; skip {
			continue
		}
		available, checked := supported[builtin.since]
		if !checked {
			available = version.IsSubsetOfRange(supportRanges[builtin.since])
			supported[builtin.since] = available
		}
		if available {
			continue
		}
		properties := globals
		var spec *referencetracker.TraceSpec[*esBuiltinInfo]
		for _, part := range strings.Split(builtin.name, ".") {
			spec = properties[part]
			if spec == nil {
				spec = &referencetracker.TraceSpec[*esBuiltinInfo]{
					Properties: map[string]*referencetracker.TraceSpec[*esBuiltinInfo]{},
				}
				properties[part] = spec
			}
			properties = spec.Properties
		}
		spec.Events |= referencetracker.EventRead
		spec.Value = &esBuiltinInfo{name: builtin.name, since: builtin.since}
	}
	if len(globals) == 0 {
		return &compiledESBuiltins{}
	}
	preFilter := make([]string, 0, len(referencetracker.GlobalObjectNames)+len(globals))
	preFilter = append(preFilter, referencetracker.GlobalObjectNames[:]...)
	preFilter = append(preFilter, slices.Sorted(maps.Keys(globals))...)
	return &compiledESBuiltins{
		globals:   referencetracker.NewGlobalTraceSpec(globals),
		preFilter: preFilter,
	}
}

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/no-unsupported-features/es-builtins.js
var ESBuiltinsRule = rule.Rule{
	Name:   "node/no-unsupported-features/es-builtins",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var opts map[string]any
		if len(options) > 0 {
			opts, _ = options[0].(map[string]any)
		}
		ignores, _ := opts["ignores"].([]any)
		version, hasExplicit := nodeutil.ExplicitNodeVersion(ctx, opts)
		if !hasExplicit {
			if !nodeutil.MayHaveAnyDeclaredGlobal(ctx, allESBuiltinPreFilter) {
				return nil
			}
			version = nodeutil.ConfiguredNodeVersion(ctx, opts)
		}
		compiled := getCompiledESBuiltins(version, ignores)
		if compiled.globals == nil || !nodeutil.MayHaveAnyDeclaredGlobal(ctx, compiled.preFilter) {
			return nil
		}
		// Copy after early exits so ctx does not escape on the fast path.
		ruleCtx := ctx
		versionRaw := version.Raw()
		return rule.RuleListeners{rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
			type diagnostic struct {
				node    *ast.Node
				message rule.RuleMessage
			}
			var diagnostics []diagnostic
			referencetracker.NewSpecTracker(referencetracker.New(ruleCtx), func(ev referencetracker.Event[*esBuiltinInfo]) {
				info := ev.Value
				// JSDoc type nodes are comments to the upstream JavaScript parser.
				if info == nil || utils.IsJSDocSyntaxNode(ev.Node) {
					return
				}
				diagnostics = append(diagnostics, diagnostic{ev.Node, rule.RuleMessage{
					Id: "not-supported-till",
					Description: "The '" + info.name + "' is still an experimental feature and is not supported until Node.js " +
						info.since + ". The configured version range is '" + versionRaw + "'.",
					Data: map[string]string{"name": info.name, "supported": info.since, "version": versionRaw},
				}})
			}).TrackGlobals(compiled.globals)
			slices.SortStableFunc(diagnostics, func(a, b diagnostic) int {
				return cmp.Or(cmp.Compare(a.node.Pos(), b.node.Pos()), cmp.Compare(a.node.End(), b.node.End()))
			})
			for _, diagnostic := range diagnostics {
				ruleCtx.ReportNode(diagnostic.node, diagnostic.message)
			}
		}}
	},
}
