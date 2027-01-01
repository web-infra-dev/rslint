package no_cycle

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// The dependency graph this rule reads, and every question asked of it, live
// in graph.go. What is left here is the rule itself: its options, the per-file
// entry point, and the message it reports.

//go:embed no_cycle.schema.json
var schemaJSON []byte

const unlimitedDepth = int(^uint(0) >> 1)

type ruleOptions struct {
	maxDepth                           int
	ignoreExternal                     bool
	allowUnsafeDynamicCyclicDependency bool
	referenceKinds                     program.ModuleReferenceKinds
}

// NoCycleRule forbids dependency paths that resolve back to the linted module.
//
// See: https://github.com/import-js/eslint-plugin-import/blob/main/src/rules/no-cycle.js
var NoCycleRule = rule.Rule{
	Name:                     "import/no-cycle",
	RequiresCrossFileAST:     true,
	RequiresModuleResolution: true,
	Schema:                   rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)
		if opts.maxDepth == 1 {
			checkDirectCycles(ctx, opts)
		} else {
			checkSourceFile(ctx, opts)
		}
		return nil
	},
}

func parseOptions(options []any) ruleOptions {
	opts := ruleOptions{
		maxDepth:       unlimitedDepth,
		referenceKinds: program.ESModuleReferences,
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})

	if maxDepth, ok := parseMaxDepth(optsMap["maxDepth"]); ok {
		opts.maxDepth = maxDepth
	}
	opts.ignoreExternal, _ = optsMap["ignoreExternal"].(bool)
	opts.allowUnsafeDynamicCyclicDependency, _ = optsMap["allowUnsafeDynamicCyclicDependency"].(bool)
	if commonJS, _ := optsMap["commonjs"].(bool); commonJS {
		opts.referenceKinds |= program.CommonJSReferences
	}
	if amd, _ := optsMap["amd"].(bool); amd {
		opts.referenceKinds |= program.AMDReferences
	}
	if esmodule, ok := optsMap["esmodule"].(bool); ok {
		if esmodule {
			opts.referenceKinds |= program.ESModuleReferences
		} else {
			opts.referenceKinds &^= program.ESModuleReferences
		}
	}

	return opts
}

func parseMaxDepth(raw any) (int, bool) {
	switch value := raw.(type) {
	case nil:
		return 0, false
	case int:
		return normalizeDepth(value)
	case int64:
		return normalizeDepth(int(value))
	case float64:
		if math.IsInf(value, 1) {
			return unlimitedDepth, true
		}
		if math.Trunc(value) != value {
			return 0, false
		}
		return normalizeDepth(int(value))
	case float32:
		if math.IsInf(float64(value), 1) {
			return unlimitedDepth, true
		}
		if math.Trunc(float64(value)) != float64(value) {
			return 0, false
		}
		return normalizeDepth(int(value))
	case json.Number:
		if i, err := value.Int64(); err == nil {
			return normalizeDepth(int(i))
		}
		if f, err := value.Float64(); err == nil {
			return normalizeDepth(int(f))
		}
	case string:
		if value == "∞" {
			return unlimitedDepth, true
		}
	}
	return 0, false
}

func normalizeDepth(depth int) (int, bool) {
	if depth < 1 {
		return 0, false
	}
	return depth, true
}

func checkSourceFile(ctx rule.RuleContext, opts ruleOptions) {
	sourceProgram := program.FromContext(&ctx)
	if ctx.SourceFile == nil || !sourceProgram.IsValid() || !sourceProgram.OwnsSourceFile(ctx.SourceFile) {
		return
	}

	myPath := ctx.SourceFile.FileName()
	if myPath == "" || myPath == "<text>" {
		return
	}

	// Every report sits on a reference this file wrote, so a file that wrote
	// none has no answer to look up. Asking that of the file alone, before the
	// graph, is what keeps an import-free or type-only file off the build: the
	// graph spans the effective source set, and the editor discards it on every
	// keystroke, so there is no run to amortize it over on that path.
	sourceGraph := sourceProgram.ModuleGraph()
	selfPathKey := ctx.SourceFile.PathKey()
	edges := sourceGraph.FileReferences(selfPathKey, opts.referenceKinds)
	if !hasPotentialCycleEdge(selfPathKey, edges, opts) {
		return
	}
	settings := import_utils.SettingsFor(ctx)
	if fileIsExcluded(settings, opts, myPath.AsString()) {
		return
	}

	graph := moduleGraphFor(ctx, sourceGraph, settings, opts)
	if graph == nil {
		return
	}
	self, ok := graph.lookupIncludedNode(sourceGraph, selfPathKey, myPath.AsString())
	if !ok {
		return
	}
	graph.ensureExplored(sourceGraph, self)

	// A reference is only reportable when its target reaches this file again,
	// which puts the two in one strongly connected group. Files holding no
	// such reference — nearly all of them in a healthy project — are answered
	// from the group numbers alone, without walking the graph.
	if !graph.hasCyclicCandidate(opts, self) {
		return
	}

	node := &graph.nodes[self]
	var reportNodes []*ast.Node
	scratch := acquireBFSScratch(len(graph.nodes))
	defer releaseBFSScratch(scratch)
	for r := range node.edges {
		if !graph.isReportCandidate(opts, self, r) {
			continue
		}
		route, found := graph.detectCycle(opts, self, scratch, node.edge[r])
		if !found {
			continue
		}

		if reportNodes == nil {
			reportNodes = reportNodesFor(ctx.SourceFile, opts.referenceKinds)
		}
		if r < len(reportNodes) && reportNodes[r] != nil {
			ctx.ReportNode(reportNodes[r], messageCycle(route))
		}
	}
}

func hasPotentialCycleEdge(self tspath.PathKey, edges []program.ModuleEdge, opts ruleOptions) bool {
	for i := range edges {
		edge := &edges[i]
		if edge.TypeOnly || edge.TargetPathKey == "" || edge.TargetPathKey == self {
			continue
		}
		if opts.allowUnsafeDynamicCyclicDependency && edge.Dynamic() {
			continue
		}
		if !import_utils.HasAuthoredModuleAttributes(edge.Attributes) {
			continue
		}
		return true
	}
	return false
}

func checkDirectCycles(ctx rule.RuleContext, opts ruleOptions) {
	sourceProgram := program.FromContext(&ctx)
	if ctx.SourceFile == nil || !sourceProgram.IsValid() || !sourceProgram.OwnsSourceFile(ctx.SourceFile) {
		return
	}
	myPath := ctx.SourceFile.FileName()
	if myPath == "" || myPath == "<text>" {
		return
	}
	sourceGraph := sourceProgram.ModuleGraph()
	edges := sourceGraph.FileReferences(ctx.SourceFile.PathKey(), opts.referenceKinds)
	if !hasPotentialCycleEdge(ctx.SourceFile.PathKey(), edges, opts) {
		return
	}
	settings := import_utils.SettingsFor(ctx)
	cycles := directCyclesFor(ctx, sourceGraph, settings, opts, edges)
	if len(cycles) == 0 {
		return
	}
	var reportNodes []*ast.Node
	seen := make(map[tspath.PathKey]bool)
	for _, cycle := range cycles {
		if opts.allowUnsafeDynamicCyclicDependency && (cycle.dynamic || cycle.dynamicBack) {
			continue
		}
		if seen[cycle.targetPathKey] {
			continue
		}
		// The general search marks a target only when it is visited, after
		// filtering the initial reference. A skipped dynamic import must not
		// suppress a later static import of the same file.
		seen[cycle.targetPathKey] = true
		if reportNodes == nil {
			reportNodes = reportNodesFor(ctx.SourceFile, opts.referenceKinds)
		}
		if cycle.refIndex >= 0 && cycle.refIndex < len(reportNodes) && reportNodes[cycle.refIndex] != nil {
			ctx.ReportNode(reportNodes[cycle.refIndex], messageCycle(nil))
		}
	}
}

// reportNodesFor maps edge indices back to the currently linted SourceFile's
// AST nodes strictly on the diagnostic reporting path so cached graph state
// never retains *ast.Node pointers.
func reportNodesFor(file *ast.SourceFile, kinds program.ModuleReferenceKinds) []*ast.Node {
	specifiers := modules.Collect(file, kinds)
	var nodes []*ast.Node
	for i := range specifiers {
		specifier := ast.SkipParentheses(specifiers[i].Specifier())
		if specifier == nil || !ast.IsStringLiteralLike(specifier) {
			continue
		}
		reportNode := specifiers[i].Declaration()
		if reportNode == nil {
			reportNode = specifier
		}
		nodes = append(nodes, reportNode)
	}
	return nodes
}

func messageCycle(route []routeStep) rule.RuleMessage {
	description := "Dependency cycle detected."
	if len(route) > 0 {
		parts := make([]string, 0, len(route))
		for _, step := range route {
			parts = append(parts, fmt.Sprintf("%s:%d", step.value, step.line))
		}
		description = "Dependency cycle via " + strings.Join(parts, "=>")
	}
	return rule.RuleMessage{
		Id:          "cycle",
		Description: description,
	}
}
