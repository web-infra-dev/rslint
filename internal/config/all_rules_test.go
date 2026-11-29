// cspell:ignore fset elts typeinfo

package config

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	tsast "github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/testutil"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// TestAllRules_NilTypeCheckerEarlyReturnImpliesRequiresTypeInfo is the static
// counterpart to TestGapFile_OptionalTypeCheckerRules_DoNotPanic: the panic
// sweep catches rules that crash when handed a nil TypeChecker, but it cannot
// catch rules that *silently* short-circuit to zero diagnostics — those slip
// through gap-file linting in CLI mode (nil checker) and then surface as false
// positives in LSP mode (where typescript-go's project session hands the rule
// an inferred-project TypeChecker that doesn't see `parserOptions.project` lib
// types).
//
// A rule with the shape
//
//	if ctx.TypeChecker == nil { return rule.RuleListeners{} }
//
// inside its Run body is, by definition, useless without type info. It must
// declare RequiresTypeInfo: true so the linter framework filters it out for
// gap files and inferred-project files instead of leaving it silently broken.
//
// The check resolves each registered rule's Run function pointer back to its
// source file via runtime.FuncForPC, then walks that file's AST to inspect
// only the matching FuncLit. This avoids ambiguity for rules registered under
// both bare and plugin-prefixed keys (e.g. `prefer-promise-reject-errors` and
// `@typescript-eslint/prefer-promise-reject-errors`) where both packages
// happen to use the same Go var name (`PreferPromiseRejectErrorsRule`) — a
// var-name-based scan would collapse those into one entry and silently miss
// regressions in one of the two packages.
func TestAllRules_NilTypeCheckerEarlyReturnImpliesRequiresTypeInfo(t *testing.T) {
	catalog := baseRuleCatalog().AllRules()

	// Iterate keys in sorted order so failure output is stable, which keeps
	// CI logs and `go test -run` rerun targets deterministic.
	keys := make([]string, 0, len(catalog))
	for k := range catalog {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parser := newRuleSourceParser()
	var failures []string
	for _, key := range keys {
		impl := catalog[key]
		if impl.RequiresTypeInfo {
			continue
		}
		body, file, err := parser.runBodyFor(impl.Run)
		if err != nil {
			// We require an unambiguous file:line for every registered Run
			// so the static check can never silently skip a rule. If the
			// reflect→AST mapping fails, that's a test bug, not a false
			// negative we should hide.
			t.Fatalf("rule %q: %v", key, err)
		}
		if hasNilTCEarlyReturn(body) {
			failures = append(failures, fmt.Sprintf(
				"%s: rule %q returns rule.RuleListeners{} when ctx.TypeChecker == nil but does not declare RequiresTypeInfo: true",
				file, key,
			))
		}
	}

	if len(failures) > 0 {
		t.Fatalf("rules return rule.RuleListeners{} on nil TypeChecker but do not declare RequiresTypeInfo: true (LSP would still run them with an inferred-project checker, producing false positives that CLI hides):\n  %s",
			strings.Join(failures, "\n  "))
	}
}

const (
	importUtilsImportPath   = "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	programImportPath       = "github.com/web-infra-dev/rslint/internal/program"
	internalPluginsPathRoot = "github.com/web-infra-dev/rslint/internal/plugins/"
	internalRulesPathRoot   = "github.com/web-infra-dev/rslint/internal/rules/"
	testFrameworkPathRoot   = "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

var importUtilsCrossFileFuncs = map[string]struct{}{
	"FindExport":                  {},
	"GetExportMap":                {},
	"GetLocalExportNames":         {},
	"HasCommonJSNamespaceDefault": {},
	"HasDefaultExport":            {},
	"HasExport":                   {},
	"IndexFor":                    {},
	"MayHaveExport":               {},
	"MayHaveNamespaceExport":      {},
}

var importUtilsSingleFileFuncs = map[string]struct{}{
	"CommonJSRequireSource":    {},
	"FileExtensions":           {},
	"HasAuthoredModuleView":    {},
	"HasDefaultOnlyModuleView": {},
	"IsNodeBuiltinSpecifier":   {},
	"IsScopedModuleSpecifier":  {},
	"LiteralModuleSource":      {},
	"MemberReceiverNames":      {},
	"NewImportResolver":        {},
	"NewPathGroupMatcher":      {},
	"NodeVersion":              {},
	"SettingsFor":              {},
	"VisitModules":             {},
}

var programCrossFileMethods = map[string]struct{}{
	"GetSourceFile":                  {},
	"GetSourceFileForResolvedModule": {},
	"ModuleGraph":                    {},
	"PackageNamesForSourceFile":      {},
	"ResolveModule":                  {},
	"ResolveModuleNameAt":            {},
	"RootFileNames":                  {},
	"SourceFiles":                    {},
}

func unquoteImportPath(spec *ast.ImportSpec) string {
	unquoted, err := strconv.Unquote(spec.Path.Value)
	if err != nil {
		return strings.Trim(spec.Path.Value, "\"`")
	}
	return unquoted
}

func unwrapParens(expr ast.Expr) ast.Expr {
	for {
		paren, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = paren.X
	}
}

type lexBindingKind uint8

const (
	lexBindingOther lexBindingKind = iota
	lexBindingPkgImport
	lexBindingProgram
)

type lexBinding struct {
	kind       lexBindingKind
	importPath string
}

type lexScope struct {
	parent  *lexScope
	entries map[string]*lexBinding
}

func (s *lexScope) child() *lexScope {
	return &lexScope{parent: s}
}

func (s *lexScope) lookup(name string) *lexBinding {
	for cur := s; cur != nil; cur = cur.parent {
		if b, ok := cur.entries[name]; ok {
			return b
		}
	}
	return nil
}

func (s *lexScope) snapshot() *lexScope {
	flat := make(map[string]*lexBinding)
	for cur := s; cur != nil; cur = cur.parent {
		for name, b := range cur.entries {
			if _, exists := flat[name]; !exists {
				flat[name] = b
			}
		}
	}
	return &lexScope{entries: flat}
}

func (s *lexScope) declare(name string, kind lexBindingKind) *lexBinding {
	if name == "" || name == "_" {
		return nil
	}
	if s.entries == nil {
		s.entries = make(map[string]*lexBinding)
	}
	b := &lexBinding{kind: kind}
	s.entries[name] = b
	return b
}

func (s *lexScope) declareImport(name, importPath string) {
	if b := s.declare(name, lexBindingPkgImport); b != nil {
		b.importPath = importPath
	}
}

func (s *lexScope) shortDecl(name string, isProg bool) {
	if name == "" || name == "_" {
		return
	}
	if existing, inBlock := s.entries[name]; inBlock {
		if isProg && existing.kind != lexBindingPkgImport {
			existing.kind = lexBindingProgram
		}
		return
	}
	kind := lexBindingOther
	if isProg {
		kind = lexBindingProgram
	}
	s.declare(name, kind)
}

func (s *lexScope) assign(name string, isProg bool) {
	if !isProg || name == "" || name == "_" {
		return
	}
	if b := s.lookup(name); b != nil && b.kind != lexBindingPkgImport {
		b.kind = lexBindingProgram
	}
}

func findDirectCrossFileCall(parsed *ast.File) string {
	pkgScope := &lexScope{}
	fileScope := pkgScope.child()
	for _, spec := range parsed.Imports {
		importPath := unquoteImportPath(spec)
		if spec.Name != nil {
			if spec.Name.Name == "." && (importPath == importUtilsImportPath || importPath == programImportPath) {
				return "dot-import of " + importPath
			}
			if spec.Name.Name != "_" && spec.Name.Name != "." {
				fileScope.declareImport(spec.Name.Name, importPath)
			}
			continue
		}
		fileScope.declareImport(path.Base(importPath), importPath)
	}

	safeResolveCalls := make(map[*ast.CallExpr]struct{})
	ast.Inspect(parsed, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			if len(node.Rhs) == 1 && len(node.Lhs) == 3 {
				if call, ok := unwrapParens(node.Rhs[0]).(*ast.CallExpr); ok {
					if ident, ok := unwrapParens(node.Lhs[1]).(*ast.Ident); ok && ident.Name == "_" {
						safeResolveCalls[call] = struct{}{}
					}
				}
			}
		case *ast.ValueSpec:
			if len(node.Values) == 1 && len(node.Names) == 3 && node.Names[1].Name == "_" {
				if call, ok := unwrapParens(node.Values[0]).(*ast.CallExpr); ok {
					safeResolveCalls[call] = struct{}{}
				}
			}
		}
		return true
	})

	isImportedPkgIdent := func(id *ast.Ident, scope *lexScope) (string, bool) {
		b := scope.lookup(id.Name)
		if b == nil || b.kind != lexBindingPkgImport {
			return "", false
		}
		return b.importPath, true
	}

	isProgramType := func(expr ast.Expr, scope *lexScope) bool {
		expr = unwrapParens(expr)
		if star, ok := expr.(*ast.StarExpr); ok {
			expr = unwrapParens(star.X)
		}
		sel, ok := expr.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Program" {
			return false
		}
		pkgIdent, ok := unwrapParens(sel.X).(*ast.Ident)
		if !ok {
			return false
		}
		importPath, isPkg := isImportedPkgIdent(pkgIdent, scope)
		return isPkg && importPath == programImportPath
	}

	isDirectProgramExpr := func(expr ast.Expr, scope *lexScope) bool {
		switch e := unwrapParens(expr).(type) {
		case *ast.Ident:
			b := scope.lookup(e.Name)
			return b != nil && b.kind == lexBindingProgram
		case *ast.SelectorExpr:
			if id, ok := unwrapParens(e.X).(*ast.Ident); ok {
				if _, isPkg := isImportedPkgIdent(id, scope); isPkg {
					return false
				}
			}
			return e.Sel.Name == "Program"
		case *ast.CallExpr:
			if len(e.Args) != 0 {
				return false
			}
			sel, ok := unwrapParens(e.Fun).(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Program" {
				return false
			}
			if id, ok := unwrapParens(sel.X).(*ast.Ident); ok {
				if _, isPkg := isImportedPkgIdent(id, scope); isPkg {
					return false
				}
			}
			return true
		case *ast.TypeAssertExpr:
			return e.Type != nil && isProgramType(e.Type, scope)
		}
		return false
	}

	isRHSProgramAt := func(index, lhsCount int, rhs []ast.Expr, scope *lexScope) bool {
		if len(rhs) == lhsCount {
			return isDirectProgramExpr(rhs[index], scope)
		}
		if index == 0 && lhsCount == 2 && len(rhs) == 1 {
			ta, ok := unwrapParens(rhs[0]).(*ast.TypeAssertExpr)
			return ok && ta.Type != nil && isProgramType(ta.Type, scope)
		}
		return false
	}

	for _, decl := range parsed.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name != nil && d.Name.Name != "init" {
				pkgScope.declare(d.Name.Name, lexBindingOther)
			}
		case *ast.GenDecl:
			switch d.Tok {
			case token.VAR, token.CONST:
				for _, s := range d.Specs {
					if vs, ok := s.(*ast.ValueSpec); ok {
						for _, id := range vs.Names {
							pkgScope.declare(id.Name, lexBindingOther)
						}
					}
				}
			case token.TYPE:
				for _, s := range d.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok && ts.Name != nil {
						pkgScope.declare(ts.Name.Name, lexBindingOther)
					}
				}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, decl := range parsed.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, s := range gen.Specs {
				vs, ok := s.(*ast.ValueSpec)
				if !ok {
					continue
				}
				explicitProg := isProgramType(vs.Type, fileScope)
				for i, id := range vs.Names {
					b := pkgScope.lookup(id.Name)
					if b == nil || b.kind == lexBindingProgram {
						continue
					}
					if explicitProg || isRHSProgramAt(i, len(vs.Names), vs.Values, fileScope) {
						b.kind = lexBindingProgram
						changed = true
					}
				}
			}
		}
	}

	declareFields := func(fields *ast.FieldList, typeScope, dstScope *lexScope) {
		if fields == nil {
			return
		}
		type pending struct {
			name string
			kind lexBindingKind
		}
		var bindings []pending
		for _, field := range fields.List {
			kind := lexBindingOther
			if isProgramType(field.Type, typeScope) {
				kind = lexBindingProgram
			}
			for _, id := range field.Names {
				bindings = append(bindings, pending{name: id.Name, kind: kind})
			}
		}
		for _, p := range bindings {
			dstScope.declare(p.name, p.kind)
		}
	}

	declareTypeParams := func(fields *ast.FieldList, dstScope *lexScope) {
		if fields == nil {
			return
		}
		for _, field := range fields.List {
			for _, id := range field.Names {
				dstScope.declare(id.Name, lexBindingOther)
			}
		}
	}

	hit := ""
	var deferredClosures []func()
	var scan func(n ast.Node, scope *lexScope)
	scan = func(n ast.Node, scope *lexScope) {
		if n == nil || hit != "" {
			return
		}
		switch node := n.(type) {
		case *ast.FuncDecl:
			sigScope := scope.child()
			if node.Recv != nil && len(node.Recv.List) > 0 {
				recvType := unwrapParens(node.Recv.List[0].Type)
				if star, ok := recvType.(*ast.StarExpr); ok {
					recvType = unwrapParens(star.X)
				}
				switch rt := recvType.(type) {
				case *ast.IndexExpr:
					if id, ok := unwrapParens(rt.Index).(*ast.Ident); ok {
						sigScope.declare(id.Name, lexBindingOther)
					}
				case *ast.IndexListExpr:
					for _, idx := range rt.Indices {
						if id, ok := unwrapParens(idx).(*ast.Ident); ok {
							sigScope.declare(id.Name, lexBindingOther)
						}
					}
				}
			}
			if node.Type != nil {
				declareTypeParams(node.Type.TypeParams, sigScope)
			}
			fnScope := sigScope.child()
			declareFields(node.Recv, sigScope, fnScope)
			if node.Type != nil {
				declareFields(node.Type.Params, sigScope, fnScope)
				declareFields(node.Type.Results, sigScope, fnScope)
			}
			if node.Body != nil {
				for _, stmt := range node.Body.List {
					scan(stmt, fnScope)
				}
			}
		case *ast.FuncLit:
			captured := scope.snapshot()
			fnScope := captured.child()
			if node.Type != nil {
				declareFields(node.Type.Params, captured, fnScope)
				declareFields(node.Type.Results, captured, fnScope)
			}
			if node.Body != nil {
				body := node.Body
				deferredClosures = append(deferredClosures, func() {
					for _, stmt := range body.List {
						scan(stmt, fnScope)
					}
				})
			}
		case *ast.BlockStmt:
			blockScope := scope.child()
			for _, stmt := range node.List {
				scan(stmt, blockScope)
			}
		case *ast.IfStmt:
			ifScope := scope.child()
			scan(node.Init, ifScope)
			scan(node.Cond, ifScope)
			scan(node.Body, ifScope)
			scan(node.Else, ifScope)
		case *ast.ForStmt:
			forScope := scope.child()
			scan(node.Init, forScope)
			scan(node.Cond, forScope)
			scan(node.Post, forScope)
			scan(node.Body, forScope)
		case *ast.RangeStmt:
			scan(node.X, scope)
			rangeScope := scope.child()
			if node.Tok == token.DEFINE {
				if id, ok := unwrapParens(node.Key).(*ast.Ident); ok {
					rangeScope.shortDecl(id.Name, false)
				}
				if id, ok := unwrapParens(node.Value).(*ast.Ident); ok {
					rangeScope.shortDecl(id.Name, false)
				}
			} else {
				scan(node.Key, rangeScope)
				scan(node.Value, rangeScope)
			}
			scan(node.Body, rangeScope)
		case *ast.SwitchStmt:
			switchScope := scope.child()
			scan(node.Init, switchScope)
			scan(node.Tag, switchScope)
			if node.Body != nil {
				for _, stmt := range node.Body.List {
					scan(stmt, switchScope)
				}
			}
		case *ast.CaseClause:
			for _, expr := range node.List {
				scan(expr, scope)
			}
			caseScope := scope.child()
			for _, stmt := range node.Body {
				scan(stmt, caseScope)
			}
		case *ast.CommClause:
			commScope := scope.child()
			scan(node.Comm, commScope)
			for _, stmt := range node.Body {
				scan(stmt, commScope)
			}
		case *ast.TypeSwitchStmt:
			tsScope := scope.child()
			scan(node.Init, tsScope)
			var switchVar string
			if assign, ok := node.Assign.(*ast.AssignStmt); ok && assign.Tok == token.DEFINE && len(assign.Lhs) == 1 {
				for _, rhs := range assign.Rhs {
					scan(rhs, tsScope)
				}
				if id, ok := unwrapParens(assign.Lhs[0]).(*ast.Ident); ok && id.Name != "_" {
					switchVar = id.Name
				}
			} else {
				scan(node.Assign, tsScope)
			}
			if node.Body != nil {
				for _, stmt := range node.Body.List {
					clause, ok := stmt.(*ast.CaseClause)
					if !ok {
						scan(stmt, tsScope)
						continue
					}
					for _, expr := range clause.List {
						scan(expr, tsScope)
					}
					caseScope := tsScope.child()
					if switchVar != "" {
						kind := lexBindingOther
						if len(clause.List) == 1 && isProgramType(clause.List[0], tsScope) {
							kind = lexBindingProgram
						}
						caseScope.declare(switchVar, kind)
					}
					for _, bodyStmt := range clause.Body {
						scan(bodyStmt, caseScope)
					}
				}
			}
		case *ast.GenDecl:
			switch node.Tok {
			case token.VAR:
				for _, s := range node.Specs {
					vs, ok := s.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, val := range vs.Values {
						scan(val, scope)
					}
					explicitProg := isProgramType(vs.Type, scope)
					progFlags := make([]bool, len(vs.Names))
					for i := range vs.Names {
						progFlags[i] = explicitProg || isRHSProgramAt(i, len(vs.Names), vs.Values, scope)
					}
					for i, id := range vs.Names {
						kind := lexBindingOther
						if progFlags[i] {
							kind = lexBindingProgram
						}
						scope.declare(id.Name, kind)
					}
				}
			case token.CONST:
				for _, s := range node.Specs {
					vs, ok := s.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, val := range vs.Values {
						scan(val, scope)
					}
					for _, id := range vs.Names {
						scope.declare(id.Name, lexBindingOther)
					}
				}
			case token.TYPE:
				for _, s := range node.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok && ts.Name != nil {
						scope.declare(ts.Name.Name, lexBindingOther)
					}
				}
			}
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if _, isIdent := unwrapParens(lhs).(*ast.Ident); !isIdent {
					scan(lhs, scope)
				}
			}
			for _, rhs := range node.Rhs {
				scan(rhs, scope)
			}
			progFlags := make([]bool, len(node.Lhs))
			for i := range node.Lhs {
				progFlags[i] = isRHSProgramAt(i, len(node.Lhs), node.Rhs, scope)
			}
			for i, lhs := range node.Lhs {
				id, ok := unwrapParens(lhs).(*ast.Ident)
				if !ok {
					continue
				}
				if node.Tok == token.DEFINE {
					scope.shortDecl(id.Name, progFlags[i])
				} else {
					scope.assign(id.Name, progFlags[i])
				}
			}
		case *ast.CallExpr:
			scan(node.Fun, scope)
			for _, arg := range node.Args {
				scan(arg, scope)
			}
			if hit != "" {
				return
			}
			sel, ok := unwrapParens(node.Fun).(*ast.SelectorExpr)
			if !ok {
				return
			}
			if id, isIdent := unwrapParens(sel.X).(*ast.Ident); isIdent {
				b := scope.lookup(id.Name)
				if b == nil || b.kind != lexBindingProgram {
					if b != nil && b.kind == lexBindingPkgImport && b.importPath == importUtilsImportPath {
						if _, cross := importUtilsCrossFileFuncs[sel.Sel.Name]; cross {
							hit = "import/utils." + sel.Sel.Name
						}
					}
					return
				}
			}
			if _, cross := programCrossFileMethods[sel.Sel.Name]; !cross || !isDirectProgramExpr(sel.X, scope) {
				return
			}
			if sel.Sel.Name == "ResolveModule" || sel.Sel.Name == "ResolveModuleNameAt" {
				if _, discardedTarget := safeResolveCalls[node]; discardedTarget {
					return
				}
			}
			hit = "Program." + sel.Sel.Name
		default:
			ast.Inspect(node, func(child ast.Node) bool {
				if child == nil || hit != "" {
					return false
				}
				if child == node {
					return true
				}
				scan(child, scope)
				return false
			})
		}
	}

	for _, decl := range parsed.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			scan(d, fileScope)
		case *ast.GenDecl:
			if d.Tok == token.VAR || d.Tok == token.CONST {
				for _, s := range d.Specs {
					if vs, ok := s.(*ast.ValueSpec); ok {
						for _, val := range vs.Values {
							scan(val, fileScope)
						}
					}
				}
			}
		}
	}
	for i := 0; i < len(deferredClosures) && hit == ""; i++ {
		deferredClosures[i]()
	}
	return hit
}

func assertImportUtilsExportedFuncsClassified(t *testing.T, sourceParser *ruleSourceParser) {
	t.Helper()
	if sourceParser.moduleRoot == "" {
		t.Fatal("could not locate module root to audit internal/plugins/import/utils")
	}
	importUtilsDir := filepath.Join(sourceParser.moduleRoot, "internal", "plugins", "import", "utils")
	entries, err := os.ReadDir(importUtilsDir)
	if err != nil {
		t.Fatalf("read %s: %v", importUtilsDir, err)
	}
	var unclassified []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		parsed, parseErr := sourceParser.parseFile(filepath.Join(importUtilsDir, entry.Name()))
		if parseErr != nil {
			t.Fatalf("parse %s: %v", entry.Name(), parseErr)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !ast.IsExported(fn.Name.Name) {
				continue
			}
			_, isCross := importUtilsCrossFileFuncs[fn.Name.Name]
			_, isSingle := importUtilsSingleFileFuncs[fn.Name.Name]
			if !isCross && !isSingle {
				unclassified = append(unclassified, fmt.Sprintf("%s:%s", entry.Name(), fn.Name.Name))
			}
		}
	}
	if len(unclassified) > 0 {
		sort.Strings(unclassified)
		t.Fatalf("exported functions in internal/plugins/import/utils must be classified in importUtilsCrossFileFuncs or importUtilsSingleFileFuncs: %v", unclassified)
	}
}

// TestAllRules_CrossFileProgramQueriesDeclareRequiresCrossFileAST statically
// checks directly recognizable cross-file AST and module-graph calls across
// non-type-aware rules that have not declared RequiresCrossFileAST: true.
func TestAllRules_CrossFileProgramQueriesDeclareRequiresCrossFileAST(t *testing.T) {
	catalog := baseRuleCatalog().AllRules()
	keys := make([]string, 0, len(catalog))
	for k := range catalog {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	sourceParser := newRuleSourceParser()
	assertImportUtilsExportedFuncsClassified(t, sourceParser)

	type dirScan struct {
		selector string
		file     string
	}
	scannedDirs := make(map[string]dirScan)
	visitedInChain := make(map[string]bool)

	var scanDir func(pkgDir string) dirScan
	scanDir = func(pkgDir string) dirScan {
		if hit, cached := scannedDirs[pkgDir]; cached {
			return hit
		}
		if visitedInChain[pkgDir] {
			return dirScan{}
		}
		visitedInChain[pkgDir] = true
		defer delete(visitedInChain, pkgDir)

		var helperDirs []string
		seenHelperDirs := make(map[string]struct{})
		var hit dirScan

		entries, err := os.ReadDir(pkgDir)
		if err != nil {
			t.Fatalf("read rule package %s: %v", pkgDir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			fullPath := filepath.Join(pkgDir, entry.Name())
			parsed, parseErr := sourceParser.parseFile(fullPath)
			if parseErr != nil {
				t.Fatalf("parse %s: %v", fullPath, parseErr)
			}
			if hit.selector == "" {
				if found := findDirectCrossFileCall(parsed); found != "" {
					hit = dirScan{selector: found, file: fullPath}
				}
			}
			if sourceParser.modulePath != "" && sourceParser.moduleRoot != "" {
				for _, spec := range parsed.Imports {
					importPath := unquoteImportPath(spec)
					if importPath == importUtilsImportPath {
						continue
					}
					if !strings.HasPrefix(importPath, internalPluginsPathRoot) &&
						!strings.HasPrefix(importPath, internalRulesPathRoot) &&
						!strings.HasPrefix(importPath, testFrameworkPathRoot) {
						continue
					}
					rel := strings.TrimPrefix(importPath, sourceParser.modulePath+"/")
					depDir := filepath.Join(sourceParser.moduleRoot, filepath.FromSlash(rel))
					if _, seen := seenHelperDirs[depDir]; !seen {
						seenHelperDirs[depDir] = struct{}{}
						helperDirs = append(helperDirs, depDir)
					}
				}
			}
		}
		if hit.selector == "" {
			sort.Strings(helperDirs)
			for _, depDir := range helperDirs {
				if depHit := scanDir(depDir); depHit.selector != "" {
					hit = depHit
					break
				}
			}
		}
		scannedDirs[pkgDir] = hit
		return hit
	}

	var failures []string
	for _, key := range keys {
		impl := catalog[key]
		if impl.RequiresTypeInfo || impl.RequiresCrossFileAST {
			continue
		}
		_, ruleFile, err := sourceParser.runBodyFor(impl.Run)
		if err != nil {
			t.Fatalf("rule %q: %v", key, err)
		}
		hit := scanDir(filepath.Dir(ruleFile))
		if hit.selector == "" && sourceParser.moduleRoot != "" {
			if pluginName, ruleShort, hasPrefix := strings.Cut(key, "/"); hasPrefix {
				wrapperDir := filepath.Join(
					sourceParser.moduleRoot,
					"internal",
					"plugins",
					strings.TrimPrefix(pluginName, "@"),
					"rules",
					strings.ReplaceAll(ruleShort, "-", "_"),
				)
				if wrapperDir != filepath.Dir(ruleFile) {
					if info, statErr := os.Stat(wrapperDir); statErr == nil && info.IsDir() {
						hit = scanDir(wrapperDir)
					}
				}
			}
		}
		if hit.selector != "" {
			failures = append(failures, fmt.Sprintf(
				"%s: rule %q calls cross-file API %q without declaring RequiresCrossFileAST: true",
				hit.file, key, hit.selector,
			))
		}
	}

	if len(failures) > 0 {
		t.Fatalf("non-type-aware rules access sibling SourceFile ASTs without RequiresCrossFileAST: true:\n  %s",
			strings.Join(failures, "\n  "))
	}
}

func TestFindDirectCrossFileCall_LexicalShadowing(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "inner-if-program-does-not-leak-to-outer-collection",
			src: `package sample
func run(ctx ruleCtx, localFiles collection) {
	files := localFiles
	if files := ctx.Program(); files != nil {
		_ = files.CurrentDirectory()
	}
	_ = files.SourceFiles()
}`,
			want: "",
		},
		{
			name: "inner-if-program-cross-file-call-detected",
			src: `package sample
func run(ctx ruleCtx, localFiles collection) {
	files := localFiles
	if files := ctx.Program(); files != nil {
		_ = files.SourceFiles()
	}
}`,
			want: "Program.SourceFiles",
		},
		{
			name: "inner-if-shadow-does-not-clear-outer-program-param",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/program"
func check(p *program.Program, localCol *collection) {
	if p := localCol; p != nil {
		_ = p.SourceFiles()
	}
	_ = p.GetSourceFile("sibling.ts")
}`,
			want: "Program.GetSourceFile",
		},
		{
			name: "block-shadow-of-program-param-with-local-collection",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/program"
func check(p *program.Program, localCol collection) {
	_ = p.CurrentDirectory()
	{
		p := localCol
		_ = p.SourceFiles()
	}
}`,
			want: "",
		},
		{
			name: "local-var-shadowing-import-utils-pkg",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
func check(localHelper helper) {
	{
		utils := localHelper
		_ = utils.FindExport()
	}
	_ = utils.HasExport()
}`,
			want: "import/utils.HasExport",
		},
		{
			name: "unresolved-cross-file-identifier-is-not-guessed",
			src: `package sample
func check() {
	_ = otherFileCollection.SourceFiles()
}`,
			want: "",
		},
		{
			name: "type-switch-program-assignment-does-not-leak-to-sibling-case",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/program"
func check(ctx ruleCtx, v any) {
	switch x := v.(type) {
	case *program.Program:
		if x == nil {
			x = ctx.Program()
		}
		_ = x.CurrentDirectory()
	case collection:
		_ = x.SourceFiles()
	}
}`,
			want: "",
		},
		{
			name: "type-switch-program-case-propagates-local-alias",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/program"
func check(v any) {
	switch x := v.(type) {
	case *program.Program:
		p := x
		_ = p.SourceFiles()
	}
}`,
			want: "Program.SourceFiles",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := parser.ParseFile(token.NewFileSet(), "sample.go", tc.src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse snippet: %v", err)
			}
			if got := findDirectCrossFileCall(parsed); got != tc.want {
				t.Fatalf("findDirectCrossFileCall() = %q, want %q", got, tc.want)
			}
		})
	}
}

// ruleSourceParser maps a rule's runtime Run function back to its source-tree
// FuncLit body, caching parsed files so the cost stays at one parse per Go
// source file regardless of how many rules live in it.
type ruleSourceParser struct {
	fset  *token.FileSet
	files map[string]*ast.File
	// modulePath and moduleRoot translate the import-path-rooted file names
	// that -trimpath builds report back into on-disk paths; both are empty
	// when the module root could not be located.
	modulePath string
	moduleRoot string
}

func newRuleSourceParser() *ruleSourceParser {
	modulePath, moduleRoot := findModule()
	return &ruleSourceParser{
		fset:       token.NewFileSet(),
		files:      make(map[string]*ast.File),
		modulePath: modulePath,
		moduleRoot: moduleRoot,
	}
}

// findModule walks up from the test's working directory (the package source
// directory, per `go test`) to the enclosing go.mod, returning its module path
// and the directory holding it. Both are empty if no go.mod is found.
func findModule() (modulePath, moduleRoot string) {
	dir, err := os.Getwd()
	if err != nil {
		return "", ""
	}
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			return modulePathFromGoMod(string(data)), dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ""
		}
		dir = parent
	}
}

func modulePathFromGoMod(contents string) string {
	for line := range strings.SplitSeq(contents, "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "module" {
			return strings.Trim(fields[1], `"`)
		}
	}
	return ""
}

// resolveSourcePath maps the file name runtime reports for a function to a path
// that can be opened. Ordinary builds report absolute paths; -trimpath builds
// report the file's import path instead (`<module path>/internal/...`), which
// only resolves once the module path prefix is swapped for the module root.
func (p *ruleSourceParser) resolveSourcePath(file string) (string, error) {
	if filepath.IsAbs(file) {
		return file, nil
	}
	if p.modulePath == "" || p.moduleRoot == "" {
		return "", fmt.Errorf("cannot resolve trimmed path %s: no enclosing go.mod found", file)
	}
	rel, ok := strings.CutPrefix(path.Clean(filepath.ToSlash(file)), p.modulePath+"/")
	if !ok {
		return "", fmt.Errorf("cannot resolve trimmed path %s: not inside module %s", file, p.modulePath)
	}
	return filepath.Join(p.moduleRoot, filepath.FromSlash(rel)), nil
}

// runBodyFor returns the *ast.BlockStmt of the FuncLit registered as a rule's
// Run, plus the source file path. It uses runtime.FuncForPC on the function
// pointer to resolve (file, entry-line), then locates the innermost FuncLit
// in the parsed file whose body brackets contain that line.
func (p *ruleSourceParser) runBodyFor(run any) (*ast.BlockStmt, string, error) {
	rv := reflect.ValueOf(run)
	if !rv.IsValid() || rv.Kind() != reflect.Func {
		return nil, "", errors.New("Run is not a function value")
	}
	pc := rv.Pointer()
	fn := runtime.FuncForPC(pc)
	if fn == nil {
		return nil, "", errors.New("runtime.FuncForPC returned nil for Run pointer")
	}
	// fn.Entry() is the function's entry PC; FileLine on the entry typically
	// reports the line of the function declaration's opening brace. That's
	// inside the FuncLit body's range, which is what we want.
	file, line := fn.FileLine(fn.Entry())
	if file == "" {
		return nil, "", errors.New("FileLine returned empty file for Run pointer")
	}
	file, err := p.resolveSourcePath(file)
	if err != nil {
		return nil, "", err
	}
	parsed, err := p.parseFile(file)
	if err != nil {
		return nil, file, err
	}
	body := findFuncLitBodyAtLine(p.fset, parsed, line)
	if body == nil {
		return nil, file, fmt.Errorf("could not locate FuncLit at %s:%d", file, line)
	}
	return body, file, nil
}

func (p *ruleSourceParser) parseFile(path string) (*ast.File, error) {
	if cached, ok := p.files[path]; ok {
		return cached, nil
	}
	f, err := parser.ParseFile(p.fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	p.files[path] = f
	return f, nil
}

// findFuncLitBodyAtLine walks the file and returns the body of the smallest
// function-like node whose body brackets contain the given line. Both
// FuncLits (used for inline `Run: func(...) {...}`) and FuncDecls (used for
// `Run: run` references to a top-level function) are considered. Smallest-wins
// because outer Run bodies can themselves contain inner FuncLits (listener
// closures); we want the outer Run.
func findFuncLitBodyAtLine(fset *token.FileSet, file *ast.File, line int) *ast.BlockStmt {
	var found *ast.BlockStmt
	var foundSpan int
	consider := func(body *ast.BlockStmt) {
		if body == nil {
			return
		}
		startLine := fset.Position(body.Lbrace).Line
		endLine := fset.Position(body.Rbrace).Line
		if line < startLine || line > endLine {
			return
		}
		span := endLine - startLine
		if found == nil || span < foundSpan {
			found = body
			foundSpan = span
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.FuncLit:
			consider(v.Body)
		case *ast.FuncDecl:
			consider(v.Body)
		}
		return true
	})
	return found
}

// hasNilTCEarlyReturn returns true if any statement in the function body is
// `if ctx.TypeChecker == nil { return rule.RuleListeners{} }` (or the same
// shape with `return nil`). The check is conservative: it only inspects
// top-level statements of Run, since that's the documented "useless without
// TC" pattern. Helpers that nil-guard internally are intentionally allowed.
func hasNilTCEarlyReturn(body *ast.BlockStmt) bool {
	for _, stmt := range body.List {
		ifStmt, ok := stmt.(*ast.IfStmt)
		if !ok {
			continue
		}
		if !isNilTCComparison(ifStmt.Cond) {
			continue
		}
		if returnsEmptyListeners(ifStmt.Body) {
			return true
		}
	}
	return false
}

func isNilTCComparison(expr ast.Expr) bool {
	bin, ok := expr.(*ast.BinaryExpr)
	if !ok || bin.Op != token.EQL {
		return false
	}
	// Match `ctx.TypeChecker == nil` (in either order).
	matchesField := func(e ast.Expr) bool {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "TypeChecker" {
			return false
		}
		x, ok := sel.X.(*ast.Ident)
		return ok && x.Name == "ctx"
	}
	matchesNil := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == "nil"
	}
	return (matchesField(bin.X) && matchesNil(bin.Y)) ||
		(matchesField(bin.Y) && matchesNil(bin.X))
}

func returnsEmptyListeners(body *ast.BlockStmt) bool {
	if len(body.List) == 0 {
		return false
	}
	ret, ok := body.List[0].(*ast.ReturnStmt)
	if !ok {
		return false
	}
	if len(ret.Results) == 0 {
		return false
	}
	switch r := ret.Results[0].(type) {
	case *ast.Ident:
		return r.Name == "nil"
	case *ast.CompositeLit:
		// rule.RuleListeners{}
		sel, ok := r.Type.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		if sel.Sel.Name != "RuleListeners" {
			return false
		}
		x, ok := sel.X.(*ast.Ident)
		return ok && x.Name == "rule" && len(r.Elts) == 0
	}
	return false
}

// TestAllRules_DeclaredSchemasCompile compiles every registered rule's
// declared options schema. Schemas compile lazily at first use (so a bad
// schema would otherwise only surface when its rule is enabled by some
// user's config); this sweep front-loads that failure into CI, playing the
// role a MustCompile-at-init would — without making every rslint process pay
// startup compilation for hundreds of schemas.
//
// It also enforces that every registered rule declares a schema. Only
// ESLint-plugin placeholder rules run without one — the Node worker's own
// ESLint validates their options.
func TestAllRules_DeclaredSchemasCompile(t *testing.T) {
	for name, ruleImpl := range baseRuleCatalog().AllRules() {
		if ruleImpl.IsEslintPluginRule {
			continue
		}
		if ruleImpl.Schema == nil {
			t.Errorf("rule %s declares no options schema; every registered rule must declare one", name)
			continue
		}
		if _, err := ruleImpl.Schema.Compile(); err != nil {
			t.Errorf("rule %s: options schema failed to compile: %v", name, err)
		}
	}
}

// TestAllRules_SilentOnNilTypeCheckerImpliesRequiresTypeInfo is the runtime
// counterpart to TestAllRules_NilTypeCheckerEarlyReturnImpliesRequiresTypeInfo.
//
// The static check matches `if ctx.TypeChecker == nil { return RuleListeners{} }`
// at the top of Run. Some rules instead push the nil-TC gate into a helper
// (e.g. no-obj-calls's checkCallee, no-const-assign's checkIdentifierWrite,
// no-use-before-define's checkIdentifier)
// — every listener funnels through that helper, so the rule emits zero
// diagnostics without TC even though Run itself is unguarded.
//
// This test runs each rule on a fixture *known to trigger it* under two
// configurations:
//
//  1. The rule's normal Run with a real, non-nil TypeChecker — must produce
//     ≥1 diagnostic (proves the fixture is correct and the rule actually
//     fires).
//  2. The same fixture but with `ctx.TypeChecker` forcibly set to nil before
//     calling Run — if the rule emits 0 diagnostics here while emitting ≥1
//     above, the rule is silently broken in CLI gap-file mode and would also
//     misbehave in LSP inferred-project mode, so it MUST declare
//     RequiresTypeInfo: true.
//
// Adding a new rule to this table is the regression guard: if you write a
// rule whose logic is meaningless without a TypeChecker, this test forces you
// to declare the flag.
func TestAllRules_SilentOnNilTypeCheckerImpliesRequiresTypeInfo(t *testing.T) {
	catalog := baseRuleCatalog().AllRules()

	cases := []struct {
		ruleKey  string
		fileName string
		source   string
	}{
		{
			ruleKey:  "no-undef",
			fileName: "no-undef.ts",
			source:   `someUndefinedThing();`,
		},
		{
			ruleKey:  "no-obj-calls",
			fileName: "no-obj-calls.ts",
			source:   `Math();`,
		},
		{
			ruleKey:  "no-const-assign",
			fileName: "no-const-assign.ts",
			source:   `const x = 1; x = 2;`,
		},
		{
			ruleKey:  "no-ex-assign",
			fileName: "no-ex-assign.ts",
			source:   `try { throw 1; } catch (e) { e = 2; }`,
		},
		{
			ruleKey:  "prefer-const",
			fileName: "prefer-const.ts",
			source:   `let neverReassigned = 1; console.log(neverReassigned);`,
		},
		{
			ruleKey:  "no-unmodified-loop-condition",
			fileName: "no-unmodified-loop-condition.ts",
			source:   `let n = 1; while (n < 10) { console.log(n); }`,
		},
		{
			ruleKey:  "no-loop-func",
			fileName: "no-loop-func.ts",
			source:   `for (var i = 0; i < 3; i++) { setTimeout(function() { console.log(i); }); }`,
		},
		{
			ruleKey:  "@typescript-eslint/no-use-before-define",
			fileName: "no-use-before-define.ts",
			source:   `useBefore(); function useBefore() {}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.ruleKey, func(t *testing.T) {
			impl, ok := catalog[tc.ruleKey]
			if !ok {
				t.Fatalf("rule %q is not registered", tc.ruleKey)
			}

			withTC := countDiagnosticsForRule(t, tc.fileName, tc.source, impl, true)
			if withTC == 0 {
				t.Fatalf("fixture for %q produced 0 diagnostics with a real TypeChecker; the test fixture is wrong (it must trigger the rule so the without-TC comparison is meaningful)", tc.ruleKey)
			}

			withoutTC := countDiagnosticsForRule(t, tc.fileName, tc.source, impl, false)
			if withoutTC == 0 && !impl.RequiresTypeInfo {
				t.Fatalf("rule %q emits %d diagnostics with TypeChecker but 0 without; it is silently useless on gap files / LSP inferred-project files and MUST declare RequiresTypeInfo: true", tc.ruleKey, withTC)
			}
		})
	}
}

// countDiagnosticsForRule runs a single rule on a single-file program and
// returns how many diagnostics it produced. When withTypeChecker is false, the
// rule receives a nil TypeChecker — simulating the gap-file / inferred-project
// path that the existing FilterNonTypeAwareRules infrastructure is meant to
// guard against.
func countDiagnosticsForRule(t *testing.T, fileName, source string, impl rule.Rule, withTypeChecker bool) int {
	t.Helper()

	tmpDir := t.TempDir()
	filePath := tspath.NormalizePath(filepath.Join(tmpDir, fileName))
	if err := os.WriteFile(filePath, []byte(source), 0644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	compilerOptions := &core.CompilerOptions{
		Target:          core.ScriptTargetESNext,
		Module:          core.ModuleKindCommonJS,
		ESModuleInterop: core.TSTrue, //nolint:staticcheck
		SkipLibCheck:    core.TSTrue,
	}
	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := utils.CreateCompilerHost(tmpDir, fs)
	program, err := utils.CreateProgramFromOptionsLenient(true, compilerOptions, []string{filePath}, host)
	if err != nil {
		t.Fatalf("create program: %v", err)
	}

	configured := rule.ConfiguredRule{
		Name:     impl.Name,
		Severity: rule.SeverityWarning,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return impl.Run(ctx, nil)
		},
	}

	sourceProgram := lintprogram.NewFromCompiler(program)
	if withTypeChecker {
		// The compiler-capable Program supplies the checker.
	} else {
		// A source-only Program matches CLI gap-file behavior without a parallel
		// production policy map.
		sourceProgram, err = lintprogram.NewFromBoundSources(program, program.SourceFiles())
		if err != nil {
			t.Fatalf("create source-only Program: %v", err)
		}
	}

	count := 0
	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program:                sourceProgram,
		ExcludedPathSubstrings: testutil.DefaultExcludedPathSubstrings,
		GetRulesForFile: func(sf *tsast.SourceFile) []rule.ConfiguredRule {
			if sf.FileName() != filePath {
				return nil
			}
			return []rule.ConfiguredRule{configured}
		},
		OnDiagnostic: func(d rule.RuleDiagnostic) { count++ },
	})
	return count
}

// Compile-time anchor: keep the linter import live in case future trims of
// the imports remove the only call site by accident.
var _ = compiler.Program{}

// gapFileFixtureSources is a bundle of TS / TSX constructs chosen to exercise
// as many rule listeners as possible — identifier references, spread
// arguments, JSX attributes (plain / spread / shorthand), class components
// with `this.state`, createElement calls, imports/exports, function and
// arrow declarations. Any rule whose listeners touch these constructs will
// have its TypeChecker-dependent code paths invoked.
var gapFileFixtureSources = map[string]string{
	"fixture.tsx": `
		import * as React from "react";
		export const DANGER = { __html: "<b>x</b>" };

		const props = { dangerouslySetInnerHTML: DANGER };
		const style = "not-an-object";
		const moreProps = { className: "x", ...props };

		export function Inline() {
			return <div {...props}>hi</div>;
		}

		export function StyleAsIdent() {
			return <div style={style} />;
		}

		export function StyleAsShorthand() {
			return React.createElement("div", { style });
		}

		export function SpreadCall() {
			return React.createElement("div", moreProps, "child");
		}

		export class Greeter extends React.Component<{}, { name: string }> {
			state = { name: "world" };
			bump() {
				const { name } = this.state;
				this.setState({ name: name + "!" });
			}
			render() {
				return <span>{this.state.name}</span>;
			}
		}

		export const identity = <T,>(x: T): T => x;
		export const nested = () => identity(props);
	`,
	"fixture.ts": `
		export const a = 1;
		export const b = a + 1;
		export function f(x: number): number { return x + 1; }
		export type Alias = { n: number };
		export const obj: Alias = { n: 2 };
		export const { n } = obj;
		export const arr = [a, b, n];
	`,
}

// TestGapFile_OptionalTypeCheckerRules_DoNotPanic is a regression sweep for
// the bug class behind https://github.com/web-infra-dev/rslint/issues/781.
//
// Rules that do NOT set RequiresTypeInfo: true are scheduled on source-only
// gap Programs with a nil ctx.TypeChecker. A rule that calls a
// checker-dependent helper without a nil guard crashes the lint goroutine.
//
// This test runs EVERY currently-registered non-type-aware rule against a
// gap-file fixture and asserts no panic. It is intentionally a sweep, not a
// targeted test: any new rule that forgets to nil-guard TypeChecker use will
// be caught here without the rule author having to remember to add a test.
//
// A probe rule is attached alongside the sweep so every listener invocation
// is observed under the exact same run — it verifies that the harness really
// did hand the rules a nil TypeChecker, guarding against future linter
// changes that might silently skip gap files.
func TestGapFile_OptionalTypeCheckerRules_DoNotPanic(t *testing.T) {

	program := createGapFileProgram(t, gapFileFixtureSources)

	sourceProgram, err := lintprogram.NewFromBoundSources(program, program.SourceFiles())
	if err != nil {
		t.Fatalf("create source-only Program: %v", err)
	}

	sweep := collectNonTypeAwareRules(t)
	if len(sweep) == 0 {
		t.Fatal("expected at least one non-type-aware rule; catalog looks empty")
	}

	var sawNilChecker, sawAnyListener bool
	probe := rule.ConfiguredRule{
		Name:     "gap-probe",
		Severity: rule.SeverityWarning,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return rule.RuleListeners{
				tsast.KindIdentifier: func(n *tsast.Node) {
					sawAnyListener = true
					if ctx.TypeChecker == nil {
						sawNilChecker = true
					}
				},
			}
		},
	}
	configured := append(sweep, probe)

	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program:                sourceProgram,
		ExcludedPathSubstrings: testutil.DefaultExcludedPathSubstrings,
		GetRulesForFile:        func(sf *tsast.SourceFile) []rule.ConfiguredRule { return configured },
		OnDiagnostic:           func(d rule.RuleDiagnostic) {},
	})

	if !sawAnyListener {
		t.Fatal("probe listener never fired; test fixture is not being traversed")
	}
	if !sawNilChecker {
		t.Fatal("expected gap files to yield a nil TypeChecker on every listener call; the regression path is not being exercised")
	}
}

// collectNonTypeAwareRules returns a ConfiguredRule for every registered rule
// that does not set RequiresTypeInfo: true. Each rule is run with nil
// options — the point is to exercise the listener / TypeChecker plumbing,
// not to test correctness of the report payloads.
func collectNonTypeAwareRules(t *testing.T) []rule.ConfiguredRule {
	t.Helper()
	all := baseRuleCatalog().AllRules()
	out := make([]rule.ConfiguredRule, 0, len(all))
	for name, impl := range all {
		if impl.RequiresTypeInfo {
			continue
		}
		ruleImpl := impl
		out = append(out, rule.ConfiguredRule{
			Name:     name,
			Severity: rule.SeverityWarning,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return ruleImpl.Run(ctx, nil)
			},
		})
	}
	return out
}

// createGapFileProgram builds a tsgo program from an in-memory source map.
// Root file names are passed explicitly because, in local experiments, a
// tsconfig-driven include glob did not reliably pick up .tsx files across
// the setups this test needs — a missed .tsx file would silently neuter the
// sweep (no JSX listener fired → no regression coverage).
func createGapFileProgram(t *testing.T, sourceFiles map[string]string) *compiler.Program {
	t.Helper()
	tmpDir := t.TempDir()

	rootFiles := make([]string, 0, len(sourceFiles))
	for name, content := range sourceFiles {
		p := filepath.Join(tmpDir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		rootFiles = append(rootFiles, tspath.NormalizePath(p))
	}

	compilerOptions := &core.CompilerOptions{
		Jsx:             core.JsxEmitPreserve,
		Target:          core.ScriptTargetESNext,
		Module:          core.ModuleKindCommonJS,
		ESModuleInterop: core.TSTrue, //nolint:staticcheck
		SkipLibCheck:    core.TSTrue,
	}

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := utils.CreateCompilerHost(tmpDir, fs)
	program, err := utils.CreateProgramFromOptionsLenient(true, compilerOptions, rootFiles, host)
	if err != nil {
		t.Fatalf("create program: %v", err)
	}
	return program
}
