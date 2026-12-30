package no_deprecated

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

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
	if !state.indexed {
		t.Fatal("expected first non-empty lookup to build single-pass file index")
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

					// Verify indexed lookup path and cache hit path on shared state.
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
	if state.indexed || state.declsByName != nil || state.sourceDeprecationCache != nil || state.deprecatedDecls != nil {
		t.Fatal("expected file without @deprecated text to skip indexing and leave caches nil")
	}

	// When the file mentions "@deprecated" in non-JSDoc text (e.g. a string literal),
	// the first lookup builds the single-pass index once, yet still leaves all
	// negative caches nil.
	codeWithMention := code + "export const note = '@deprecated';\n"
	virtualFilesWithMention := map[string]string{
		tspath.ResolvePath(rootDir.Dir, "main.ts"): codeWithMention,
	}
	fsMention := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFilesWithMention)
	hostMention := hostfs.CreateCompilerHost(rootDir.Dir, fsMention)
	programMention, err := hostfs.CreateProgram(true, fsMention, rootDir.Dir, "tsconfig.json", hostMention)
	if err != nil {
		t.Fatalf("failed to create mention program: %v", err)
	}
	sfMention := programMention.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
	tcMention, releaseMention := programMention.GetTypeCheckerForFile(t.Context(), sfMention)
	defer releaseMention()

	stateMention := newSourceDeprecationState(tcMention, sfMention)
	if !stateMention.hasDeprecatedText {
		t.Fatal("expected file containing '@deprecated' literal to pass pre-check")
	}
	if stateMention.mayHaveSourceDeprecation("JSON") {
		t.Fatal("unexpected JSON deprecation candidate")
	}
	if !stateMention.indexed || stateMention.declsByName != nil || stateMention.sourceDeprecationCache != nil || stateMention.deprecatedDecls != nil {
		t.Fatal("expected file without @deprecated tags to leave declsByName, sourceDeprecationCache, and deprecatedDecls nil after indexing")
	}
	if dep, reason := stateMention.lookup(sourceDeprecationVariable, "Object", 0, false); dep || reason != "" {
		t.Fatalf("unexpected Object deprecation: (%v, %q)", dep, reason)
	}
	if stateMention.declsByName != nil || stateMention.sourceDeprecationCache != nil || stateMention.deprecatedDecls != nil {
		t.Fatal("expected subsequent lookup on empty index to keep all negative caches nil")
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

	t.Run("interface-header-skipped-without-deprecated-text", func(t *testing.T) {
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

			if scans != 0 {
				t.Fatalf("fieldCount=%d: expected 0 trivia scans without @deprecated text, got %d scans", fieldCount, scans)
			}
			if len(state.declsByName) != 0 {
				t.Fatalf("fieldCount=%d: expected 0 indexed names for non-deprecated header, got %d", fieldCount, len(state.declsByName))
			}
			if parsed := countEagerJSDoc(sf); parsed != 0 {
				t.Fatalf("fieldCount=%d: expected 0 JSDoc comments parsed, got %d", fieldCount, parsed)
			}
		}
	})

	t.Run("interface-header-scanned-once-as-field-count-grows", func(t *testing.T) {
		t.Parallel()
		header := "/** " + strings.Repeat("Usage examples. ", 256) + "*/"
		for _, fieldCount := range []int{1, 10, 1000} {
			rootDir := fixtures.GetRootDir()
			// Include an unrelated "@deprecated" string literal so the file passes
			// hasDeprecatedText and exercises the single-pass AST index walk.
			src := buildInterfaceHeaderCatalogSource(header, fieldCount) + "export const marker = '@deprecated';\n"
			virtualFiles := map[string]string{
				tspath.ResolvePath(rootDir.Dir, "main.ts"): src,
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

func TestNoDeprecatedHasDeprecatedTextAndUnifiedPropertyAccess(t *testing.T) {
	t.Parallel()

	t.Run("cross-file-deprecated-symbols-in-file-with-zero-local-deprecated-text", func(t *testing.T) {
		t.Parallel()
		const depCode = `
/** @deprecated Use modernFn instead. */
export function legacyFn(): number { return 1; }

/** @deprecated Use modernVal instead. */
export const legacyVal = 42;

export class LegacyBox {
  /** @deprecated Use modernProp instead. */
  oldProp = 'x';

  /** @deprecated Use modernMethod instead. */
  oldMethod(): void {}

  /** @deprecated Pass a number instead. */
  overloaded(x: string): void;
  overloaded(x: number): void;
  overloaded(_x: string | number): void {}

  /** @deprecated Use newCallable instead. */
  legacyAnyCallable: any = () => {};
}

export interface LegacyShape {
  /** @deprecated Use nextField instead. */
  legacyField: string;
}

export interface CompProps {
  /** @deprecated Use newAttr instead. */
  oldAttr?: number;
}
`
		const globalsDts = `
/** @deprecated Use modernGlobal instead. */
declare function ambientLegacyGlobal(): void;
`
		const mainCode = `
declare namespace JSX {
  interface Element {}
}
import { legacyFn, legacyVal, LegacyBox, LegacyShape, CompProps } from './dep';
declare function Comp(props: CompProps): JSX.Element;

const box = new LegacyBox();
declare const shape: LegacyShape;

export function run(): JSX.Element {
  legacyFn();
  void legacyVal;
  void box.oldProp;
  box.oldMethod();
  box.overloaded('str');
  box.overloaded(123);
  box.legacyAnyCallable();
  void shape.legacyField;
  void shape['legacyField'];
  ambientLegacyGlobal();
  return <Comp oldAttr={1} />;
}
`
		if hasDeprecatedText(mainCode) {
			t.Fatal("test fixture mainCode must not contain any @deprecated text")
		}

		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.ts":       depCode,
			"globals.d.ts": globalsDts,
			"main.tsx":     mainCode,
		}, "main.tsx", nil)

		gotTargets := map[string]int{}
		gotReasons := map[string]string{}
		for _, d := range diagnostics {
			target := mainCode[d.Range.Pos():d.Range.End()]
			gotTargets[target]++
			gotReasons[target] = d.Message.Description
		}

		wantCounts := map[string]int{
			"legacyFn":            1,
			"legacyVal":           1,
			"oldProp":             1,
			"oldMethod":           1,
			"overloaded":          1, // string overload only; number overload must not report
			"legacyAnyCallable":   1,
			"legacyField":         1,
			"'legacyField'":       1,
			"ambientLegacyGlobal": 1,
			"oldAttr":             1,
		}
		if len(diagnostics) != len(wantCounts) {
			t.Fatalf("expected %d diagnostics, got %d: %#v (targets=%#v)", len(wantCounts), len(diagnostics), diagnostics, gotTargets)
		}
		for target, wantCount := range wantCounts {
			if gotTargets[target] != wantCount {
				t.Errorf("target %q count = %d, want %d (all=%#v)", target, gotTargets[target], wantCount, gotTargets)
			}
		}
		if gotReasons["oldProp"] != "`oldProp` is deprecated. Use modernProp instead." {
			t.Errorf("unexpected oldProp message: %q", gotReasons["oldProp"])
		}
		if gotReasons["legacyAnyCallable"] != "`legacyAnyCallable` is deprecated. Use newCallable instead." {
			t.Errorf("unexpected legacyAnyCallable message: %q", gotReasons["legacyAnyCallable"])
		}
		if gotReasons["ambientLegacyGlobal"] != "`ambientLegacyGlobal` is deprecated. Use modernGlobal instead." {
			t.Errorf("unexpected ambientLegacyGlobal message: %q", gotReasons["ambientLegacyGlobal"])
		}
	})

	t.Run("escaped-unicode-jsdoc-deprecated-tag", func(t *testing.T) {
		t.Parallel()
		if hasDeprecatedText(`const plain = "\u0064";`) {
			t.Fatal("plain string literal with \\u must not trigger hasDeprecatedText")
		}
		// cspell:disable
		const code = `
/** @d\u0065precated Use nextEscapedFn instead. */
function escapedFn(): void {}

/** @depre\u0063ated Use nextEscapedVal instead. */
const escapedVal = 1;

interface EscapedHolder {
  /** @deprecate\u{64} Use nextEscapedProp instead. */
  escapedProp: string;
}
declare const holder: EscapedHolder;

escapedFn();
void escapedVal;
void holder.escapedProp;
`
		// cspell:enable
		if strings.Contains(code, "@deprecated") {
			t.Fatal("test fixture must not contain literal @deprecated")
		}
		if !hasDeprecatedText(code) {
			t.Fatal("expected escaped \\u JSDoc @deprecated tag to pass hasDeprecatedText")
		}
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"escaped.ts": code,
		}, "escaped.ts", nil)
		if len(diagnostics) != 3 {
			t.Fatalf("expected 3 diagnostics for unicode-escaped @deprecated tags, got %d: %#v", len(diagnostics), diagnostics)
		}
		byTarget := map[string]rule.RuleMessage{}
		for _, d := range diagnostics {
			byTarget[code[d.Range.Pos():d.Range.End()]] = d.Message
		}
		if msg := byTarget["escapedFn"]; msg.Id != "deprecatedWithReason" || msg.Description != "`escapedFn` is deprecated. Use nextEscapedFn instead." {
			t.Errorf("unexpected escapedFn message: %#v", msg)
		}
		if msg := byTarget["escapedVal"]; msg.Id != "deprecatedWithReason" || msg.Description != "`escapedVal` is deprecated. Use nextEscapedVal instead." {
			t.Errorf("unexpected escapedVal message: %#v", msg)
		}
		if msg := byTarget["escapedProp"]; msg.Id != "deprecatedWithReason" || msg.Description != "`escapedProp` is deprecated. Use nextEscapedProp instead." {
			t.Errorf("unexpected escapedProp message: %#v", msg)
		}

		// Also verify sourceDeprecationState indexing discovers the escaped JSDoc tags.
		rootDir := fixtures.GetRootDir()
		virtualFiles := map[string]string{
			tspath.ResolvePath(rootDir.Dir, "escaped.ts"): code,
		}
		fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "escaped.ts")))
		tc, release := compilerProgram.GetTypeCheckerForFile(t.Context(), sf)
		defer release()

		state := newSourceDeprecationState(tc, sf)
		_, _ = state.lookup(sourceDeprecationVariable, "Object", 0, false)
		_, _ = state.lookup(sourceDeprecationVariable, "JSON", 0, false)
		if dep, reason := state.lookup(sourceDeprecationFunction, "escapedFn", 0, true); !dep || reason != "Use nextEscapedFn instead." {
			t.Errorf("indexed escapedFn lookup = (%v, %q), want (true, %q)", dep, reason, "Use nextEscapedFn instead.")
		}
		if dep, reason := state.lookup(sourceDeprecationStructuralProperty, "escapedProp", 0, false); !dep || reason != "Use nextEscapedProp instead." {
			t.Errorf("indexed escapedProp lookup = (%v, %q), want (true, %q)", dep, reason, "Use nextEscapedProp instead.")
		}
	})

	t.Run("private-identifier-and-symbol-fallback-in-property-access", func(t *testing.T) {
		t.Parallel()
		const code = `
interface UnrelatedDeprecated {
  /** @deprecated Unrelated public property. */
  clean: number;
}

class SecretBox {
  /** @deprecated Use #newSecret instead. */
  #oldSecret = 1;

  #clean = 2;

  /** @deprecated Use #newMethod instead. */
  #oldMethod(): void {}

  /** @deprecated Pass a number. */
  #overloaded(x: string): void;
  #overloaded(x: number): void;
  #overloaded(_x: string | number): void {}

  /** @deprecated Use newAnyFn instead. */
  #oldAnyFn: any = () => {};

  run() {
    void this.#oldSecret;
    void this.#clean;
    this.#oldMethod();
    this.#overloaded('a');
    this.#overloaded(1);
    this.#oldAnyFn();
  }
}

export const box = new SecretBox();
export type Keep = UnrelatedDeprecated;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"priv.ts": code,
		}, "priv.ts", nil)

		gotCounts := map[string]int{}
		gotMessages := map[string]string{}
		for _, d := range diagnostics {
			target := code[d.Range.Pos():d.Range.End()]
			gotCounts[target]++
			gotMessages[target] = d.Message.Description
		}
		if len(diagnostics) != 4 {
			t.Fatalf("expected 4 diagnostics, got %d: %#v (counts=%#v)", len(diagnostics), diagnostics, gotCounts)
		}
		if gotCounts["#oldSecret"] != 1 || gotMessages["#oldSecret"] != "`#oldSecret` is deprecated. Use #newSecret instead." {
			t.Errorf("unexpected #oldSecret diagnostic: count=%d msg=%q", gotCounts["#oldSecret"], gotMessages["#oldSecret"])
		}
		if gotCounts["#oldMethod"] != 1 || gotMessages["#oldMethod"] != "`#oldMethod` is deprecated. Use #newMethod instead." {
			t.Errorf("unexpected #oldMethod diagnostic: count=%d msg=%q", gotCounts["#oldMethod"], gotMessages["#oldMethod"])
		}
		if gotCounts["#overloaded"] != 1 || gotMessages["#overloaded"] != "`#overloaded` is deprecated. Pass a number." {
			t.Errorf("unexpected #overloaded diagnostic: count=%d msg=%q", gotCounts["#overloaded"], gotMessages["#overloaded"])
		}
		if gotCounts["#oldAnyFn"] != 1 || gotMessages["#oldAnyFn"] != "`#oldAnyFn` is deprecated. Use newAnyFn instead." {
			t.Errorf("unexpected #oldAnyFn diagnostic: count=%d msg=%q", gotCounts["#oldAnyFn"], gotMessages["#oldAnyFn"])
		}
		if gotCounts["#clean"] != 0 {
			t.Errorf("non-deprecated #clean must not false-positive from unrelated public property")
		}
	})
}

func TestNoDeprecatedIndexSignatureResolution(t *testing.T) {
	t.Parallel()

	t.Run("escaped-jsdoc-and-record-dictionary-keys", func(t *testing.T) {
		t.Parallel()
		// cspell:disable
		const code = `
interface Legacy {
  /** @d\u0065precated Use fresh instead. */
  old: string;
}
declare const record: Record<string, string>;
declare const legacy: Legacy;
record.old;
record['old'];
legacy.old;
`
		// cspell:enable
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)
		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic (only legacy.old), got %d: %#v", len(diagnostics), diagnostics)
		}
		legacyOffset := strings.Index(code, "legacy.old;")
		wantStart := legacyOffset + len("legacy.")
		wantEnd := wantStart + len("old")
		if diagnostics[0].Range.Pos() != wantStart || diagnostics[0].Range.End() != wantEnd {
			t.Fatalf("diagnostic range = [%d, %d) (%q), want [%d, %d) on legacy.old",
				diagnostics[0].Range.Pos(), diagnostics[0].Range.End(),
				code[diagnostics[0].Range.Pos():diagnostics[0].Range.End()],
				wantStart, wantEnd)
		}
		if diagnostics[0].Message.Description != "`old` is deprecated. Use fresh instead." {
			t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
		}
	})

	t.Run("plain-jsdoc-and-non-deprecated-index-signatures", func(t *testing.T) {
		t.Parallel()
		const code = `
interface Legacy {
  /** @deprecated Use fresh instead. */
  old: string;
  /** @deprecated Use newZero instead. */
  0: string;
  /** @deprecated Use newCall instead. */
  oldCall(): void;
}
declare const record: Record<string, string>;
declare const nullableRecord: Record<string, string> | undefined;
declare const intersected: { tag: number } & Record<string, string>;
declare const unionRecord: Record<string, string> | Record<string, number>;
declare const fnRecord: Record<string, () => void>;
declare const list: string[];
declare const prefixed: { [k: ` + "`pre_${string}`" + `]: string };
declare const legacy: Legacy;

record.old;
record['old'];
nullableRecord?.old;
nullableRecord?.['old'];
intersected.old;
intersected['old'];
unionRecord.old;
unionRecord['old'];
fnRecord.oldCall();
const { old } = record;
void old;
list[0];
list['0'];
prefixed.pre_old;
prefixed['pre_old'];
legacy.old;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)
		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic (only legacy.old), got %d: %#v", len(diagnostics), diagnostics)
		}
		legacyOffset := strings.Index(code, "legacy.old;")
		wantStart := legacyOffset + len("legacy.")
		wantEnd := wantStart + len("old")
		if diagnostics[0].Range.Pos() != wantStart || diagnostics[0].Range.End() != wantEnd {
			t.Fatalf("diagnostic range = [%d, %d), want [%d, %d) on legacy.old",
				diagnostics[0].Range.Pos(), diagnostics[0].Range.End(), wantStart, wantEnd)
		}
	})

	t.Run("deprecated-index-signature-matches-upstream-and-ignores-rest", func(t *testing.T) {
		t.Parallel()
		const code = `
interface UnrelatedLegacy {
  /** @deprecated Use unrelatedFresh instead. */
  foo: string;
}
interface Dict {
  fresh: string;
  /** @deprecated Use other instead. */
  [key: string]: string;
}
interface DictNoReason {
  /** @deprecated */
  [key: string]: string;
}
declare const dict: Dict;
declare const dictNoReason: DictNoReason;
declare const union: Dict | Record<string, string>;
declare const intersection: Dict & Record<string, string>;
declare const cleanDict: { [key: string]: string };

cleanDict.foo;
cleanDict['foo'];
dict.fresh;
dict['fresh'];

dict.foo;
dict['foo'];
const { foo, ...rest } = dict;
void foo;
void rest;
union.foo;
intersection.foo;
dictNoReason.foo;
export type Keep = UnrelatedLegacy;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)

		type diagExpect struct {
			snippet string
			desc    string
		}
		want := []diagExpect{
			{snippet: "dict.foo;", desc: "`foo` is deprecated. Use other instead."},
			{snippet: "dictNoReason.foo;", desc: "`foo` is deprecated."},
		}
		if len(diagnostics) != len(want) {
			t.Fatalf("expected %d diagnostics (dict.foo and dictNoReason.foo only), got %d: %#v", len(want), len(diagnostics), diagnostics)
		}
		byLine := make(map[string]string, len(diagnostics))
		for _, d := range diagnostics {
			pos := d.Range.Pos()
			lineStart := strings.LastIndex(code[:pos], "\n") + 1
			lineEndRel := strings.Index(code[pos:], "\n")
			lineEnd := len(code)
			if lineEndRel >= 0 {
				lineEnd = pos + lineEndRel
			}
			line := strings.TrimSpace(code[lineStart:lineEnd])
			byLine[line] = d.Message.Description
		}
		for _, w := range want {
			got, ok := byLine[w.snippet]
			if !ok {
				t.Errorf("missing expected diagnostic on %q (got lines: %#v)", w.snippet, byLine)
				continue
			}
			if got != w.desc {
				t.Errorf("diagnostic on %q = %q, want %q", w.snippet, got, w.desc)
			}
		}
	})

	t.Run("optional-bracket-access-on-nullable-imported-type-matches-upstream", func(t *testing.T) {
		t.Parallel()
		const depCode = `
export interface Old {
  /** @deprecated Use other instead. */
  foo: string;
}
`
		const mainCode = `
import { Old } from './dep';
declare const obj: Old | undefined;
obj?.foo;
obj?.['foo'];
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.ts":  depCode,
			"main.ts": mainCode,
		}, "main.ts", nil)
		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic (only obj?.foo), got %d: %#v", len(diagnostics), diagnostics)
		}
		fooOffset := strings.Index(mainCode, "obj?.foo;")
		wantStart := fooOffset + len("obj?.")
		wantEnd := wantStart + len("foo")
		if diagnostics[0].Range.Pos() != wantStart || diagnostics[0].Range.End() != wantEnd {
			t.Fatalf("diagnostic range = [%d, %d), want [%d, %d) on obj?.foo",
				diagnostics[0].Range.Pos(), diagnostics[0].Range.End(), wantStart, wantEnd)
		}
		if diagnostics[0].Message.Description != "`foo` is deprecated. Use other instead." {
			t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
		}
	})

	t.Run("any-and-unknown-receivers-do-not-inherit-unrelated-class-deprecation", func(t *testing.T) {
		t.Parallel()
		// cspell:disable
		const code = `
class Legacy {
  /** @d\u0065precated Use fresh instead. */
  old() {}
  /** @deprecated Use freshProp instead. */
  oldProp = 1;
}
declare const payload: any;
declare const unk: unknown;
payload.old();
payload.oldProp;
(unk as any).old();
new Legacy().old();
`
		// cspell:enable
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)
		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic (only new Legacy().old()), got %d: %#v", len(diagnostics), diagnostics)
		}
		legacyOffset := strings.Index(code, "new Legacy().old();")
		wantStart := legacyOffset + len("new Legacy().")
		wantEnd := wantStart + len("old")
		if diagnostics[0].Range.Pos() != wantStart || diagnostics[0].Range.End() != wantEnd {
			t.Fatalf("diagnostic range = [%d, %d), want [%d, %d) on new Legacy().old()",
				diagnostics[0].Range.Pos(), diagnostics[0].Range.End(), wantStart, wantEnd)
		}
		if diagnostics[0].Message.Description != "`old` is deprecated. Use fresh instead." {
			t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
		}
	})

	t.Run("renamed-and-rest-destructuring-on-record-and-deprecated-props", func(t *testing.T) {
		t.Parallel()
		const code = `
interface UnrelatedLegacy {
  /** @deprecated Use unrelatedFresh instead. */
  old: string;
  /** @deprecated Use unrelatedRest instead. */
  rest: string;
}
declare const record: Record<string, string>;
declare const legacy: UnrelatedLegacy;

{
  const { old } = record;
  const { old: local, ...rest } = record;
  void old;
  void local;
  void rest;
}
{
  const { old: localLegacy, ...rest } = legacy;
  void localLegacy;
  void rest;
}
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)
		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic (only old in legacy destructuring), got %d: %#v", len(diagnostics), diagnostics)
		}
		legacyOffset := strings.Index(code, "const { old: localLegacy, ...rest } = legacy;")
		wantStart := legacyOffset + len("const { ")
		wantEnd := wantStart + len("old")
		if diagnostics[0].Range.Pos() != wantStart || diagnostics[0].Range.End() != wantEnd {
			t.Fatalf("diagnostic range = [%d, %d), want [%d, %d) on old in legacy destructuring",
				diagnostics[0].Range.Pos(), diagnostics[0].Range.End(), wantStart, wantEnd)
		}
		if diagnostics[0].Message.Description != "`old` is deprecated. Use unrelatedFresh instead." {
			t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
		}
	})

	t.Run("rest-binding-usages-shadowing-outer-deprecated-variable", func(t *testing.T) {
		t.Parallel()
		const code = `
/** @deprecated Use freshRestVar instead. */
const rest = 'outer';
declare const record: Record<string, string>;
{
  const { old, ...rest } = record;
  void old;
  void rest;
}
{
  const [first, ...rest] = ['a', 'b'];
  void first;
  void rest;
}
void rest;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)
		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic (only outer void rest;), got %d: %#v", len(diagnostics), diagnostics)
		}
		outerOffset := strings.LastIndex(code, "void rest;")
		wantStart := outerOffset + len("void ")
		wantEnd := wantStart + len("rest")
		if diagnostics[0].Range.Pos() != wantStart || diagnostics[0].Range.End() != wantEnd {
			t.Fatalf("diagnostic range = [%d, %d), want [%d, %d) on outer void rest;",
				diagnostics[0].Range.Pos(), diagnostics[0].Range.End(), wantStart, wantEnd)
		}
		if diagnostics[0].Message.Description != "`rest` is deprecated. Use freshRestVar instead." {
			t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
		}
	})

	t.Run("contextual-callback-and-any-destructuring-with-escaped-jsdoc", func(t *testing.T) {
		t.Parallel()
		// cspell:disable
		const code = `
interface Legacy {
  /** @d\u0065precated Use fresh instead. */
  old: string;
}
declare const rows: Record<string, string>[];
declare const nestedRows: { a: Record<string, string> }[];
declare const payload: any;
rows.forEach(({ old }) => console.log(old));
rows.forEach(({ old: local }) => console.log(local));
nestedRows.forEach(({ a: { old } }) => console.log(old));
const { old: local } = payload;
const { a: { old: nestedAny } } = payload;
void local;
void nestedAny;
declare const legacy: Legacy;
legacy.old;
`
		// cspell:enable
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)
		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic (only legacy.old), got %d: %#v", len(diagnostics), diagnostics)
		}
		legacyOffset := strings.Index(code, "legacy.old;")
		wantStart := legacyOffset + len("legacy.")
		wantEnd := wantStart + len("old")
		if diagnostics[0].Range.Pos() != wantStart || diagnostics[0].Range.End() != wantEnd {
			t.Fatalf("diagnostic range = [%d, %d), want [%d, %d) on legacy.old",
				diagnostics[0].Range.Pos(), diagnostics[0].Range.End(), wantStart, wantEnd)
		}
		if diagnostics[0].Message.Description != "`old` is deprecated. Use fresh instead." {
			t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
		}

		// Positive control: contextual callback and direct destructuring on Legacy MUST report all 3.
		// cspell:disable
		const controlCode = `
interface Legacy {
  /** @d\u0065precated Use fresh instead. */
  old: string;
}
declare const legacyRows: Legacy[];
declare const legacy: Legacy;
legacyRows.forEach(({ old }) => console.log(old));
const { old: local } = legacy;
void local;
legacy.old;
`
		// cspell:enable
		controlDiagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"control.ts": controlCode,
		}, "control.ts", nil)
		if len(controlDiagnostics) != 3 {
			t.Fatalf("expected 3 diagnostics in positive control, got %d: %#v", len(controlDiagnostics), controlDiagnostics)
		}
		for i, d := range controlDiagnostics {
			if got := controlCode[d.Range.Pos():d.Range.End()]; got != "old" {
				t.Errorf("control diagnostic %d range = %q, want %q", i, got, "old")
			}
			if d.Message.Description != "`old` is deprecated. Use fresh instead." {
				t.Errorf("control diagnostic %d message = %q, want Use fresh instead.", i, d.Message.Description)
			}
		}
	})

	t.Run("nullable-reasonless-deprecated-index-signature-in-script-file", func(t *testing.T) {
		t.Parallel()
		const code = `
interface UnrelatedLegacy5 {
  /** @deprecated Use unrelatedFresh5 instead. */
  foo5: string;
}
interface DictNoReason5 {
  /** @deprecated */
  [key: string]: string;
}
interface Old5 {
  /** @deprecated Use other5 instead. */
  foo5: string;
}
declare const nullableDictNoReason5: DictNoReason5 | undefined;
nullableDictNoReason5?.foo5;
declare const dictNoReason5: DictNoReason5;
dictNoReason5.foo5;
declare const nullableOld5: Old5 | undefined;
nullableOld5?.foo5;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"script.ts": code,
		}, "script.ts", nil)
		type diagExpect struct {
			snippet string
			id      string
			desc    string
		}
		want := []diagExpect{
			{snippet: "dictNoReason5.foo5;", id: "deprecated", desc: "`foo5` is deprecated."},
			{snippet: "nullableOld5?.foo5;", id: "deprecatedWithReason", desc: "`foo5` is deprecated. Use other5 instead."},
		}
		if len(diagnostics) != len(want) {
			t.Fatalf("expected %d diagnostics (dictNoReason5.foo5 and nullableOld5?.foo5 only; nullableDictNoReason5?.foo5 must be 0), got %d: %#v",
				len(want), len(diagnostics), diagnostics)
		}
		byLine := make(map[string]rule.RuleMessage, len(diagnostics))
		for _, d := range diagnostics {
			pos := d.Range.Pos()
			lineStart := strings.LastIndex(code[:pos], "\n") + 1
			lineEndRel := strings.Index(code[pos:], "\n")
			lineEnd := len(code)
			if lineEndRel >= 0 {
				lineEnd = pos + lineEndRel
			}
			byLine[strings.TrimSpace(code[lineStart:lineEnd])] = d.Message
		}
		for _, w := range want {
			got, ok := byLine[w.snippet]
			if !ok {
				t.Errorf("missing expected diagnostic on %q (got lines: %#v)", w.snippet, byLine)
				continue
			}
			if got.Id != w.id || got.Description != w.desc {
				t.Errorf("diagnostic on %q = %#v, want id=%q desc=%q", w.snippet, got, w.id, w.desc)
			}
		}
	})

	t.Run("explicit-binding-type-annotation-with-any-initializer", func(t *testing.T) {
		t.Parallel()
		// cspell:disable
		const code = `
export interface Legacy {
  /** @deprecated Use fresh instead. */
  old: string;
}
export interface EscapedLegacy {
  /** @d\u0065precated Use freshEscaped instead. */
  escapedOld: string;
}
export interface UnrelatedDeprecatedNested {
  /** @deprecated Use otherNested instead. */
  nested: string;
}
declare const anyValue: any;
declare const legacy: Legacy;

// Annotated destructuring with any initializer must still report.
const { old }: Legacy = JSON.parse('{}');
void old;
const { old: local }: Legacy = JSON.parse('{}');
void local;
const { old: fromAny }: Legacy = anyValue;
void fromAny;
const { escapedOld }: EscapedLegacy = JSON.parse('{}');
void escapedOld;
const { nested: { old: nestedOld } }: { nested: Legacy } = JSON.parse('{}');
void nestedOld;
export function readGeneric<T extends Legacy>(x: any) {
  const { old: genericFlat }: T = x;
  const { nested: { old: genericNested } }: { nested: T } = x;
  void genericFlat;
  void genericNested;
}

// Untyped or explicitly-any destructuring must stay silent.
const { old: untypedJson } = JSON.parse('{}');
const { old: untypedAny } = anyValue;
const { nested: { old: untypedNested } } = JSON.parse('{}');
const { old: explicitAny }: any = legacy;
void untypedJson;
void untypedAny;
void untypedNested;
void explicitAny;
`
		// cspell:enable
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"annotated.ts": code,
		}, "annotated.ts", nil)
		type diagExpect struct {
			snippet string
			name    string
			desc    string
		}
		want := []diagExpect{
			{
				snippet: "const { old }: Legacy = JSON.parse('{}');",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh instead.",
			},
			{
				snippet: "const { old: local }: Legacy = JSON.parse('{}');",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh instead.",
			},
			{
				snippet: "const { old: fromAny }: Legacy = anyValue;",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh instead.",
			},
			{
				snippet: "const { escapedOld }: EscapedLegacy = JSON.parse('{}');",
				name:    "escapedOld",
				desc:    "`escapedOld` is deprecated. Use freshEscaped instead.",
			},
			{
				snippet: "const { nested: { old: nestedOld } }: { nested: Legacy } = JSON.parse('{}');",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh instead.",
			},
			{
				snippet: "const { old: genericFlat }: T = x;",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh instead.",
			},
			{
				snippet: "const { nested: { old: genericNested } }: { nested: T } = x;",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh instead.",
			},
		}
		if len(diagnostics) != len(want) {
			t.Fatalf("expected %d diagnostics, got %d: %#v", len(want), len(diagnostics), diagnostics)
		}
		type diagActual struct {
			name string
			desc string
		}
		byLine := make(map[string]diagActual, len(diagnostics))
		for _, d := range diagnostics {
			pos := d.Range.Pos()
			lineStart := strings.LastIndex(code[:pos], "\n") + 1
			lineEndRel := strings.Index(code[pos:], "\n")
			lineEnd := len(code)
			if lineEndRel >= 0 {
				lineEnd = pos + lineEndRel
			}
			byLine[strings.TrimSpace(code[lineStart:lineEnd])] = diagActual{
				name: code[d.Range.Pos():d.Range.End()],
				desc: d.Message.Description,
			}
		}
		for _, w := range want {
			got, ok := byLine[w.snippet]
			if !ok {
				t.Errorf("missing expected diagnostic on %q (got lines: %#v)", w.snippet, byLine)
				continue
			}
			if got.name != w.name || got.desc != w.desc {
				t.Errorf("diagnostic on %q = %#v, want name=%q desc=%q", w.snippet, got, w.name, w.desc)
			}
		}
	})

	t.Run("nested-binding-default-value-and-array-destructuring", func(t *testing.T) {
		t.Parallel()
		// cspell:disable
		const code = `
export interface Legacy {
  /** @deprecated Use fresh. */
  old: string;
}
export interface Row {
  /** @deprecated Use id. */
  0: string;
}
/** @deprecated Use freshOuter. */
const old = 'outer';

// Nested binding with default value must narrow out undefined and report old.
{
  const { nested: { old } = { old: '' } }: { nested?: Legacy } = {};
}
{
  const { nested: { old } = { old: '' } }: { nested?: Record<string, string> } = {};
  void old;
}
const { nested: { old: fromObjDefault } = { old: '' } }: { nested?: Legacy } = {};
void fromObjDefault;
const { nested: { old: fromAnyObjDefault } = { old: '' } }: { nested?: Legacy } = JSON.parse('{}');
void fromAnyObjDefault;
const { a: { b: { old: fromOuterDefault } } = { b: { old: '' } } }: { a?: { b: Legacy } } = {};
void fromOuterDefault;
const [{ old: fromArrDefault } = { old: '' }]: (Legacy | undefined)[] = [];
void fromArrDefault;

// Untyped nested default with any initializer must stay silent.
const { nested: { old: untypedDefault } = { old: '' } } = JSON.parse('{}');
void untypedDefault;

// Array destructuring binds a local variable (not Row[0]); only row[0] reports.
const [row]: Row[] = [{ 0: 'a' }];
row[0];

// Direct array binding shadowing an outer deprecated variable must stay silent.
{
  const [old]: Row[] = [{ 0: 'a' }];
  void old;
}

// Nested object destructuring inside arrays/tuples still reports deprecated properties.
const [{ old: fromArr }]: Legacy[] = [{ old: '' }];
void fromArr;
const [_, { old: fromTuple }]: [number, Legacy] = [0, { old: '' }];
void _;
void fromTuple;
const [[{ old: fromNestedArr }]]: Legacy[][] = [[{ old: '' }]];
void fromNestedArr;
`
		// cspell:enable
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"destructuring.ts": code,
		}, "destructuring.ts", nil)
		type diagExpect struct {
			snippet string
			name    string
			desc    string
		}
		want := []diagExpect{
			{
				snippet: "const { nested: { old } = { old: '' } }: { nested?: Legacy } = {};",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh.",
			},
			{
				snippet: "const { nested: { old: fromObjDefault } = { old: '' } }: { nested?: Legacy } = {};",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh.",
			},
			{
				snippet: "const { nested: { old: fromAnyObjDefault } = { old: '' } }: { nested?: Legacy } = JSON.parse('{}');",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh.",
			},
			{
				snippet: "const { a: { b: { old: fromOuterDefault } } = { b: { old: '' } } }: { a?: { b: Legacy } } = {};",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh.",
			},
			{
				snippet: "const [{ old: fromArrDefault } = { old: '' }]: (Legacy | undefined)[] = [];",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh.",
			},
			{
				snippet: "row[0];",
				name:    "0",
				desc:    "`0` is deprecated. Use id.",
			},
			{
				snippet: "const [{ old: fromArr }]: Legacy[] = [{ old: '' }];",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh.",
			},
			{
				snippet: "const [_, { old: fromTuple }]: [number, Legacy] = [0, { old: '' }];",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh.",
			},
			{
				snippet: "const [[{ old: fromNestedArr }]]: Legacy[][] = [[{ old: '' }]];",
				name:    "old",
				desc:    "`old` is deprecated. Use fresh.",
			},
		}
		if len(diagnostics) != len(want) {
			t.Fatalf("expected %d diagnostics, got %d: %#v", len(want), len(diagnostics), diagnostics)
		}
		type diagActual struct {
			name string
			desc string
		}
		byLine := make(map[string]diagActual, len(diagnostics))
		for _, d := range diagnostics {
			pos := d.Range.Pos()
			lineStart := strings.LastIndex(code[:pos], "\n") + 1
			lineEndRel := strings.Index(code[pos:], "\n")
			lineEnd := len(code)
			if lineEndRel >= 0 {
				lineEnd = pos + lineEndRel
			}
			byLine[strings.TrimSpace(code[lineStart:lineEnd])] = diagActual{
				name: code[d.Range.Pos():d.Range.End()],
				desc: d.Message.Description,
			}
		}
		for _, w := range want {
			got, ok := byLine[w.snippet]
			if !ok {
				t.Errorf("missing expected diagnostic on %q (got lines: %#v)", w.snippet, byLine)
				continue
			}
			if got.name != w.name || got.desc != w.desc {
				t.Errorf("diagnostic on %q = %#v, want name=%q desc=%q", w.snippet, got, w.name, w.desc)
			}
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

func TestNoDeprecatedListenerGapsAndCallGating(t *testing.T) {
	t.Parallel()

	t.Run("parameter-default-and-concise-arrow-parity", func(t *testing.T) {
		t.Parallel()
		const depCode = `
/** @deprecated Use extCurrent instead. */
export const extOld = 1;
`
		const mainCode = `
import { extOld } from './dep';
/** @deprecated Use localCurrent instead. */
const localOld = 2;

declare function parse(input: number): number;
/** @deprecated Use a number. */
declare function parse(input: string): number;

export const getParser = () => parse;
export const runOk = () => parse(1);
export const runBad = () => parse('x');
export function paramLocal(x = localOld) { return x; }
export function paramCross(x = extOld) { return x; }
export function paramOwnDeprecated(/** @deprecated */ oldParam = 4) { return 0; }
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.ts":  depCode,
			"main.ts": mainCode,
		}, "main.ts", nil)

		if len(diagnostics) != 3 {
			t.Fatalf("expected 3 diagnostics (parse('x'), paramLocal, paramCross; 0 on concise arrow () => parse), got %d: %#v", len(diagnostics), diagnostics)
		}
		got := map[string]int{}
		for _, d := range diagnostics {
			target := mainCode[d.Range.Pos():d.Range.End()]
			got[target]++
			switch target {
			case "localOld":
				if d.Message.Description != "`localOld` is deprecated. Use localCurrent instead." {
					t.Errorf("unexpected localOld message: %#v", d.Message)
				}
			case "extOld":
				if d.Message.Description != "`extOld` is deprecated. Use extCurrent instead." {
					t.Errorf("unexpected extOld message: %#v", d.Message)
				}
			case "parse":
				if d.Message.Description != "`parse` is deprecated. Use a number." {
					t.Errorf("unexpected parse message: %#v", d.Message)
				}
			default:
				t.Errorf("unexpected diagnostic target %q: %#v", target, d.Message)
			}
		}
		if got["localOld"] != 1 || got["extOld"] != 1 || got["parse"] != 1 {
			t.Fatalf("unexpected target counts: %#v", got)
		}
	})

	t.Run("cross-file-imported-and-reexport-alias-shorthand-properties", func(t *testing.T) {
		t.Parallel()
		const depCode = `
/** @deprecated Use newVar instead. */
export const deprecatedVariable = 1;
const normalVariable = 2;
export const freshVariable = 3;
export {
  /** @deprecated Reexport alias reason. */
  normalVariable,
};
`
		const mainCode = `
import { deprecatedVariable, normalVariable, freshVariable } from './dep';
{
  /** @deprecated Local shadowed only in this block. */
  const freshVariable = 99;
  void freshVariable;
}
export const obj = { deprecatedVariable, normalVariable, freshVariable };
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.ts":  depCode,
			"main.ts": mainCode,
		}, "main.ts", nil)

		if len(diagnostics) != 3 {
			t.Fatalf("expected 3 diagnostics (local freshVariable + 2 deprecated shorthands), got %d: %#v", len(diagnostics), diagnostics)
		}
		byTarget := map[string]rule.RuleMessage{}
		for _, d := range diagnostics {
			byTarget[mainCode[d.Range.Pos():d.Range.End()]] = d.Message
		}
		if msg := byTarget["deprecatedVariable"]; msg.Description != "`deprecatedVariable` is deprecated. Use newVar instead." {
			t.Errorf("unexpected deprecatedVariable message: %#v", msg)
		}
		if msg := byTarget["normalVariable"]; msg.Description != "`normalVariable` is deprecated. Reexport alias reason." {
			t.Errorf("unexpected normalVariable message: %#v", msg)
		}
		if msg := byTarget["freshVariable"]; msg.Description != "`freshVariable` is deprecated. Local shadowed only in this block." {
			t.Errorf("unexpected freshVariable message: %#v", msg)
		}
	})

	t.Run("alias-before-signature-priority-for-reexported-overloaded-function", func(t *testing.T) {
		t.Parallel()
		const depCode = `
function overloaded(): void;
/** @deprecated Overload reason. */
function overloaded(arg: string): void;
function overloaded(_arg?: string): void {}
export {
  /** @deprecated Alias reason. */
  overloaded as reexportedOverloaded,
};
`
		const mainCode = `
import { reexportedOverloaded } from './dep';
reexportedOverloaded('a');
reexportedOverloaded();
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.ts":  depCode,
			"main.ts": mainCode,
		}, "main.ts", nil)

		if len(diagnostics) != 2 {
			t.Fatalf("expected 2 diagnostics, got %d: %#v", len(diagnostics), diagnostics)
		}
		for i, d := range diagnostics {
			if d.Message.Description != "`reexportedOverloaded` is deprecated. Alias reason." {
				t.Errorf("diagnostic %d = %q, want alias reason", i, d.Message.Description)
			}
		}
	})

	t.Run("parenthesized-call-like-callees", func(t *testing.T) {
		t.Parallel()
		const code = `
function fn(x: 'ok'): void;
/** @deprecated Use ok instead. */
function fn(x: 'deprecated'): void;
function fn(_x: 'ok' | 'deprecated'): void {}

const a = {
  b(x: 'ok'): void {},
};

interface OverloadedObj {
  b(x: 'ok'): void;
  /** @deprecated Use ok method. */
  b(x: 'deprecated'): void;
}
declare const overloadedObj: OverloadedObj;

class Ctor {
  constructor(x: 'ok');
  /** @deprecated Use ok ctor. */
  constructor(x: 'deprecated');
  constructor(_x: 'ok' | 'deprecated') {}
}

function tag(strings: TemplateStringsArray): string;
/** @deprecated Do not pass value. */
function tag(strings: TemplateStringsArray, val: number): string;
function tag(strings: TemplateStringsArray, _val?: number): string {
  return strings[0];
}

(fn)('ok');
((fn))('deprecated');
(a.b)('ok');
(overloadedObj.b)('ok');
(overloadedObj.b)('deprecated');
new (Ctor)('ok');
new (Ctor)('deprecated');
(tag)` + "`x`" + `;
(tag)` + "`x${1}`" + `;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)

		wantMessages := map[string]string{
			"fn":   "`fn` is deprecated. Use ok instead.",
			"b":    "`b` is deprecated. Use ok method.",
			"Ctor": "`Ctor` is deprecated. Use ok ctor.",
			"tag":  "`tag` is deprecated. Do not pass value.",
		}
		if len(diagnostics) != len(wantMessages) {
			t.Fatalf("expected %d diagnostics, got %d: %#v", len(wantMessages), len(diagnostics), diagnostics)
		}
		for _, d := range diagnostics {
			target := code[d.Range.Pos():d.Range.End()]
			want, ok := wantMessages[target]
			if !ok {
				t.Errorf("unexpected diagnostic target %q: %#v", target, d.Message)
				continue
			}
			if d.Message.Description != want {
				t.Errorf("target %q message = %q, want %q", target, d.Message.Description, want)
			}
			delete(wantMessages, target)
		}
		if len(wantMessages) != 0 {
			t.Fatalf("missing expected diagnostics: %#v", wantMessages)
		}
	})

	t.Run("standalone-private-brand-check", func(t *testing.T) {
		t.Parallel()
		const code = `
class Secret {
  /** @deprecated Use #newField instead. */
  #oldField = 1;
  #newField = 2;

  static hasOld(obj: unknown): boolean {
    return #oldField in (obj as object);
  }
  static hasNew(obj: unknown): boolean {
    return #newField in (obj as object);
  }
}
export const s = new Secret();
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)

		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic, got %d: %#v", len(diagnostics), diagnostics)
		}
		if got := code[diagnostics[0].Range.Pos():diagnostics[0].Range.End()]; got != "#oldField" {
			t.Fatalf("diagnostic range = %q, want #oldField", got)
		}
		if diagnostics[0].Message.Description != "`#oldField` is deprecated. Use #newField instead." {
			t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
		}
	})

	t.Run("same-name-renamed-destructuring-reports-once", func(t *testing.T) {
		t.Parallel()
		const code = `
interface Box {
  /** @deprecated Use fresh instead. */
  old: number;
}
declare const x: Box;
const { old: old } = x;
void old;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)

		if len(diagnostics) != 1 {
			t.Fatalf("expected exactly 1 diagnostic, got %d: %#v", len(diagnostics), diagnostics)
		}
		if got := code[diagnostics[0].Range.Pos():diagnostics[0].Range.End()]; got != "old" {
			t.Fatalf("diagnostic range = %q, want old", got)
		}
		if diagnostics[0].Message.Description != "`old` is deprecated. Use fresh instead." {
			t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
		}
	})

	t.Run("labels-and-import-attributes-do-not-false-positive", func(t *testing.T) {
		t.Parallel()
		const code = `
/** @deprecated */
const loopLabel = 1;
/** @deprecated */
const type = 'legacy';
loopLabel: while (true) {
  if (Math.random() > 0.5) {
    continue loopLabel;
  }
  break loopLabel;
}
void import('./dep.json', { with: { type: 'json' } });
export {};
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.json": `{"ok": true}`,
			"main.ts":  code,
		}, "main.ts", nil)

		if len(diagnostics) != 0 {
			t.Fatalf("expected 0 diagnostics, got %d: %#v", len(diagnostics), diagnostics)
		}
	})

	t.Run("deprecated-index-signature-call-preserves-reason", func(t *testing.T) {
		t.Parallel()
		const code = `
interface Dict {
  /** @deprecated Use explicit method instead. */
  [key: string]: () => void;
}
declare const dict: Dict;
dict.foo();
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)

		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic, got %d: %#v", len(diagnostics), diagnostics)
		}
		if diagnostics[0].Message.Id != "deprecatedWithReason" ||
			diagnostics[0].Message.Description != "`foo` is deprecated. Use explicit method instead." {
			t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
		}
	})

	t.Run("dual-callable-literal-union-intersection-and-generic-callees", func(t *testing.T) {
		t.Parallel()
		const code = `
declare const dual: {
  <A, B>(self: A, f: (a: A) => B): B;
  /** @deprecated Use data-first overload instead. */
  <A, B>(f: (a: A) => B): (self: A) => B;
};

interface DeprecatedUnionA {
  /** @deprecated Union call deprecated. */
  (x: number): number;
}
interface DeprecatedUnionB {
  /** @deprecated Union call deprecated. */
  (x: number): string;
}
interface CleanCall {
  (x: number): number;
}
interface CleanCallAlt {
  (x: number): string;
}
interface DeprecatedCall {
  /** @deprecated Use number overload. */
  (x: string): string;
}

declare const intersected: CleanCall & DeprecatedCall;
declare const unionBothDep: DeprecatedUnionA | DeprecatedUnionB;
declare const unionAllClean: CleanCall | CleanCallAlt;
declare const nullableDep: DeprecatedCall | undefined;

function invokeGeneric<F extends CleanCall & DeprecatedCall>(f: F) {
  f(1);
  f('bad');
}

dual(1, (n: number) => n + 1);
dual((n: number) => n + 1);
intersected(1);
intersected('bad');
unionBothDep(1);
unionAllClean(1);
nullableDep?.('bad');
invokeGeneric(intersected);
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)

		want := map[string]string{
			"dual":         "`dual` is deprecated. Use data-first overload instead.",
			"intersected":  "`intersected` is deprecated. Use number overload.",
			"unionBothDep": "`unionBothDep` is deprecated. Union call deprecated.",
			"nullableDep":  "`nullableDep` is deprecated. Use number overload.",
			"f":            "`f` is deprecated. Use number overload.",
		}
		if len(diagnostics) != len(want) {
			t.Fatalf("expected %d diagnostics, got %d: %#v", len(want), len(diagnostics), diagnostics)
		}
		for _, d := range diagnostics {
			target := code[d.Range.Pos():d.Range.End()]
			desc, ok := want[target]
			if !ok {
				t.Errorf("unexpected diagnostic on %q: %#v", target, d.Message)
				continue
			}
			if d.Message.Description != desc {
				t.Errorf("target %q message = %q, want %q", target, d.Message.Description, desc)
			}
			delete(want, target)
		}
		if len(want) != 0 {
			t.Fatalf("missing diagnostics: %#v", want)
		}
	})

	t.Run("jsx-attribute-fast-path-and-contextual-fallback", func(t *testing.T) {
		t.Parallel()
		const code = `
declare namespace JSX {
  interface Element {}
  interface IntrinsicAttributes {
    /** @deprecated Use customId instead. */
    legacyKey?: string;
  }
  interface IntrinsicElements {
    div: {
      id?: string;
      /** @deprecated Use title instead. */
      oldTip?: string;
    };
    'foo-bar:baz-bam': {
      name: string;
      /** @deprecated Use newProp instead. */
      oldNsProp: string;
    };
  }
}

interface PlainProps {
  ok?: number;
  /** @deprecated Use ok instead. */
  oldProp?: number;
}
function PlainComp(_props: PlainProps): JSX.Element {
  return null as unknown as JSX.Element;
}
function MappedComp(_props: Partial<PlainProps>): JSX.Element {
  return null as unknown as JSX.Element;
}
function IntersectComp(_props: PlainProps & { extra?: string }): JSX.Element {
  return null as unknown as JSX.Element;
}
class ClassComp {
  props: PlainProps;
  constructor(props: PlainProps) { this.props = props; }
  render(): JSX.Element { return null as unknown as JSX.Element; }
}

const view = (
  <div id="a" oldTip="tip" legacyKey="k">
    <foo-bar:baz-bam name="n" oldNsProp="bad" />
    <PlainComp ok={1} oldProp={2} legacyKey="k2" />
    <MappedComp ok={1} oldProp={2} />
    <IntersectComp ok={1} oldProp={2} extra="e" />
    <ClassComp ok={1} oldProp={2} />
  </div>
);
void view;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"view.tsx": code,
		}, "view.tsx", nil)

		counts := map[string]int{}
		for _, d := range diagnostics {
			counts[code[d.Range.Pos():d.Range.End()]]++
		}
		if counts["oldTip"] != 1 || counts["legacyKey"] != 2 || counts["oldNsProp"] != 1 || counts["oldProp"] != 4 || len(diagnostics) != 8 {
			t.Fatalf("unexpected JSX attribute diagnostics (total=%d): %#v", len(diagnostics), counts)
		}
	})

	t.Run("cross-file-documented-non-deprecated-decls-skip-jsdoc-parse", func(t *testing.T) {
		t.Parallel()
		var dep strings.Builder
		dep.WriteString("/** @deprecated Unrelated deprecated symbol in same file. */\nexport const unrelatedDeprecated = 0;\n")
		for i := range 50 {
			fmt.Fprintf(&dep, "/** Regular docs for fn %d. */\nexport function cleanFn%d(x: number): number { return x; }\n", i, i)
		}
		var main strings.Builder
		main.WriteString("import { ")
		for i := range 50 {
			fmt.Fprintf(&main, "cleanFn%d, ", i)
		}
		main.WriteString("} from './dep';\nexport const total = 0")
		for i := range 50 {
			fmt.Fprintf(&main, " + cleanFn%d(%d)", i, i)
		}
		main.WriteString(";\n")

		rootDir := fixtures.GetRootDir()
		virtualFiles := map[string]string{
			tspath.ResolvePath(rootDir.Dir, "dep.ts"):  dep.String(),
			tspath.ResolvePath(rootDir.Dir, "main.ts"): main.String(),
		}
		fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		depSF := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "dep.ts")))
		mainSF := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
		if depSF == nil || mainSF == nil {
			t.Fatal("failed to resolve source files")
		}
		if before := countEagerJSDoc(depSF); before != 0 {
			t.Fatalf("expected 0 JSDoc comments parsed before lint, got %d", before)
		}
		programs := []*lintprogram.Program{lintprogram.NewFromCompiler(compilerProgram)}
		lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
			Programs:         programs,
			TargetsByProgram: [][]string{{mainSF.FileName().AsString()}},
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
			Consumer:       rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) { diagCount++ }},
		}); err != nil {
			t.Fatalf("RunLinter: %v", err)
		}
		if diagCount != 0 {
			t.Fatalf("expected 0 diagnostics, got %d", diagCount)
		}
		if after := countEagerJSDoc(depSF); after != 0 {
			t.Fatalf("expected 0 JSDoc comments parsed in dep.ts for non-deprecated functions, got %d", after)
		}
	})

	t.Run("js-reparsed-typedef-and-callback-both-tag-orders", func(t *testing.T) {
		t.Parallel()
		const jsTsConfig = `{
  "compilerOptions": {
    "target": "esnext",
    "module": "commonjs",
    "allowJs": true,
    "checkJs": true,
    "strict": true,
    "esModuleInterop": true,
    "lib": ["esnext"],
    "types": []
  }
}`
		const depJS = `
/**
 * @deprecated Use NewNum instead.
 * @typedef {number} OldNumBefore
 */

/**
 * @typedef {string} OldStrAfter
 * @deprecated Use NewStr instead.
 */

/**
 * @deprecated Use NewHandler instead.
 * @callback OldCbBefore
 * @param {number} x
 * @returns {void}
 */

/**
 * @callback OldCbAfter
 * @param {string} s
 * @returns {void}
 * @deprecated Use NewStrHandler instead.
 */

/** @typedef {boolean} CleanBool */

module.exports = {};
`
		const mainTS = `
import type { OldNumBefore, OldStrAfter, OldCbBefore, OldCbAfter, CleanBool } from './dep.js';
declare const a: OldNumBefore;
declare const b: OldStrAfter;
declare const c: OldCbBefore;
declare const d: OldCbAfter;
declare const e: CleanBool;
void a; void b; void c; void d; void e;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"tsconfig.json": jsTsConfig,
			"dep.js":        depJS,
			"main.ts":       mainTS,
		}, "main.ts", nil)

		want := map[string]string{
			"OldNumBefore": "`OldNumBefore` is deprecated. Use NewNum instead.",
			"OldStrAfter":  "`OldStrAfter` is deprecated. Use NewStr instead.",
			"OldCbBefore":  "`OldCbBefore` is deprecated. Use NewHandler instead.",
			"OldCbAfter":   "`OldCbAfter` is deprecated. Use NewStrHandler instead.",
		}
		if len(diagnostics) != len(want) {
			t.Fatalf("expected %d diagnostics, got %d: %#v", len(want), len(diagnostics), diagnostics)
		}
		for _, d := range diagnostics {
			target := mainTS[d.Range.Pos():d.Range.End()]
			wantMsg, ok := want[target]
			if !ok {
				t.Errorf("unexpected diagnostic target %q: %#v", target, d.Message)
				continue
			}
			if d.Message.Description != wantMsg {
				t.Errorf("target %q message = %q, want %q", target, d.Message.Description, wantMsg)
			}
			delete(want, target)
		}
		if len(want) != 0 {
			t.Fatalf("missing expected diagnostics: %#v", want)
		}
	})

	t.Run("variable-statement-deprecated-when-first-declarator-has-regular-jsdoc", func(t *testing.T) {
		t.Parallel()
		const depCode = `
/** @deprecated Use extNewVal. */
export const /** regular doc on declarator */ extOldVal = 1, extFreshVal = 2;
`
		const mainCode = `
import { extOldVal, extFreshVal } from './dep';
/** @deprecated Use localNewVal. */
const /** regular doc on local declarator */ localOldVal = 1, localFreshVal = 2;
void extOldVal;
void extFreshVal;
void localOldVal;
void localFreshVal;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.ts":  depCode,
			"main.ts": mainCode,
		}, "main.ts", nil)

		want := map[string]string{
			"extOldVal":   "`extOldVal` is deprecated. Use extNewVal.",
			"localOldVal": "`localOldVal` is deprecated. Use localNewVal.",
		}
		if len(diagnostics) != len(want) {
			t.Fatalf("expected %d diagnostics (first declarators only), got %d: %#v", len(want), len(diagnostics), diagnostics)
		}
		for _, d := range diagnostics {
			target := mainCode[d.Range.Pos():d.Range.End()]
			wantMsg, ok := want[target]
			if !ok {
				t.Errorf("unexpected diagnostic target %q: %#v", target, d.Message)
				continue
			}
			if d.Message.Description != wantMsg {
				t.Errorf("target %q message = %q, want %q", target, d.Message.Description, wantMsg)
			}
			delete(want, target)
		}
		if len(want) != 0 {
			t.Fatalf("missing expected diagnostics: %#v", want)
		}
	})

	t.Run("commonjs-and-js-assignment-declarations", func(t *testing.T) {
		t.Parallel()
		const jsTsConfig = `{
  "compilerOptions": {
    "target": "esnext",
    "module": "commonjs",
    "allowJs": true,
    "checkJs": true,
    "strict": true,
    "esModuleInterop": true,
    "lib": ["esnext"],
    "types": []
  }
}`
		const depJS = `
/** @deprecated Use newExport instead. */
exports.oldExport = 1;
exports.freshExport = 2;
`
		const mainTS = `
import { oldExport, freshExport } from './dep.js';

function Foo() {}
/** @deprecated Use newBar instead. */
Foo.bar = 1;
Foo.fresh = 2;

void oldExport;
void freshExport;
void Foo.bar;
Foo.bar = 3;
void Foo.fresh;
`
		tsDiagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"tsconfig.json": jsTsConfig,
			"dep.js":        depJS,
			"main.ts":       mainTS,
		}, "main.ts", nil)

		if len(tsDiagnostics) != 3 {
			t.Fatalf("expected 3 diagnostics (oldExport read + Foo.bar read + Foo.bar write), got %d: %#v", len(tsDiagnostics), tsDiagnostics)
		}
		gotCounts := map[string]int{}
		for _, d := range tsDiagnostics {
			target := mainTS[d.Range.Pos():d.Range.End()]
			gotCounts[target]++
			switch target {
			case "oldExport":
				if d.Message.Description != "`oldExport` is deprecated. Use newExport instead." {
					t.Errorf("unexpected oldExport message: %#v", d.Message)
				}
			case "bar":
				if d.Message.Description != "`bar` is deprecated. Use newBar instead." {
					t.Errorf("unexpected bar message: %#v", d.Message)
				}
			default:
				t.Errorf("unexpected target %q: %#v", target, d.Message)
			}
		}
		if gotCounts["oldExport"] != 1 || gotCounts["bar"] != 2 {
			t.Fatalf("unexpected diagnostic counts: %#v", gotCounts)
		}

		const classJS = `
class LegacyBox {
  constructor() {
    /** @deprecated Use newProp instead. */
    this.oldProp = 1;
    this.freshProp = 2;
  }
  read() {
    this.oldProp = 3;
    return this.oldProp + this.freshProp;
  }
}
module.exports = { LegacyBox };
`
		jsDiagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"tsconfig.json": jsTsConfig,
			"box.js":        classJS,
		}, "box.js", nil)

		if len(jsDiagnostics) != 2 {
			t.Fatalf("expected 2 diagnostics (this.oldProp write + read, not declaration), got %d: %#v", len(jsDiagnostics), jsDiagnostics)
		}
		for i, d := range jsDiagnostics {
			if got := classJS[d.Range.Pos():d.Range.End()]; got != "oldProp" {
				t.Errorf("js diagnostic %d target = %q, want oldProp", i, got)
			}
			if d.Message.Description != "`oldProp` is deprecated. Use newProp instead." {
				t.Errorf("js diagnostic %d message = %q, want Use newProp instead.", i, d.Message.Description)
			}
		}
	})

	t.Run("jsx-intrinsic-attributes-overlap-and-library-managed-attributes", func(t *testing.T) {
		t.Parallel()
		t.Run("intrinsic-attributes-overlapping-prop", func(t *testing.T) {
			t.Parallel()
			const code = `
declare namespace JSX {
  interface Element {}
  interface IntrinsicAttributes {
    /** @deprecated Shared attr deprecated via IntrinsicAttributes. */
    shared?: string;
  }
  interface IntrinsicElements {
    div: {
      shared?: string;
      clean?: string;
    };
  }
}
interface CompProps {
  shared?: string;
  clean?: string;
}
function Comp(_props: CompProps): JSX.Element {
  return null as unknown as JSX.Element;
}
const view = (
  <div shared="a" clean="b">
    <Comp shared="c" clean="d" />
  </div>
);
void view;
`
			diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
				"overlap.tsx": code,
			}, "overlap.tsx", nil)

			if len(diagnostics) != 2 {
				t.Fatalf("expected 2 diagnostics (shared on div and Comp), got %d: %#v", len(diagnostics), diagnostics)
			}
			for i, d := range diagnostics {
				if got := code[d.Range.Pos():d.Range.End()]; got != "shared" {
					t.Errorf("diagnostic %d target = %q, want shared", i, got)
				}
				if d.Message.Description != "`shared` is deprecated. Shared attr deprecated via IntrinsicAttributes." {
					t.Errorf("diagnostic %d message = %q", i, d.Message.Description)
				}
			}
		})

		t.Run("library-managed-attributes-omits-and-adds-deprecated", func(t *testing.T) {
			t.Parallel()
			const code = `
declare namespace JSX {
  interface Element {}
  type LibraryManagedAttributes<C, P> = Omit<P, 'replaced'> & {
    /** @deprecated Managed attr deprecated. */
    managed?: string;
  };
  interface IntrinsicElements {
    div: {
      /** @deprecated Should be omitted by LibraryManagedAttributes. */
      replaced?: string;
      ok?: string;
    };
  }
}
interface CompProps {
  /** @deprecated Should be omitted by LibraryManagedAttributes. */
  replaced?: string;
  ok?: string;
}
function Comp(_props: CompProps): JSX.Element {
  return null as unknown as JSX.Element;
}
const view = (
  <div replaced="a" managed="b" ok="c">
    <Comp replaced="a" managed="b" ok="c" />
  </div>
);
void view;
`
			diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
				"managed.tsx": code,
			}, "managed.tsx", nil)

			if len(diagnostics) != 2 {
				t.Fatalf("expected 2 diagnostics (managed on div and Comp, 0 on omitted replaced), got %d: %#v", len(diagnostics), diagnostics)
			}
			for i, d := range diagnostics {
				if got := code[d.Range.Pos():d.Range.End()]; got != "managed" {
					t.Errorf("diagnostic %d target = %q, want managed", i, got)
				}
				if d.Message.Description != "`managed` is deprecated. Managed attr deprecated." {
					t.Errorf("diagnostic %d message = %q", i, d.Message.Description)
				}
			}
		})

		t.Run("jsx-preserve-with-jsx-import-source-implicit-runtime", func(t *testing.T) {
			t.Parallel()
			const tsconfig = `{
  "compilerOptions": {
    "jsx": "preserve",
    "jsxImportSource": "custom-jsx",
    "target": "esnext",
    "module": "esnext",
    "moduleResolution": "bundler",
    "strict": true,
    "lib": ["esnext"],
    "types": []
  }
}`
			const runtimeDts = `
export namespace JSX {
  export interface Element {}
  export interface IntrinsicAttributes {
    /** @deprecated Deprecated via automatic runtime IntrinsicAttributes. */
    shared?: string;
  }
  export type LibraryManagedAttributes<C, P> = Omit<P, 'omitted'> & {
    /** @deprecated Deprecated via automatic runtime LibraryManagedAttributes. */
    managed?: string;
  };
  export interface IntrinsicElements {
    div: {
      shared?: string;
      /** @deprecated Should be omitted. */
      omitted?: string;
      ok?: string;
    };
  }
}
`
			const viewTSX = `
interface CompProps {
  shared?: string;
  /** @deprecated Should be omitted. */
  omitted?: string;
  ok?: string;
}
function Comp(_props: CompProps) {
  return <div />;
}
export const view = (
  <div shared="a" omitted="b" managed="c" ok="d">
    <Comp shared="a" omitted="b" managed="c" ok="d" />
  </div>
);
`
			diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
				"tsconfig.json": tsconfig,
				"node_modules/custom-jsx/jsx-runtime.d.ts": runtimeDts,
				"view.tsx": viewTSX,
			}, "view.tsx", nil)

			counts := map[string]int{}
			for _, d := range diagnostics {
				counts[viewTSX[d.Range.Pos():d.Range.End()]]++
			}
			if counts["shared"] != 2 || counts["managed"] != 2 || len(diagnostics) != 4 {
				t.Fatalf("expected 4 diagnostics (shared x2, managed x2; 0 on omitted), got %d: %#v (diagnostics=%#v)", len(diagnostics), counts, diagnostics)
			}
		})

		t.Run("union-intrinsic-attributes-distributes-deprecated-prop", func(t *testing.T) {
			t.Parallel()
			const code = `
declare namespace JSX {
  interface Element {}
  type IntrinsicAttributes =
    | {
        /** @deprecated Union IntrinsicAttributes legacyKey. */
        legacyKey?: string;
      }
    | {
        otherAttr?: number;
      };
  interface IntrinsicElements {
    div: {
      legacyKey?: string;
      clean?: string;
    };
  }
}
interface CompProps {
  legacyKey?: string;
  clean?: string;
}
function Comp(_props: CompProps): JSX.Element {
  return null as unknown as JSX.Element;
}
const view = (
  <div legacyKey="a" clean="b">
    <Comp legacyKey="c" clean="d" />
  </div>
);
void view;
`
			diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
				"union_ia.tsx": code,
			}, "union_ia.tsx", nil)

			if len(diagnostics) != 2 {
				t.Fatalf("expected 2 diagnostics (legacyKey on div and Comp), got %d: %#v", len(diagnostics), diagnostics)
			}
			for i, d := range diagnostics {
				if got := code[d.Range.Pos():d.Range.End()]; got != "legacyKey" {
					t.Errorf("diagnostic %d target = %q, want legacyKey", i, got)
				}
				if d.Message.Description != "`legacyKey` is deprecated. Union IntrinsicAttributes legacyKey." {
					t.Errorf("diagnostic %d message = %q", i, d.Message.Description)
				}
			}
		})
	})

	t.Run("tier1-resolved-non-deprecated-signature-for-new-func-and-mixed-sigs", func(t *testing.T) {
		t.Parallel()
		const globalsDts = `
declare function GlobalCtor(this: any, x: number): void;
declare function globalFn(x: number): void;
interface CallIface {
  (x: string): void;
}
declare const merged: typeof globalFn & CallIface;
`
		const mainCode = `
{
  /** @deprecated Unrelated local GlobalCtor. */
  const GlobalCtor = 1;
  /** @deprecated Unrelated local merged. */
  const merged = 2;
  void GlobalCtor;
  void merged;
}
const parenInst = new (GlobalCtor)(1);
const directInst = new GlobalCtor(1);
merged(1);
void parenInst;
void directInst;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"globals.d.ts": globalsDts,
			"main.ts":      mainCode,
		}, "main.ts", nil)

		if len(diagnostics) != 2 {
			t.Fatalf("expected only 2 diagnostics (local void GlobalCtor and void merged; 0 on ambient new GlobalCtor(1) / merged(1)), got %d: %#v", len(diagnostics), diagnostics)
		}
		for _, d := range diagnostics {
			pos := d.Range.Pos()
			lineStart := strings.LastIndex(mainCode[:pos], "\n") + 1
			lineEndRel := strings.Index(mainCode[pos:], "\n")
			lineEnd := len(mainCode)
			if lineEndRel >= 0 {
				lineEnd = pos + lineEndRel
			}
			line := strings.TrimSpace(mainCode[lineStart:lineEnd])
			if line != "void GlobalCtor;" && line != "void merged;" {
				t.Errorf("unexpected false positive on line %q: %#v", line, d.Message)
			}
		}
	})

	t.Run("dynamic-import-default-calls-and-constructors", func(t *testing.T) {
		t.Parallel()
		const depFnCode = `
/** @deprecated Use runNext. */
export default function runOld(): void {}
`
		const depCtorCode = `
export default class LegacyCtor {
  /** @deprecated Pass a number instead. */
  constructor();
  constructor(value: number);
  constructor(_value?: number) {}
}
`
		const mainCode = `
async function run() {
  const modFn = await import('./depFn');
  modFn.default();
  (modFn.default)();
  const modCtor = await import('./depCtor');
  new modCtor.default();
  new modCtor.default(1);
}
void run();
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"depFn.ts":   depFnCode,
			"depCtor.ts": depCtorCode,
			"main.ts":    mainCode,
		}, "main.ts", nil)

		if len(diagnostics) != 3 {
			t.Fatalf("expected 3 diagnostics (modFn.default(), (modFn.default)(), new modCtor.default(); 0 on new modCtor.default(1)), got %d: %#v", len(diagnostics), diagnostics)
		}
		byLine := map[string]string{}
		for _, d := range diagnostics {
			pos := d.Range.Pos()
			lineStart := strings.LastIndex(mainCode[:pos], "\n") + 1
			lineEndRel := strings.Index(mainCode[pos:], "\n")
			lineEnd := len(mainCode)
			if lineEndRel >= 0 {
				lineEnd = pos + lineEndRel
			}
			byLine[strings.TrimSpace(mainCode[lineStart:lineEnd])] = d.Message.Description
		}
		if byLine["modFn.default();"] != "`default` is deprecated. Use runNext." {
			t.Errorf("unexpected modFn.default() message: %#v", byLine)
		}
		if byLine["(modFn.default)();"] != "`default` is deprecated. Use runNext." {
			t.Errorf("unexpected (modFn.default)() message: %#v", byLine)
		}
		if byLine["new modCtor.default();"] != "`default` is deprecated. Pass a number instead." {
			t.Errorf("unexpected new modCtor.default() message: %#v", byLine)
		}
	})

	t.Run("dynamic-import-node16-esm-and-cjs-default-access", func(t *testing.T) {
		t.Parallel()
		const node16TsConfig = `{
  "compilerOptions": {
    "target": "esnext",
    "module": "node16",
    "moduleResolution": "node16",
    "strict": true,
    "esModuleInterop": true,
    "lib": ["esnext"],
    "types": []
  }
}`
		t.Run("esm-mts-importing-esm-mts", func(t *testing.T) {
			t.Parallel()
			const depValMTS = `
/** @deprecated Use newVal. */
export default { foo: 1 };
`
			const depFnMTS = `
/** @deprecated Use runNext. */
export default function runOld(): void {}
`
			const mainMTS = `
async function run() {
  const mVal = await import('./depVal.mjs');
  const v = mVal.default;
  const mFn = await import('./depFn.mjs');
  const fnRef = mFn.default;
  mFn.default();
  void v;
  void fnRef;
}
void run();
`
			diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
				"tsconfig.json": node16TsConfig,
				"depVal.mts":    depValMTS,
				"depFn.mts":     depFnMTS,
				"main.mts":      mainMTS,
			}, "main.mts", nil)

			if len(diagnostics) != 3 {
				t.Fatalf("expected 3 diagnostics (mVal.default, mFn.default, mFn.default()), got %d: %#v", len(diagnostics), diagnostics)
			}
			byLine := map[string]string{}
			for _, d := range diagnostics {
				pos := d.Range.Pos()
				lineStart := strings.LastIndex(mainMTS[:pos], "\n") + 1
				lineEndRel := strings.Index(mainMTS[pos:], "\n")
				lineEnd := len(mainMTS)
				if lineEndRel >= 0 {
					lineEnd = pos + lineEndRel
				}
				byLine[strings.TrimSpace(mainMTS[lineStart:lineEnd])] = d.Message.Description
			}
			if byLine["const v = mVal.default;"] != "`default` is deprecated. Use newVal." {
				t.Errorf("unexpected mVal.default message: %#v", byLine)
			}
			if byLine["const fnRef = mFn.default;"] != "`default` is deprecated. Use runNext." {
				t.Errorf("unexpected mFn.default message: %#v", byLine)
			}
			if byLine["mFn.default();"] != "`default` is deprecated. Use runNext." {
				t.Errorf("unexpected mFn.default() message: %#v", byLine)
			}
		})

		t.Run("cjs-cts-importing-cjs-cts", func(t *testing.T) {
			t.Parallel()
			const depCTS = `
/** @deprecated Use newCjs. */
export default { foo: 1 };
`
			const mainCTS = `
async function run() {
  const mVal = await import('./dep.cjs');
  void mVal.default;
  void mVal.default.default;
}
void run();
`
			diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
				"tsconfig.json": node16TsConfig,
				"dep.cts":       depCTS,
				"main.cts":      mainCTS,
			}, "main.cts", nil)

			if len(diagnostics) != 1 {
				t.Fatalf("expected 1 diagnostic (only mVal.default.default, not wrapper mVal.default), got %d: %#v", len(diagnostics), diagnostics)
			}
			pos := diagnostics[0].Range.Pos()
			wantPos := strings.LastIndex(mainCTS, "default")
			if pos != wantPos {
				t.Fatalf("diagnostic pos = %d, want second default at %d", pos, wantPos)
			}
			if diagnostics[0].Message.Description != "`default` is deprecated. Use newCjs." {
				t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
			}
		})

		t.Run("cjs-cts-importing-esm-mts", func(t *testing.T) {
			t.Parallel()
			const depMTS = `
/** @deprecated Use newEsm. */
export default { foo: 1 };
`
			const mainCTS = `
async function run() {
  const m = await import('./dep.mjs');
  const v = m.default;
  void v;
}
void run();
`
			diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
				"tsconfig.json": node16TsConfig,
				"dep.mts":       depMTS,
				"main.cts":      mainCTS,
			}, "main.cts", nil)

			if len(diagnostics) != 1 {
				t.Fatalf("expected 1 diagnostic on m.default, got %d: %#v", len(diagnostics), diagnostics)
			}
			if got := mainCTS[diagnostics[0].Range.Pos():diagnostics[0].Range.End()]; got != "default" {
				t.Fatalf("diagnostic target = %q, want default", got)
			}
			if diagnostics[0].Message.Description != "`default` is deprecated. Use newEsm." {
				t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
			}
		})

		t.Run("cjs-package-json-ts-importing-ts", func(t *testing.T) {
			t.Parallel()
			const depTS = `
/** @deprecated Use newCjs. */
export default { foo: 1 };
`
			const mainTS = `
async function run() {
  const d = await import('./dep.js');
  void d.default;
  void d.default['foo'];
  void d.default.default;
}
void run();
`
			diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
				"package.json":  `{"type": "commonjs"}`,
				"tsconfig.json": node16TsConfig,
				"dep.ts":        depTS,
				"main.ts":       mainTS,
			}, "main.ts", nil)

			if len(diagnostics) != 1 {
				t.Fatalf("expected 1 diagnostic (only d.default.default), got %d: %#v", len(diagnostics), diagnostics)
			}
			pos := diagnostics[0].Range.Pos()
			wantPos := strings.LastIndex(mainTS, "default")
			if pos != wantPos {
				t.Fatalf("diagnostic pos = %d, want second default at %d", pos, wantPos)
			}
			if diagnostics[0].Message.Description != "`default` is deprecated. Use newCjs." {
				t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
			}
		})

		t.Run("esm-package-json-ts-importing-ts", func(t *testing.T) {
			t.Parallel()
			const depTS = `
/** @deprecated Use newEsm. */
export default { foo: 1 };
`
			const mainTS = `
async function run() {
  const d = await import('./dep.js');
  const v = d.default;
  void v;
}
void run();
`
			diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
				"package.json":  `{"type": "module"}`,
				"tsconfig.json": node16TsConfig,
				"dep.ts":        depTS,
				"main.ts":       mainTS,
			}, "main.ts", nil)

			if len(diagnostics) != 1 {
				t.Fatalf("expected 1 diagnostic on d.default, got %d: %#v", len(diagnostics), diagnostics)
			}
			if got := mainTS[diagnostics[0].Range.Pos():diagnostics[0].Range.End()]; got != "default" {
				t.Fatalf("diagnostic target = %q, want default", got)
			}
			if diagnostics[0].Message.Description != "`default` is deprecated. Use newEsm." {
				t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
			}
		})
	})

	t.Run("type-guard-narrowing-adds-deprecated-signature-to-clean-function", func(t *testing.T) {
		t.Parallel()
		const depCode = `
export declare function handle(value: number): void;
`
		const mainCode = `
import { handle } from './dep';
interface Legacy {
  /** @deprecated use numeric input */
  (value: string): void;
}
declare function supportsLegacy(fn: unknown): fn is Legacy;

handle(1);
if (supportsLegacy(handle)) {
  handle('x');
  handle(1);
}
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.ts":  depCode,
			"main.ts": mainCode,
		}, "main.ts", nil)

		if len(diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic (only narrowed handle('x')), got %d: %#v", len(diagnostics), diagnostics)
		}
		if got := mainCode[diagnostics[0].Range.Pos():diagnostics[0].Range.End()]; got != "handle" {
			t.Fatalf("diagnostic target = %q, want handle", got)
		}
		if diagnostics[0].Message.Description != "`handle` is deprecated. use numeric input" {
			t.Fatalf("unexpected message: %#v", diagnostics[0].Message)
		}
	})

	t.Run("ordinary-ts-property-write-with-jsdoc-still-warns", func(t *testing.T) {
		t.Parallel()
		const code = `
interface Example {
  /** @deprecated Use newName */
  old: number;
}
declare const obj: Example;
/** @deprecated */
obj.old = 1;
obj.old = 2;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)

		if len(diagnostics) != 2 {
			t.Fatalf("expected 2 diagnostics (both obj.old = 1 and obj.old = 2), got %d: %#v", len(diagnostics), diagnostics)
		}
		for i, d := range diagnostics {
			if got := code[d.Range.Pos():d.Range.End()]; got != "old" {
				t.Errorf("diagnostic %d target = %q, want old", i, got)
			}
			if d.Message.Description != "`old` is deprecated. Use newName" {
				t.Errorf("diagnostic %d message = %q, want Use newName", i, d.Message.Description)
			}
		}
	})

	t.Run("shorthand-property-deprecation-reason-priority", func(t *testing.T) {
		t.Parallel()
		const code = `
/** @deprecated old value */
const x = 1;
const bag = {
  /** @deprecated old property */
  x,
};
const bag2 = { x };
void bag;
void bag2;
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)

		if len(diagnostics) != 2 {
			t.Fatalf("expected 2 diagnostics, got %d: %#v", len(diagnostics), diagnostics)
		}
		if diagnostics[0].Message.Description != "`x` is deprecated. old property" {
			t.Errorf("first shorthand diagnostic = %q, want old property", diagnostics[0].Message.Description)
		}
		if diagnostics[1].Message.Description != "`x` is deprecated. old value" {
			t.Errorf("second shorthand diagnostic = %q, want old value", diagnostics[1].Message.Description)
		}
	})
}

func TestNoDeprecatedWeakCheckerCacheCleanup(t *testing.T) {
	// Not parallel: forces GC to deterministically verify weak.Pointer cleanup.
	const code = `
declare namespace JSX {
  interface Element {}
  interface IntrinsicElements {
    div: { id?: string };
  }
}
function cleanFn(x: number): number { return x + 1; }
class CleanBox<T> {
  constructor(public v: T) {}
  get(): T { return this.v; }
}
interface Shape {
  /** Non-deprecated doc to exercise aliasDep caching on mapped symbols. */
  prop: number;
}
declare const partialShape: Partial<Shape>;
const callable: { (x: number): number } = (x) => x;
const box = new CleanBox<number>(callable(1));
const out = cleanFn(box.get() + (partialShape.prop ?? 0));
const el = <div id="ok" />;
void out;
void el;
`
	var weakTC weak.Pointer[checker.Checker]
	var weakCache weak.Pointer[noDeprecatedCheckerCache]
	func() {
		rootDir := fixtures.GetRootDir()
		virtualFiles := map[string]string{
			tspath.ResolvePath(rootDir.Dir, "main.tsx"): code,
		}
		fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.tsx")))
		if sf == nil {
			t.Fatal("failed to resolve main.tsx")
		}
		var capturedCache *noDeprecatedCheckerCache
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
						weakTC = weak.Make(ctx.TypeChecker)
						listeners := NoDeprecatedRule.Run(ctx, nil)
						capturedCache = getNoDeprecatedCheckerCache(ctx)
						weakCache = weak.Make(capturedCache)
						return listeners
					},
				}}
			},
		})
		if err != nil {
			t.Fatalf("PrepareLintPlan: %v", err)
		}
		if _, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer:       rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}},
		}); err != nil {
			t.Fatalf("RunLinter: %v", err)
		}

		// Verify all four checker cache tables (including transient/mapped/
		// instantiated symbols and JSX namespaces) were populated in the
		// shard-owned CheckerCache.
		if capturedCache == nil {
			t.Fatal("expected shard-owned checker cache to be bound during lint")
		}
		if len(capturedCache.aliasDep) == 0 ||
			len(capturedCache.typeCallSigs) == 0 || len(capturedCache.typeConstructSigs) == 0 ||
			len(capturedCache.jsxNamespaces) == 0 {
			t.Fatalf("expected all 4 checker cache maps to be populated: aliasDep=%d typeCallSigs=%d typeConstructSigs=%d jsxNamespaces=%d",
				len(capturedCache.aliasDep), len(capturedCache.typeCallSigs), len(capturedCache.typeConstructSigs), len(capturedCache.jsxNamespaces))
		}
		hasTransientOrInstantiated := false
		for sym := range capturedCache.aliasDep {
			if sym.CheckFlags()&(ast.CheckFlagsMapped|ast.CheckFlagsInstantiated|ast.CheckFlagsSynthetic) != 0 {
				hasTransientOrInstantiated = true
				break
			}
		}
		if !hasTransientOrInstantiated {
			t.Fatal("expected aliasDep to include at least one transient/mapped/instantiated symbol")
		}
	}()

	// Drop all strong references and verify GC collects both the checker and
	// the shard-owned cache (zero global maps or retention cycles).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		runtime.Gosched()
		if weakTC.Value() == nil && weakCache.Value() == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("checker or shard cache leaked after GC: weakTCAlive=%v, weakCacheAlive=%v",
		weakTC.Value() != nil, weakCache.Value() != nil)
}

func TestNoDeprecatedHotPathOptimizations(t *testing.T) {
	t.Parallel()

	t.Run("undocumented-local-symbols-do-not-pollute-aliasDep-cache", func(t *testing.T) {
		t.Parallel()
		const code = `
function helper(a: number, b: number): number {
  const sum = a + b;
  return sum;
}
interface Plain {
  x: number;
  y: number;
}
const item: Plain = { x: 1, y: 2 };
const result = helper(item.x, item.y);
void result;
`
		rootDir := fixtures.GetRootDir()
		virtualFiles := map[string]string{
			tspath.ResolvePath(rootDir.Dir, "main.ts"): code,
		}
		fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
		if sf == nil {
			t.Fatal("failed to resolve main.ts")
		}
		var capturedCache *noDeprecatedCheckerCache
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
						listeners := NoDeprecatedRule.Run(ctx, nil)
						capturedCache = getNoDeprecatedCheckerCache(ctx)
						return listeners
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
				Report: func(rule.RuleDiagnostic) { diagCount++ },
			},
		}); err != nil {
			t.Fatalf("RunLinter: %v", err)
		}
		if diagCount != 0 {
			t.Fatalf("expected 0 diagnostics, got %d", diagCount)
		}
		if capturedCache == nil {
			t.Fatal("expected shard-owned checker cache to be bound")
		}
		if len(capturedCache.aliasDep) != 0 {
			t.Fatalf("expected 0 aliasDep entries for undocumented local symbols, got %d", len(capturedCache.aliasDep))
		}
	})

	t.Run("deprecated-comment-with-zero-deprecated-declarations", func(t *testing.T) {
		t.Parallel()
		const code = `
// Note: mentions @deprecated in a plain comment, but declares nothing deprecated.
interface Data {
  alpha: number;
  beta: string;
}
declare const data: Data;
declare const dict: Record<string, string>;
function compute(x: number): number { return x * 2; }
const a = compute(data.alpha);
const b = data['beta'];
const c = dict.alpha;
const d = dict['beta'];
void [a, b, c, d];
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"main.ts": code,
		}, "main.ts", nil)
		if len(diagnostics) != 0 {
			t.Fatalf("expected 0 diagnostics, got %d: %#v", len(diagnostics), diagnostics)
		}
	})

	t.Run("o1-isInsideImport-preserves-import-and-non-import-semantics", func(t *testing.T) {
		t.Parallel()
		const depCode = `
/** @deprecated Use NewDefault. */
export default function OldDefault(): void {}
/** @deprecated Use newNamed. */
export const oldNamed = 1;
/** @deprecated Use NewType. */
export type OldType = { a: number };
export namespace Ns {
  /** @deprecated Use Ns.newVal. */
  export const oldVal = 2;
}
`
		const mainCode = `
import OldDefault, { oldNamed, oldNamed as renamedOld } from './dep';
import * as depNs from './dep';
import type { OldType } from './dep';
import { Ns } from './dep' with { type: 'json' };
import legacyAlias = Ns.oldVal;

/** @deprecated Use nextPath. */
const oldPath = './dep';
export async function load() {
  return import(oldPath);
}
export function useAll(v: OldType) {
  OldDefault();
  return [oldNamed, renamedOld, depNs.oldNamed, legacyAlias, v];
}
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"dep.ts":  depCode,
			"main.ts": mainCode,
		}, "main.ts", nil)

		// ImportDeclaration bindings must NOT be reported; usages outside
		// ImportDeclaration (including ImportEqualsDeclaration `Ns.oldVal`,
		// dynamic `import(oldPath)`, type reference `OldType`, calls, reads,
		// and references to `legacyAlias`) must all report.
		wantCounts := map[string]int{
			"oldVal":      1,
			"oldPath":     1,
			"OldType":     1,
			"OldDefault":  1,
			"oldNamed":    2, // oldNamed + depNs.oldNamed
			"renamedOld":  1,
			"legacyAlias": 1,
		}
		gotCounts := map[string]int{}
		for _, d := range diagnostics {
			lineStart := strings.LastIndex(mainCode[:d.Range.Pos()], "\n") + 1
			lineEndRel := strings.Index(mainCode[d.Range.Pos():], "\n")
			lineEnd := len(mainCode)
			if lineEndRel >= 0 {
				lineEnd = d.Range.Pos() + lineEndRel
			}
			line := strings.TrimSpace(mainCode[lineStart:lineEnd])
			if strings.HasPrefix(line, "import ") && !strings.Contains(line, "=") {
				t.Errorf("unexpected diagnostic inside ImportDeclaration line %q: %#v", line, d.Message)
			}
			gotCounts[mainCode[d.Range.Pos():d.Range.End()]]++
		}
		totalWant := 0
		for _, c := range wantCounts {
			totalWant += c
		}
		if len(diagnostics) != totalWant {
			t.Fatalf("expected %d diagnostics, got %d: counts=%#v diagnostics=%#v", totalWant, len(diagnostics), gotCounts, diagnostics)
		}
		for name, want := range wantCounts {
			if gotCounts[name] != want {
				t.Errorf("target %q count = %d, want %d (all=%#v)", name, gotCounts[name], want, gotCounts)
			}
		}
	})

	t.Run("direct-call-fast-path-handles-clean-overloaded-merged-and-named-fn-expr", func(t *testing.T) {
		t.Parallel()
		const globalsDts = `
declare function ambientClean(x: number): number;
declare function ambientOverloaded(x: number): void;
/** @deprecated Pass a number instead. */
declare function ambientOverloaded(x: string): void;
`
		const mainCode = `
export function exportedClean(x: number): number { return x + 1; }
function localClean(x: number): number { return x + 2; }

function mergedFn(x: number): void { void x; }
namespace mergedFn {
  export const tag = 1;
}

/** @deprecated Pass number. */
function localOverloaded(x: string): void;
function localOverloaded(x: number): void;
function localOverloaded(_x: string | number): void {}

const rec = /** @deprecated Recursive fn expr. */ function deprecatedExpr(n: number): number {
  return n > 0 ? deprecatedExpr(n - 1) : 0;
};

const a = exportedClean(localClean(ambientClean(1)));
mergedFn(1);
ambientOverloaded(1);
ambientOverloaded('old');
localOverloaded(1);
localOverloaded('old');
void [a, rec];
`
		diagnostics := runNoDeprecatedDiagnosticsForFiles(t, map[string]string{
			"globals.d.ts": globalsDts,
			"main.ts":      mainCode,
		}, "main.ts", nil)

		gotCounts := map[string]int{}
		for _, d := range diagnostics {
			gotCounts[mainCode[d.Range.Pos():d.Range.End()]]++
		}
		if len(diagnostics) != 3 ||
			gotCounts["deprecatedExpr"] != 1 ||
			gotCounts["ambientOverloaded"] != 1 ||
			gotCounts["localOverloaded"] != 1 {
			t.Fatalf("expected 3 diagnostics (deprecatedExpr, ambientOverloaded('old'), localOverloaded('old')), got %d: counts=%#v diagnostics=%#v",
				len(diagnostics), gotCounts, diagnostics)
		}
	})

	t.Run("multi-overload-direct-calls-use-typeCallSigs-cache", func(t *testing.T) {
		t.Parallel()
		const code = `
function cleanMulti(x: number): number;
function cleanMulti(x: string): string;
function cleanMulti(x: boolean): boolean;
function cleanMulti(x: number | string | boolean): number | string | boolean {
  return x;
}

const a = cleanMulti(1);
const b = cleanMulti('s');
const c = cleanMulti(true);
void [a, b, c];
`
		rootDir := fixtures.GetRootDir()
		virtualFiles := map[string]string{
			tspath.ResolvePath(rootDir.Dir, "main.ts"): code,
		}
		fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
		if sf == nil {
			t.Fatal("failed to resolve main.ts")
		}
		var capturedCache *noDeprecatedCheckerCache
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
						listeners := NoDeprecatedRule.Run(ctx, nil)
						capturedCache = getNoDeprecatedCheckerCache(ctx)
						return listeners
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
				Report: func(rule.RuleDiagnostic) { diagCount++ },
			},
		}); err != nil {
			t.Fatalf("RunLinter: %v", err)
		}
		if diagCount != 0 {
			t.Fatalf("expected 0 diagnostics, got %d", diagCount)
		}
		if capturedCache == nil || len(capturedCache.typeCallSigs) == 0 {
			t.Fatal("expected multi-overload direct calls to populate checkerCache.typeCallSigs instead of rescanning declarations per call")
		}
	})
}
