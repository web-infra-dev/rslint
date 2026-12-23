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
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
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
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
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

	for _, name := range []string{"varNoReasonFirst", "'varNoReasonFirst'"} {
		gotDep, gotReason := state.lookup(sourceDeprecationAny, name, 0, false)
		wantDep, wantReason := referenceSourceLookup(tc, sf, sourceDeprecationAny, name, 0, false, false)
		if gotDep != wantDep || gotReason != wantReason {
			t.Fatalf("first-lookup name=%q: got (%v, %q), want (%v, %q)", name, gotDep, gotReason, wantDep, wantReason)
		}
	}
	if !state.hasFirstLookup || state.indexed {
		t.Fatalf("expected first distinct lookup key to stream without building file index (hasFirstLookup=%v, indexed=%v)", state.hasFirstLookup, state.indexed)
	}

	for _, kind := range kinds {
		for _, name := range names {
			for _, matchArgCount := range []bool{false, true} {
				maxArgs := 0
				if matchArgCount {
					maxArgs = 3
				}
				for argCount := 0; argCount <= maxArgs; argCount++ {
					wantDep, wantReason := referenceSourceLookup(tc, sf, kind, name, argCount, matchArgCount, false)

					// Verify zero-slice first-lookup streaming path on a fresh state.
					freshState := newSourceDeprecationState(tc, sf)
					streamDep, streamReason := freshState.lookup(kind, name, argCount, matchArgCount)
					if streamDep != wantDep || streamReason != wantReason {
						t.Fatalf(
							"stream kind=%d name=%q argCount=%d matchArg=%v: got (%v, %q), want (%v, %q)",
							kind, name, argCount, matchArgCount, streamDep, streamReason, wantDep, wantReason,
						)
					}
					if freshState.indexed {
						t.Fatalf("expected single lookup on freshState not to build index for kind=%d name=%q", kind, name)
					}

					// Verify indexed multi-lookup path and cache hit path on shared state.
					gotDep, gotReason := state.lookup(kind, name, argCount, matchArgCount)
					if gotDep != wantDep || gotReason != wantReason {
						t.Fatalf(
							"indexed kind=%d name=%q argCount=%d matchArg=%v: got (%v, %q), want (%v, %q)",
							kind, name, argCount, matchArgCount, gotDep, gotReason, wantDep, wantReason,
						)
					}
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
	if _, ok := state.declsByName["freshVar"]; ok {
		t.Fatal("expected non-deprecated declaration name freshVar not to be stored in declsByName")
	}
	if len(state.declsByName["propNonDeprecatedFirst"]) != 2 {
		t.Fatalf("expected mixed-deprecation name propNonDeprecatedFirst to retain all declarations, got %d", len(state.declsByName["propNonDeprecatedFirst"]))
	}
}

func TestSourceDeprecationStateZeroNegativeCacheBloat(t *testing.T) {
	t.Parallel()

	const code = `
/** Regular JSDoc without deprecation tag. */
function helperA(x: number): number { return x + 1; }
/** Another non-deprecated doc comment. */
const valueA = helperA(1);
export const catalog = {
  sku0: valueA,
  sku1: 2,
  sku2: 3,
};
export const serialized = JSON.stringify(catalog);
export const keys = Object.keys(catalog);
`
	rootDir := fixtures.GetRootDir()
	virtualFiles := map[string]string{
		tspath.ResolvePath(rootDir.Dir, "main.ts"): code,
	}
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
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
	for _, stmt := range sf.Statements.Nodes {
		if state.isDeclarationDeprecated(stmt) {
			t.Fatalf("unexpected deprecated statement: %v", stmt.Kind)
		}
	}
	if state.deprecatedDecls != nil || state.reasonMemo != nil {
		t.Fatal("expected negative declaration checks not to allocate deprecatedDecls or reasonMemo")
	}

	if dep, reason := state.lookup(sourceDeprecationVariable, "JSON", 0, false); dep || reason != "" {
		t.Fatalf("unexpected JSON deprecation: (%v, %q)", dep, reason)
	}
	if state.indexed || state.declsByName != nil || state.sourceDeprecationCache != nil {
		t.Fatal("expected first fallback lookup not to build index or allocate lookup cache map")
	}

	if dep, reason := state.lookup(sourceDeprecationVariable, "Object", 0, false); dep || reason != "" {
		t.Fatalf("unexpected Object deprecation: (%v, %q)", dep, reason)
	}
	if !state.indexed || state.declsByName != nil || state.sourceDeprecationCache != nil || state.deprecatedDecls != nil {
		t.Fatal("expected file without @deprecated tags to leave declsByName, sourceDeprecationCache, and deprecatedDecls nil")
	}
}

func countEagerJSDoc(sf *ast.SourceFile) int {
	total := 0
	walkAst(sf.AsNode(), func(node *ast.Node) bool {
		if node != nil {
			total += len(node.EagerJSDoc(sf))
		}
		return false
	})
	return total
}

func TestNoDeprecatedDoesNotParseUnrelatedJSDoc(t *testing.T) {
	t.Parallel()

	t.Run("full-lint-1000-documented-interface-fields", func(t *testing.T) {
		t.Parallel()
		var source strings.Builder
		source.WriteString("export interface DocumentedFields {\n")
		for i := range 1000 {
			fmt.Fprintf(&source, "  /** Documentation for field %d. */\n  f%d: string;\n", i, i)
		}
		source.WriteString("}\n")
		source.WriteString("const keys = Object.keys({});\n")
		source.WriteString("export const serialized = JSON.stringify(keys);\n")

		rootDir := fixtures.GetRootDir()
		virtualFiles := map[string]string{
			tspath.ResolvePath(rootDir.Dir, "main.ts"): source.String(),
		}
		fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("failed to create program: %v", err)
		}
		sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
		if sf == nil {
			t.Fatal("failed to resolve main.ts")
		}

		if before := countEagerJSDoc(sf); before != 0 {
			t.Fatalf("expected 0 JSDoc comments parsed before lint, got %d", before)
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
			t.Fatalf("PrepareLintPlan: %v", err)
		}

		diagCount := 0
		if _, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Report: func(rule.RuleDiagnostic) {
					diagCount++
				},
			},
		}); err != nil {
			t.Fatalf("RunLinter: %v", err)
		}
		if diagCount != 0 {
			t.Fatalf("expected 0 diagnostics, got %d", diagCount)
		}
		if after := countEagerJSDoc(sf); after != 0 {
			t.Fatalf("expected 0 JSDoc comments parsed after lint, got %d", after)
		}
	})

	t.Run("ensureIndexed-defers-jsdoc-parse-even-for-deprecated-candidates", func(t *testing.T) {
		t.Parallel()
		var source strings.Builder
		source.WriteString("/** @deprecated Use replacement instead. */\n")
		source.WriteString("export function unusedDeprecatedHelper(): void {}\n")
		source.WriteString("export interface DocumentedFields {\n")
		for i := range 200 {
			fmt.Fprintf(&source, "  /** Documentation for field %d. */\n  f%d: string;\n", i, i)
		}
		source.WriteString("}\n")

		rootDir := fixtures.GetRootDir()
		virtualFiles := map[string]string{
			tspath.ResolvePath(rootDir.Dir, "main.ts"): source.String(),
		}
		fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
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
		if dep, _ := state.lookup(sourceDeprecationVariable, "Object", 0, false); dep {
			t.Fatal("unexpected Object deprecation")
		}
		if dep, _ := state.lookup(sourceDeprecationVariable, "JSON", 0, false); dep {
			t.Fatal("unexpected JSON deprecation")
		}
		if !state.indexed || len(state.declsByName["unusedDeprecatedHelper"]) != 1 {
			t.Fatalf("expected unusedDeprecatedHelper candidate to be indexed without JSDoc parse (indexed=%v, len=%d)", state.indexed, len(state.declsByName["unusedDeprecatedHelper"]))
		}
		if afterIndex := countEagerJSDoc(sf); afterIndex != 0 {
			t.Fatalf("expected 0 JSDoc comments parsed after ensureIndexed, got %d", afterIndex)
		}
	})
}

func TestNoDeprecatedScannerMissedJSDocSeparators(t *testing.T) {
	t.Parallel()

	t.Run("cross-file-colon-after-deprecated-tag", func(t *testing.T) {
		t.Parallel()
		depCode := "// dep.ts\n/** @deprecated: Use current instead. */\nexport function legacy() {}\n"
		mainCode := "import { legacy } from './dep';\nlegacy();\n"
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.ts":  depCode,
			"main.ts": mainCode,
		}, "main.ts", nil)
		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic, got %d: %#v", len(diagnostics), diagnostics)
		}
		if got := mainCode[diagnostics[0].Range.Pos():diagnostics[0].Range.End()]; got != "legacy" {
			t.Fatalf("expected diagnostic on legacy call, got %q", got)
		}
		if diagnostics[0].Message.Id != "deprecatedWithReason" ||
			diagnostics[0].Message.Description != "`legacy` is deprecated. : Use current instead." {
			t.Fatalf("unexpected diagnostic message: %#v", diagnostics[0].Message)
		}
	})

	t.Run("cross-file-and-local-nbsp-and-variable-statement", func(t *testing.T) {
		t.Parallel()
		depCode := "// dep.ts\n" +
			"/** @deprecated\u00a0Use currentFn instead. */\n" +
			"export function legacyNbsp() {}\n" +
			"// exported variable statement\n" +
			"/** @deprecated: Use currentVal instead. */\n" +
			"export const legacyConst = 1;\n"
		mainCode := "import { legacyNbsp, legacyConst } from './dep';\n" +
			"/** @deprecated\u00a0Use localCurrent instead. */\n" +
			"function localNbsp() {}\n" +
			"legacyNbsp();\n" +
			"void legacyConst;\n" +
			"localNbsp();\n"
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.ts":  depCode,
			"main.ts": mainCode,
		}, "main.ts", nil)
		if len(diagnostics) != 3 {
			t.Fatalf("expected 3 diagnostics, got %d: %#v", len(diagnostics), diagnostics)
		}
		byTarget := make(map[string]rule.RuleMessage, len(diagnostics))
		for _, d := range diagnostics {
			byTarget[mainCode[d.Range.Pos():d.Range.End()]] = d.Message
		}
		if msg := byTarget["legacyNbsp"]; msg.Id != "deprecatedWithReason" || msg.Description != "`legacyNbsp` is deprecated. Use currentFn instead." {
			t.Fatalf("unexpected legacyNbsp message: %#v", msg)
		}
		if msg := byTarget["legacyConst"]; msg.Id != "deprecatedWithReason" || msg.Description != "`legacyConst` is deprecated. : Use currentVal instead." {
			t.Fatalf("unexpected legacyConst message: %#v", msg)
		}
		if msg := byTarget["localNbsp"]; msg.Id != "deprecatedWithReason" || msg.Description != "`localNbsp` is deprecated. Use localCurrent instead." {
			t.Fatalf("unexpected localNbsp message: %#v", msg)
		}
	})

	t.Run("indexed-fallback-preserves-colon-and-nbsp-without-eager-jsdoc-parse", func(t *testing.T) {
		t.Parallel()
		source := "/** @deprecated: Use nextColon instead. */\n" +
			"function fallbackColon(): void {}\n" +
			"interface LegacyShape {\n" +
			"  /** @deprecated\u00a0Use nextNbsp instead. */\n" +
			"  fallbackNbsp: string;\n" +
			"  /** Regular documentation comment. */\n" +
			"  regularProp: string;\n" +
			"}\n"

		rootDir := fixtures.GetRootDir()
		virtualFiles := map[string]string{
			tspath.ResolvePath(rootDir.Dir, "main.ts"): source,
		}
		fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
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
		_, _ = state.lookup(sourceDeprecationVariable, "Object", 0, false)
		_, _ = state.lookup(sourceDeprecationVariable, "JSON", 0, false)
		if !state.indexed {
			t.Fatal("expected state to be indexed after two distinct lookups")
		}
		if parsed := countEagerJSDoc(sf); parsed != 0 {
			t.Fatalf("expected 0 JSDoc comments parsed during indexing, got %d", parsed)
		}

		if dep, reason := state.lookup(sourceDeprecationFunction, "fallbackColon", 0, true); !dep || reason != ": Use nextColon instead." {
			t.Fatalf("unexpected fallbackColon lookup: (%v, %q)", dep, reason)
		}
		if dep, reason := state.lookup(sourceDeprecationStructuralProperty, "fallbackNbsp", 0, false); !dep || reason != "Use nextNbsp instead." {
			t.Fatalf("unexpected fallbackNbsp lookup: (%v, %q)", dep, reason)
		}
	})
}

func TestNoDeprecatedCommonNameGlobalLocationExercisesFirstLookup(t *testing.T) {
	t.Parallel()

	const source = "export const records = [{ location: 'loc-0' }, { location: 'loc-1' }];\nexport const currentHref = location.href;\n"
	rootDir := fixtures.GetRootDir()
	virtualFiles := map[string]string{
		tspath.ResolvePath(rootDir.Dir, "main.ts"): source,
	}
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("failed to create program: %v", err)
	}
	sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
	if sf == nil {
		t.Fatal("failed to resolve main.ts")
	}
	tc, release := compilerProgram.GetTypeCheckerForFile(t.Context(), sf)
	defer release()

	ctx := rule.RuleContext{
		SourceFile:  sf,
		TypeChecker: tc,
	}
	state := newSourceDeprecationState(tc, sf)

	var globalLocationIdent *ast.Node
	walkAst(sf.AsNode(), func(node *ast.Node) bool {
		if node != nil && node.Kind == ast.KindPropertyAccessExpression {
			access := node.AsPropertyAccessExpression()
			if access != nil && access.Expression != nil && access.Expression.Kind == ast.KindIdentifier && access.Expression.Text() == "location" {
				globalLocationIdent = access.Expression
				return true
			}
		}
		return false
	})
	if globalLocationIdent == nil {
		t.Fatal("failed to find location.href receiver identifier")
	}
	if hasResolvedNonDeprecatedTarget(ctx, globalLocationIdent, state) {
		t.Fatal("expected DOM global location not to short-circuit as a local declaration")
	}
	if !shouldUseDeprecatedVariableSourceFallback(globalLocationIdent) {
		t.Fatal("expected location.href receiver to exercise variable source fallback")
	}
}

func buildInterfaceHeaderCatalogSource(headerComment string, fieldCount int) string {
	var src strings.Builder
	src.WriteString(headerComment)
	src.WriteString("\nexport interface Catalog {\n")
	for i := range fieldCount {
		fmt.Fprintf(&src, "  field%d: string;\n", i)
	}
	src.WriteString("}\nconst keys = Object.keys({});\nexport const serialized = JSON.stringify(keys);\n")
	return src.String()
}

func TestSourceDeprecationIndexInterfaceHeaderScansAndEntries(t *testing.T) {
	t.Parallel()

	t.Run("interface-header-scanned-once-as-field-count-grows", func(t *testing.T) {
		t.Parallel()
		header := "/** " + strings.Repeat("Usage examples. ", 256) + "*/"
		for _, fieldCount := range []int{1, 10, 1000} {
			rootDir := fixtures.GetRootDir()
			virtualFiles := map[string]string{
				tspath.ResolvePath(rootDir.Dir, "main.ts"): buildInterfaceHeaderCatalogSource(header, fieldCount),
			}
			fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
			host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
			compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
			if err != nil {
				t.Fatalf("fieldCount=%d: failed to create program: %v", fieldCount, err)
			}
			sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
			if sf == nil {
				t.Fatalf("fieldCount=%d: failed to resolve main.ts", fieldCount)
			}
			tc, release := compilerProgram.GetTypeCheckerForFile(t.Context(), sf)
			state := newSourceDeprecationState(tc, sf)
			scans := 0
			state.ensureIndexedWithObserver(func(_ *ast.Node) {
				scans++
			})
			release()

			if scans != 1 {
				t.Fatalf("fieldCount=%d: expected interface JSDoc header to be scanned once, got %d scans", fieldCount, scans)
			}
			if len(state.declsByName) != 0 {
				t.Fatalf("fieldCount=%d: expected 0 indexed names for non-deprecated header, got %d", fieldCount, len(state.declsByName))
			}
			if parsed := countEagerJSDoc(sf); parsed != 0 {
				t.Fatalf("fieldCount=%d: expected 0 JSDoc comments parsed, got %d", fieldCount, parsed)
			}
		}
	})

	t.Run("deprecated-interface-header-indexes-only-interface-name", func(t *testing.T) {
		t.Parallel()
		for _, header := range []string{
			"/** @deprecated Use NextCatalog. */",
			"/** @deprecated: Use NextCatalog. */",
		} {
			rootDir := fixtures.GetRootDir()
			virtualFiles := map[string]string{
				tspath.ResolvePath(rootDir.Dir, "main.ts"): buildInterfaceHeaderCatalogSource(header, 1000),
			}
			fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
			host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
			compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
			if err != nil {
				t.Fatalf("header=%q: failed to create program: %v", header, err)
			}
			sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
			if sf == nil {
				t.Fatalf("header=%q: failed to resolve main.ts", header)
			}
			tc, release := compilerProgram.GetTypeCheckerForFile(t.Context(), sf)
			state := newSourceDeprecationState(tc, sf)
			scans := 0
			state.ensureIndexedWithObserver(func(_ *ast.Node) {
				scans++
			})
			release()

			if scans > 1 {
				t.Fatalf("header=%q: expected at most 1 trivia scan, got %d", header, scans)
			}
			if len(state.declsByName) != 1 || len(state.declsByName["Catalog"]) != 1 {
				t.Fatalf("header=%q: expected only Catalog to be indexed (1 entry), got %d entries (Catalog=%d)", header, len(state.declsByName), len(state.declsByName["Catalog"]))
			}
		}
	})

	t.Run("multi-declarator-variable-statement-scans-header-once", func(t *testing.T) {
		t.Parallel()
		const source = "/** @deprecated: Use nextVal instead. */\nexport const oldVal = 1, secondVal = 2, thirdVal = 3;\n"
		rootDir := fixtures.GetRootDir()
		virtualFiles := map[string]string{
			tspath.ResolvePath(rootDir.Dir, "main.ts"): source,
		}
		fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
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
		scans := 0
		state.ensureIndexedWithObserver(func(_ *ast.Node) {
			scans++
		})
		if scans != 1 {
			t.Fatalf("expected 1 trivia scan on VariableStatement, got %d", scans)
		}
		if len(state.declsByName) != 1 || len(state.declsByName["oldVal"]) != 1 {
			t.Fatalf("expected only oldVal to be indexed, got %#v", state.declsByName)
		}
	})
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

func TestNoDeprecatedImportPhaseMetaProperty(t *testing.T) {
	t.Parallel()

	t.Run("phase and meta properties do not crash or false-positive", func(t *testing.T) {
		t.Parallel()
		const code = `
/** @deprecated */
const defer = 1;
/** @deprecated */
const source = 1;
/** @deprecated */
const meta = 1;
/** @deprecated */
const target = 1;

void import.defer('./missing');
void import.source('./missing');
void import.meta.url;
void new.target;
export {};
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"phase.ts": code,
		}, "phase.ts", nil)
		if len(diagnostics) != 0 {
			t.Fatalf("expected 0 diagnostics for meta-properties, got %d: %#v", len(diagnostics), diagnostics)
		}
	})

	t.Run("deprecated arguments inside phase imports still report", func(t *testing.T) {
		t.Parallel()
		const code = `
/** @deprecated */
const x = './a';

void import.defer(x);
void import.source(x);
export {};
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"phase_args.ts": code,
		}, "phase_args.ts", nil)
		if len(diagnostics) != 2 {
			t.Fatalf("expected 2 diagnostics for deprecated arguments inside phase imports, got %d: %#v", len(diagnostics), diagnostics)
		}
		for i, d := range diagnostics {
			if got := code[d.Range.Pos():d.Range.End()]; got != "x" {
				t.Fatalf("diagnostic %d range = %q, want %q", i, got, "x")
			}
		}
	})

	t.Run("new.target inside deprecated function still reports", func(t *testing.T) {
		t.Parallel()
		const code = `
/** @deprecated */
function deprecatedCtor() {
  void new.target;
}
export {};
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"new_target.ts": code,
		}, "new_target.ts", nil)
		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic for new.target in deprecated function, got %d: %#v", len(diagnostics), diagnostics)
		}
		if got := code[diagnostics[0].Range.Pos():diagnostics[0].Range.End()]; got != "target" {
			t.Fatalf("diagnostic range = %q, want %q", got, "target")
		}
	})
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
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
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

	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer:       rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}},
	}); err != nil {
		b.Fatalf("warmup RunLinter: %v", err)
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

func benchmarkNoDeprecatedSingleFile(b *testing.B, source string, wantDiagnostics int) {
	b.Helper()
	rootDir := fixtures.GetRootDir()
	virtualFiles := map[string]string{
		tspath.ResolvePath(rootDir.Dir, "main.ts"): source,
	}
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		b.Fatalf("failed to create program: %v", err)
	}
	sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
	if sf == nil {
		b.Fatal("failed to resolve main.ts")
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

	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer:       rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}},
	}); err != nil {
		b.Fatalf("warmup RunLinter: %v", err)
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
		if count != wantDiagnostics {
			b.Fatalf("expected %d diagnostics, got %d", wantDiagnostics, count)
		}
	}
}

func BenchmarkNoDeprecatedCatalog(b *testing.B) {
	var catalog strings.Builder
	catalog.WriteString("export const catalog = {\n")
	for i := range 2000 {
		fmt.Fprintf(&catalog, "  sku%d: %d,\n", i, i)
	}
	catalog.WriteString("};\nexport const snapshot = JSON.stringify(catalog);\n")
	benchmarkNoDeprecatedSingleFile(b, catalog.String(), 0)
}

func BenchmarkNoDeprecatedCatalogMultipleFallbacks(b *testing.B) {
	var catalog strings.Builder
	catalog.WriteString("/** @deprecated Use currentHelper instead. */\nfunction legacyHelper(): number { return 1; }\n")
	catalog.WriteString("export const catalog = {\n")
	for i := range 2000 {
		fmt.Fprintf(&catalog, "  sku%d: %d,\n", i, i)
	}
	catalog.WriteString("};\n")
	catalog.WriteString("export const snapshot = JSON.stringify(catalog);\n")
	catalog.WriteString("export const keys = Object.keys(catalog);\n")
	catalog.WriteString("export const maxKeyCount = Math.max(keys.length, legacyHelper());\n")
	benchmarkNoDeprecatedSingleFile(b, catalog.String(), 1)
}

func BenchmarkNoDeprecatedOneOffCalls(b *testing.B) {
	var source strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&source, "function f%d() {} f%d();\n", i, i)
	}
	benchmarkNoDeprecatedSingleFile(b, source.String(), 0)
}

func BenchmarkNoDeprecatedDocumentedInterfaceFields(b *testing.B) {
	var source strings.Builder
	source.WriteString("export interface DocumentedFields {\n")
	for i := range 1000 {
		fmt.Fprintf(&source, "  /** Documentation for field %d. */\n  f%d: string;\n", i, i)
	}
	source.WriteString("}\n")
	source.WriteString("const keys = Object.keys({});\n")
	source.WriteString("export const serialized = JSON.stringify(keys);\n")
	benchmarkNoDeprecatedSingleFile(b, source.String(), 0)
}

func BenchmarkNoDeprecatedCommonNameRecords(b *testing.B) {
	var source strings.Builder
	source.WriteString("export const records = [\n")
	for i := range 2000 {
		fmt.Fprintf(&source, "  { location: 'loc-%d' },\n", i)
	}
	source.WriteString("];\n")
	source.WriteString("export const currentHref = location.href;\n")
	benchmarkNoDeprecatedSingleFile(b, source.String(), 0)
}

func BenchmarkNoDeprecatedInterfaceHeader(b *testing.B) {
	prose4K := strings.Repeat("Usage examples. ", 256)
	for _, tc := range []struct {
		name   string
		header string
	}{
		{"Plain4K", "/*  " + prose4K + "*/"},
		{"JSDoc4K", "/** " + prose4K + "*/"},
		{"DeprecatedInterface", "/** @deprecated Use NextCatalog. */"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			benchmarkNoDeprecatedSingleFile(b, buildInterfaceHeaderCatalogSource(tc.header, 1000), 0)
		})
	}
}
