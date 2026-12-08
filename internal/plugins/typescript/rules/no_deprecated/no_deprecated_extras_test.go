package no_deprecated

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// referenceSourceLookup implements the original per-query full-file walkAst scans
// to verify 100% parity across all 6 lookup kinds and edge cases.
func referenceSourceLookup(
	tc *checker.Checker,
	sf *ast.SourceFile,
	kind sourceDeprecationLookupKind,
	name string,
	argCount int,
	matchArgCount bool,
	propertyOnly bool,
) (bool, string) {
	if tc == nil || sf == nil || name == "" {
		return false, ""
	}
	targetName := normalizeComparableName(name)
	if targetName == "" {
		return false, ""
	}
	root := sf.AsNode()

	switch kind {
	case sourceDeprecationAny:
		found := false
		reason := ""
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || (propertyOnly && !isPropertyLikeDeclaration(node)) {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			if !isDeclarationDeprecated(tc, node) {
				return false
			}
			found = true
			if reason == "" {
				reason = deprecatedReasonFromDeclaration(tc, node)
			}
			return reason != ""
		})
		return found, reason

	case sourceDeprecationVariable:
		found := false
		reason := ""
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || node.Kind != ast.KindVariableDeclaration {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			if !isDeclarationDeprecated(tc, node) {
				return false
			}
			found = true
			if reason == "" {
				reason = deprecatedReasonFromDeclaration(tc, node)
			}
			return reason != ""
		})
		return found, reason

	case sourceDeprecationStructuralProperty:
		found := false
		allDeprecated := true
		reason := ""
		walkAst(root, func(node *ast.Node) bool {
			if node == nil {
				return false
			}
			if node.Kind != ast.KindPropertyAssignment &&
				node.Kind != ast.KindPropertySignature &&
				node.Kind != ast.KindPropertyDeclaration {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			found = true
			if !isDeclarationDeprecated(tc, node) {
				allDeprecated = false
				return false
			}
			if reason == "" {
				reason = deprecatedReasonFromDeclaration(tc, node)
			}
			return reason != ""
		})
		return found && allDeprecated, reason

	case sourceDeprecationMethod:
		var candidates []*ast.Node
		hasSignature := false
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || (node.Kind != ast.KindMethodDeclaration && node.Kind != ast.KindMethodSignature) {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			if matchArgCount && len(node.Parameters()) != argCount {
				return false
			}
			candidates = append(candidates, node)
			if node.Body() == nil {
				hasSignature = true
			}
			return false
		})
		found := false
		allDeprecated := true
		reason := ""
		for _, node := range candidates {
			if hasSignature && node.Body() != nil {
				continue
			}
			found = true
			if !isDeclarationDeprecated(tc, node) {
				allDeprecated = false
				continue
			}
			if reason == "" {
				reason = deprecatedReasonFromDeclaration(tc, node)
			}
		}
		return found && allDeprecated, reason

	case sourceDeprecationFunction:
		var candidates []*ast.Node
		hasSignature := false
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || node.Kind != ast.KindFunctionDeclaration {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			if matchArgCount && len(node.Parameters()) != argCount {
				return false
			}
			candidates = append(candidates, node)
			if node.Body() == nil {
				hasSignature = true
			}
			return false
		})
		found := false
		allDeprecated := true
		reason := ""
		for _, node := range candidates {
			if hasSignature && node.Body() != nil {
				continue
			}
			found = true
			if !isDeclarationDeprecated(tc, node) {
				allDeprecated = false
				continue
			}
			if reason == "" {
				reason = deprecatedReasonFromDeclaration(tc, node)
			}
		}
		return found && allDeprecated, reason

	case sourceDeprecationProperty:
		found := false
		allDeprecated := true
		reason := ""
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || !isPropertyLikeDeclaration(node) {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			found = true
			if !isDeclarationDeprecated(tc, node) {
				allDeprecated = false
				return false
			}
			if reason == "" {
				reason = deprecatedReasonFromDeclaration(tc, node)
			}
			return reason != ""
		})
		return found && allDeprecated, reason
	}
	return false, ""
}

func TestSourceDeprecationStateLazyIndexParity(t *testing.T) {
	t.Parallel()

	const code = `
/** @deprecated */
const varNoReasonFirst = 1;
{
  /** @deprecated Use newVar instead. */
  const varNoReasonFirst = 2;
  void varNoReasonFirst;
}

const freshVar = 10;

interface FirstProps {
  /** @deprecated Early stop reason wins before later non-deprecated prop. */
  propReasonFirst: string;
  /** @deprecated */
  propEmptyReasonFirst: string;
  propNonDeprecatedFirst: string;
}

interface SecondProps {
  propReasonFirst: string;
  propEmptyReasonFirst: string;
  /** @deprecated Later reason after non-deprecated prop. */
  propNonDeprecatedFirst: string;
}

const objLiteral = {
  /** @deprecated Assign reason. */
  assignedOnly: 1,
};

class MethodContainer {
  /** @deprecated Zero-arg overload deprecated. */
  overloaded(): void;
  overloaded(x: number): void;
  /** @deprecated Body deprecation ignored when signature exists. */
  overloaded(x?: number): void { void x; }

  /** @deprecated All 1-arg overloads deprecated. */
  allOverloadsDep(a: string): void;
  /** @deprecated Second 1-arg overload. */
  allOverloadsDep(a: number): void;
  allOverloadsDep(a: string | number): void { void a; }

  /** @deprecated Implementation-only method deprecated. */
  implOnly(a: number, b: number): number { return a + b; }

  /** @deprecated Private field deprecated. */
  #secret = 1;

  /** @deprecated Getter deprecated without reason? No, has reason. */
  get accessorProp(): number { return this.#secret; }
}

interface AccessorCollision {
  set accessorProp(v: number);
}

/** @deprecated 1-arg function overload deprecated. */
function fnOverload(x: string): void;
function fnOverload(x: string, y: number): void;
/** @deprecated Implementation tag ignored when signatures exist. */
function fnOverload(x: string, y?: number): void { void x; void y; }

/** @deprecated First 1-arg deprecated, second 1-arg not deprecated. */
function fnMixedSameArity(x: string): void;
function fnMixedSameArity(x: number): void;
function fnMixedSameArity(x: string | number): void { void x; }

/** @deprecated Body-only function deprecated. */
function fnBodyOnly(a: string): string { return a; }
`

	rootDir := fixtures.GetRootDir()
	virtualFiles := map[string]string{
		tspath.ResolvePath(rootDir.Dir, "main.ts"): code,
	}
	fs := utils.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
	host := utils.CreateCompilerHost(rootDir.Dir, fs)
	compilerProgram, err := utils.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("failed to create program: %v", err)
	}
	sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
	if sf == nil {
		t.Fatal("failed to resolve main.ts")
	}
	tc, release := compilerProgram.GetTypeCheckerForFile(t.Context(), sf)
	defer release()

	state := newSourceDeprecationState(tc, sf)
	if state.indexed {
		t.Fatal("expected index to remain lazy before first non-empty lookup")
	}
	if dep, reason := state.lookup(sourceDeprecationAny, "", 0, false); dep || reason != "" || state.indexed {
		t.Fatal("expected empty-name lookup not to build index")
	}
	if dep, reason := state.lookup(sourceDeprecationAny, "#", 0, false); dep || reason != "" || state.indexed {
		t.Fatal("expected bare-# lookup not to build index")
	}

	names := []string{
		"varNoReasonFirst",
		"'varNoReasonFirst'",
		"freshVar",
		"propReasonFirst",
		"propEmptyReasonFirst",
		"propNonDeprecatedFirst",
		"assignedOnly",
		"overloaded",
		"allOverloadsDep",
		"implOnly",
		"#secret",
		"secret",
		"##secret",
		"accessorProp",
		"fnOverload",
		"fnMixedSameArity",
		"fnBodyOnly",
		"nonExistentSymbol",
	}
	kinds := []sourceDeprecationLookupKind{
		sourceDeprecationAny,
		sourceDeprecationVariable,
		sourceDeprecationStructuralProperty,
		sourceDeprecationMethod,
		sourceDeprecationFunction,
		sourceDeprecationProperty,
	}

	for _, kind := range kinds {
		for _, name := range names {
			for _, matchArgCount := range []bool{false, true} {
				maxArgs := 0
				if matchArgCount {
					maxArgs = 3
				}
				for argCount := 0; argCount <= maxArgs; argCount++ {
					gotDep, gotReason := state.lookup(kind, name, argCount, matchArgCount)
					wantDep, wantReason := referenceSourceLookup(tc, sf, kind, name, argCount, matchArgCount, false)
					if gotDep != wantDep || gotReason != wantReason {
						t.Fatalf(
							"kind=%d name=%q argCount=%d matchArg=%v: got (%v, %q), want (%v, %q)",
							kind, name, argCount, matchArgCount, gotDep, gotReason, wantDep, wantReason,
						)
					}
					// Exercise cache hit path as well.
					cachedDep, cachedReason := state.lookup(kind, name, argCount, matchArgCount)
					if cachedDep != wantDep || cachedReason != wantReason {
						t.Fatalf("cache hit mismatch for kind=%d name=%q", kind, name)
					}
				}
			}
			// Also verify deprecatedInfoByTargetName with propertyOnly=true.
			targetName := normalizeComparableName(name)
			gotPropOnlyDep, gotPropOnlyReason := state.deprecatedInfoByTargetName(targetName, true)
			wantPropOnlyDep, wantPropOnlyReason := referenceSourceLookup(tc, sf, sourceDeprecationAny, name, 0, false, true)
			if gotPropOnlyDep != wantPropOnlyDep || gotPropOnlyReason != wantPropOnlyReason {
				t.Fatalf(
					"propertyOnly=true name=%q: got (%v, %q), want (%v, %q)",
					name, gotPropOnlyDep, gotPropOnlyReason, wantPropOnlyDep, wantPropOnlyReason,
				)
			}
		}
	}

	if !state.indexed {
		t.Fatal("expected index to be built once after non-empty lookups")
	}
}

func TestNoDeprecatedJsxClosingTagSpine(t *testing.T) {
	t.Parallel()

	const code = `
declare namespace JSX {
  interface Element {}
  interface IntrinsicElements {
    div: { children?: unknown };
  }
}

/** @deprecated Use CurrentComp instead. */
declare function OldComp(props: { value?: number; children?: unknown }): JSX.Element;

declare const Ns: {
  /** @deprecated Use Ns.Current instead. */
  OldSub(props: { children?: unknown }): JSX.Element;
};

/** @deprecated Use currentVal instead. */
const oldVal = 42;

const view = (
  <div>
    <OldComp value={oldVal}>{oldVal}</OldComp>
    <Ns.OldSub>{oldVal}</Ns.OldSub>
  </div>
);
void view;
`
	diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
		"react.tsx": code,
	}, "react.tsx", nil)

	// Bare closing tag </OldComp> is suppressed (OldComp reports once), whereas
	// member-access closing tag </Ns.OldSub> reports OldSub on both tags (matching
	// upstream JSXClosingElement > JSXIdentifier parity), plus three oldVal usages.
	if len(diagnostics) != 6 {
		t.Fatalf("expected 6 diagnostics, got %d: %#v", len(diagnostics), diagnostics)
	}
	counts := map[string]int{}
	for _, d := range diagnostics {
		counts[code[d.Range.Pos():d.Range.End()]]++
	}
	if counts["OldComp"] != 1 || counts["OldSub"] != 2 || counts["oldVal"] != 3 {
		t.Fatalf("unexpected diagnostic range counts: %#v", counts)
	}
}

func BenchmarkNoDeprecatedCrossFileAndJsx(b *testing.B) {
	var depBuilder strings.Builder
	var mainBuilder strings.Builder
	mainBuilder.WriteString(`
declare namespace JSX {
  interface Element {}
  interface IntrinsicElements {
    div: { children?: unknown };
  }
}
/** @deprecated Use modernHelper instead. */
function legacyLocal(x: number): number { return x; }
`)
	for i := range 120 {
		fmt.Fprintf(&depBuilder, "export function extFn%d(x: number): number { return x + %d; }\n", i, i)
		fmt.Fprintf(&depBuilder, "export const extVal%d = %d;\n", i, i)
	}
	mainBuilder.WriteString("import {\n")
	for i := range 120 {
		fmt.Fprintf(&mainBuilder, "  extFn%d,\n  extVal%d,\n", i, i)
	}
	mainBuilder.WriteString("} from './dep';\n")
	mainBuilder.WriteString("export function renderAll(): JSX.Element {\n  let acc = legacyLocal(1);\n")
	for i := range 120 {
		fmt.Fprintf(&mainBuilder, "  acc += extFn%d(extVal%d);\n", i, i)
	}
	mainBuilder.WriteString("  return <div>{acc}</div>;\n}\n")

	rootDir := fixtures.GetRootDir()
	virtualFiles := map[string]string{
		tspath.ResolvePath(rootDir.Dir, "dep.ts"):   depBuilder.String(),
		tspath.ResolvePath(rootDir.Dir, "main.tsx"): mainBuilder.String(),
	}
	fs := utils.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
	host := utils.CreateCompilerHost(rootDir.Dir, fs)
	compilerProgram, err := utils.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		b.Fatalf("failed to create program: %v", err)
	}
	sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.tsx")))
	if sf == nil {
		b.Fatal("failed to resolve main.tsx")
	}
	programs := []*lintprogram.Program{lintprogram.NewFromCompiler(compilerProgram)}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{sf.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(_ *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     "no-deprecated",
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoDeprecatedRule.Run(ctx, nil)
				},
			}}
		},
	})
	if err != nil {
		b.Fatalf("PrepareLintPlan: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		count := 0
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Report: func(_ rule.RuleDiagnostic) {
					count++
				},
			},
		})
		if err != nil {
			b.Fatalf("RunLinter: %v", err)
		}
		if count != 1 {
			b.Fatalf("expected 1 diagnostic, got %d", count)
		}
	}
}
