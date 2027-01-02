// cspell:ignore fset elts typeinfo

package rules_test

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
	"testing/fstest"

	tsast "github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	tsparser "github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/config"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/testutil"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestBundledPluginDeclarationsCoverCatalogNamespaces(t *testing.T) {
	declared := config.BundledPluginNamespaces()
	namespaces := make(map[string]bool, len(declared))
	for _, namespace := range declared {
		namespaces[namespace] = false
	}
	hasCoreRule := false
	for ruleName := range rules.All().AllRules() {
		namespace := ruleruntime.Namespace(ruleName)
		if namespace == "" {
			hasCoreRule = true
			continue
		}
		if _, known := namespaces[namespace]; !known {
			t.Errorf("Go rule %q uses undeclared plugin namespace %q", ruleName, namespace)
			continue
		}
		namespaces[namespace] = true
	}
	if !hasCoreRule {
		t.Error("base rule catalog contains no core rules")
	}
	for namespace, hasRule := range namespaces {
		if !hasRule {
			t.Errorf("bundled plugin namespace %q contains no rules", namespace)
		}
	}
}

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
	catalog := rules.All().AllRules()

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
	ruleImportPath          = "github.com/web-infra-dev/rslint/internal/rule"
	internalPluginsPathRoot = "github.com/web-infra-dev/rslint/internal/plugins/"
	internalRulesPathRoot   = "github.com/web-infra-dev/rslint/internal/rules/"
	testFrameworkPathRoot   = "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

type importUtilsCapability struct {
	crossFileAST     bool
	moduleResolution bool
}

var importUtilsExportedFuncs = map[string]importUtilsCapability{
	// Cross-file export/index helpers (all transitively query Program module resolution).
	"FindExport":                  {crossFileAST: true, moduleResolution: true},
	"GetExportMap":                {crossFileAST: true, moduleResolution: true},
	"GetLocalExportNames":         {crossFileAST: true, moduleResolution: true},
	"HasCommonJSNamespaceDefault": {crossFileAST: true, moduleResolution: true},
	"HasDefaultExport":            {crossFileAST: true, moduleResolution: true},
	"HasExport":                   {crossFileAST: true, moduleResolution: true},
	"IndexFor":                    {crossFileAST: true, moduleResolution: true},
	"MayHaveExport":               {crossFileAST: true, moduleResolution: true},
	"MayHaveNamespaceExport":      {crossFileAST: true, moduleResolution: true},
	"ResolveExportLookup":         {crossFileAST: true, moduleResolution: true},
	"ResolveExportQuery":          {crossFileAST: true, moduleResolution: true},

	// Single-file resolution helpers (query Program module resolution without sibling ASTs).
	"NewImportResolver":       {moduleResolution: true},
	"ResolveTypeScript":       {moduleResolution: true},
	"ResolveTypeScriptWithFS": {moduleResolution: true},

	// Pure syntax, settings, path, and glob helpers.
	"CommonJSRequireSource":         {},
	"CompileGlob":                   {},
	"CompileGlobRe":                 {},
	"CompileModuleIgnorePatterns":   {},
	"CompilePathGroupGlob":          {},
	"EncodeStringSliceKey":          {},
	"FileExtensions":                {},
	"HasAuthoredModuleAttributes":   {},
	"HasAuthoredModuleView":         {},
	"HasDefaultOnlyModuleView":      {},
	"HasExplicitResolverSettings":   {},
	"IsNodeBuiltinSpecifier":        {},
	"IsScopedModuleSpecifier":       {},
	"LiteralModuleSource":           {},
	"MayHaveDynamicImport":          {},
	"MemberReceiverNames":           {},
	"NodeVersion":                   {},
	"PlatformRelativePath":          {},
	"RelativePathFromDirectory":     {},
	"SettingsFor":                   {},
	"VisitModules":                  {},
	"WithGlobCompileCounterForTest": {},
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

var programModuleResolutionMethods = map[string]struct{}{
	"GetResolvedModule":                    {},
	"GetResolvedModuleFromModuleSpecifier": {},
	"GetResolvedModulePath":                {},
	"GetSourceFileForResolvedModule":       {},
	"ModuleGraph":                          {},
	"PackageNames":                         {},
	"PackageNamesForSourceFile":            {},
	"ResolveModule":                        {},
	"ResolveModuleFromPath":                {},
	"ResolveModuleName":                    {},
	"ResolveModuleNameAt":                  {},
	"ResolveModuleTarget":                  {},
	"SourceFilePackageNames":               {},
}

type programScanMode uint8

const (
	scanCrossFileAST programScanMode = iota
	scanModuleResolution
)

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

type declKind uint8

const (
	declOther declKind = iota
	declImportRule
	declImportProgram
	declImportUtils
	declExplicitRuleContext
	declInferredRuleContext
	declExplicitProgram
	declInferredProgram
)

func (k declKind) isProgram() bool {
	return k == declExplicitProgram || k == declInferredProgram
}

func (k declKind) isRuleContext() bool {
	return k == declExplicitRuleContext || k == declInferredRuleContext
}

func (k declKind) asInferred() declKind {
	switch k {
	case declExplicitProgram, declInferredProgram:
		return declInferredProgram
	case declExplicitRuleContext, declInferredRuleContext:
		return declInferredRuleContext
	default:
		return declOther
	}
}

type dotImports struct {
	rule        bool
	program     bool
	importUtils bool
}

type declScope struct {
	parent *declScope
	vars   map[string]declKind
}

func (s *declScope) child() *declScope {
	return &declScope{parent: s}
}

func (s *declScope) lookup(name string) (declKind, bool) {
	for cur := s; cur != nil; cur = cur.parent {
		if k, ok := cur.vars[name]; ok {
			return k, true
		}
	}
	return declOther, false
}

func (s *declScope) declare(name string, kind declKind) {
	if name == "" || name == "_" {
		return
	}
	if s.vars == nil {
		s.vars = make(map[string]declKind)
	}
	s.vars[name] = kind
}

func (s *declScope) assign(name string, rhsKind declKind) {
	if name == "" || name == "_" {
		return
	}
	for cur := s; cur != nil; cur = cur.parent {
		existing, ok := cur.vars[name]
		if !ok {
			continue
		}
		if existing == declInferredProgram && !rhsKind.isProgram() {
			cur.vars[name] = declOther
		} else if existing == declInferredRuleContext && !rhsKind.isRuleContext() {
			cur.vars[name] = declOther
		}
		return
	}
}

func (s *declScope) shortDecl(name string, rhsKind declKind) {
	if name == "" || name == "_" {
		return
	}
	if _, inBlock := s.vars[name]; inBlock {
		s.assign(name, rhsKind)
		return
	}
	s.declare(name, rhsKind.asInferred())
}

func importDeclKind(importPath string) declKind {
	switch importPath {
	case ruleImportPath:
		return declImportRule
	case programImportPath:
		return declImportProgram
	case importUtilsImportPath:
		return declImportUtils
	default:
		return declOther
	}
}

func buildFileScope(parsed *ast.File, pkgScope *declScope) (*declScope, dotImports) {
	fileScope := pkgScope.child()
	var dots dotImports
	declareImport := func(localName, importPath string) {
		fileScope.declare(localName, importDeclKind(importPath))
	}
	for _, spec := range parsed.Imports {
		importPath := unquoteImportPath(spec)
		if spec.Name != nil {
			switch spec.Name.Name {
			case "_":
				continue
			case ".":
				switch importPath {
				case ruleImportPath:
					dots.rule = true
				case programImportPath:
					dots.program = true
				case importUtilsImportPath:
					dots.importUtils = true
				}
			default:
				declareImport(spec.Name.Name, importPath)
			}
			continue
		}
		declareImport(path.Base(importPath), importPath)
	}
	return fileScope, dots
}

func classifyType(expr ast.Expr, s *declScope, dots dotImports) declKind {
	if expr == nil {
		return declOther
	}
	expr = unwrapParens(expr)
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = unwrapParens(star.X)
	}
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		pkgIdent, ok := unwrapParens(t.X).(*ast.Ident)
		if !ok {
			return declOther
		}
		kind, found := s.lookup(pkgIdent.Name)
		if !found {
			return declOther
		}
		if kind == declImportProgram && t.Sel.Name == "Program" {
			return declExplicitProgram
		}
		if kind == declImportRule && t.Sel.Name == "RuleContext" {
			return declExplicitRuleContext
		}
	case *ast.Ident:
		if _, found := s.lookup(t.Name); found {
			return declOther
		}
		if dots.program && t.Name == "Program" {
			return declExplicitProgram
		}
		if dots.rule && t.Name == "RuleContext" {
			return declExplicitRuleContext
		}
	}
	return declOther
}

func classifyExpr(expr ast.Expr, s *declScope, dots dotImports) declKind {
	if expr == nil {
		return declOther
	}
	switch e := unwrapParens(expr).(type) {
	case *ast.Ident:
		if kind, found := s.lookup(e.Name); found {
			return kind.asInferred()
		}
	case *ast.CallExpr:
		if len(e.Args) == 0 {
			if sel, ok := unwrapParens(e.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "Program" {
				if classifyExpr(sel.X, s, dots).isRuleContext() {
					return declInferredProgram
				}
			}
		} else if len(e.Args) == 1 {
			if sel, ok := unwrapParens(e.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "FromContext" {
				if pkgIdent, ok := unwrapParens(sel.X).(*ast.Ident); ok {
					if kind, found := s.lookup(pkgIdent.Name); found && kind == declImportProgram {
						return declInferredProgram
					}
				}
			}
			if id, ok := unwrapParens(e.Fun).(*ast.Ident); ok && id.Name == "FromContext" && dots.program {
				if _, found := s.lookup(id.Name); !found {
					return declInferredProgram
				}
			}
			if kind := classifyType(e.Fun, s, dots); kind.isProgram() || kind.isRuleContext() {
				return kind.asInferred()
			}
		}
	case *ast.TypeAssertExpr:
		if e.Type != nil {
			return classifyType(e.Type, s, dots).asInferred()
		}
	}
	return declOther
}

func classifyRhsList(lhsCount int, rhs []ast.Expr, s *declScope, dots dotImports) []declKind {
	kinds := make([]declKind, lhsCount)
	if len(rhs) == lhsCount {
		for i, r := range rhs {
			kinds[i] = classifyExpr(r, s, dots)
		}
	} else if len(rhs) == 1 && lhsCount == 2 {
		if assertExpr, ok := unwrapParens(rhs[0]).(*ast.TypeAssertExpr); ok && assertExpr.Type != nil {
			kinds[0] = classifyType(assertExpr.Type, s, dots).asInferred()
		}
	}
	return kinds
}

type fileScanner struct {
	mode        programScanMode
	dots        dotImports
	safeResolve map[*ast.CallExpr]struct{}
	hit         string
}

func (fs *fileScanner) matchesImportUtilsFunc(name string) bool {
	caps, ok := importUtilsExportedFuncs[name]
	if !ok {
		return false
	}
	if fs.mode == scanModuleResolution {
		return caps.moduleResolution
	}
	return caps.crossFileAST
}

func (fs *fileScanner) matchesProgramMethod(name string) bool {
	if fs.mode == scanModuleResolution {
		_, ok := programModuleResolutionMethods[name]
		return ok
	}
	_, ok := programCrossFileMethods[name]
	return ok
}

func (fs *fileScanner) markSafeResolveValueSpec(vs *ast.ValueSpec) {
	if len(vs.Values) == 1 && len(vs.Names) == 3 && vs.Names[1].Name == "_" {
		if call, ok := unwrapParens(vs.Values[0]).(*ast.CallExpr); ok {
			fs.safeResolve[call] = struct{}{}
		}
	}
}

func (fs *fileScanner) checkCall(call *ast.CallExpr, s *declScope) {
	switch fn := unwrapParens(call.Fun).(type) {
	case *ast.Ident:
		if fs.dots.importUtils && fs.matchesImportUtilsFunc(fn.Name) {
			if _, shadowed := s.lookup(fn.Name); !shadowed {
				fs.hit = "import/utils." + fn.Name
			}
		}
	case *ast.SelectorExpr:
		if id, isIdent := unwrapParens(fn.X).(*ast.Ident); isIdent {
			if kind, found := s.lookup(id.Name); found && kind == declImportUtils {
				if fs.matchesImportUtilsFunc(fn.Sel.Name) {
					fs.hit = "import/utils." + fn.Sel.Name
				}
				return
			}
		}
		if !fs.matchesProgramMethod(fn.Sel.Name) {
			return
		}
		if !classifyExpr(fn.X, s, fs.dots).isProgram() && classifyType(fn.X, s, fs.dots) != declExplicitProgram {
			return
		}
		if fs.mode == scanCrossFileAST && (fn.Sel.Name == "ResolveModule" || fn.Sel.Name == "ResolveModuleNameAt") {
			if _, discarded := fs.safeResolve[call]; discarded {
				return
			}
		}
		fs.hit = "Program." + fn.Sel.Name
	}
}

func (fs *fileScanner) walkFunc(recv *ast.FieldList, fnType *ast.FuncType, body *ast.BlockStmt, parent *declScope) {
	if body == nil || fs.hit != "" {
		return
	}
	typeScope := parent.child()
	if recv != nil && len(recv.List) > 0 {
		rt := unwrapParens(recv.List[0].Type)
		if star, ok := rt.(*ast.StarExpr); ok {
			rt = unwrapParens(star.X)
		}
		switch idx := rt.(type) {
		case *ast.IndexExpr:
			if id, ok := unwrapParens(idx.Index).(*ast.Ident); ok {
				typeScope.declare(id.Name, declOther)
			}
		case *ast.IndexListExpr:
			for _, expr := range idx.Indices {
				if id, ok := unwrapParens(expr).(*ast.Ident); ok {
					typeScope.declare(id.Name, declOther)
				}
			}
		}
	}
	if fnType != nil && fnType.TypeParams != nil {
		for _, field := range fnType.TypeParams.List {
			for _, id := range field.Names {
				typeScope.declare(id.Name, declOther)
			}
		}
	}

	bodyScope := typeScope.child()
	bindFields := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, field := range fl.List {
			kind := classifyType(field.Type, typeScope, fs.dots)
			for _, id := range field.Names {
				bodyScope.declare(id.Name, kind)
			}
		}
	}
	bindFields(recv)
	if fnType != nil {
		bindFields(fnType.Params)
		bindFields(fnType.Results)
	}
	for _, stmt := range body.List {
		fs.walkStmt(stmt, bodyScope)
		if fs.hit != "" {
			return
		}
	}
}

func (fs *fileScanner) walkGenDecl(genDecl *ast.GenDecl, s *declScope) {
	for _, specItem := range genDecl.Specs {
		switch spec := specItem.(type) {
		case *ast.TypeSpec:
			if spec.Name != nil {
				s.declare(spec.Name.Name, declOther)
			}
		case *ast.ValueSpec:
			fs.markSafeResolveValueSpec(spec)
			for _, val := range spec.Values {
				fs.walkExpr(val, s)
			}
			kinds := make([]declKind, len(spec.Names))
			if genDecl.Tok == token.VAR {
				if spec.Type != nil {
					explicitKind := classifyType(spec.Type, s, fs.dots)
					for i := range kinds {
						kinds[i] = explicitKind
					}
				} else {
					kinds = classifyRhsList(len(spec.Names), spec.Values, s, fs.dots)
				}
			}
			for i, id := range spec.Names {
				s.declare(id.Name, kinds[i])
			}
		}
		if fs.hit != "" {
			return
		}
	}
}

func (fs *fileScanner) walkStmt(stmt ast.Stmt, s *declScope) {
	if stmt == nil || fs.hit != "" {
		return
	}
	switch st := stmt.(type) {
	case *ast.BlockStmt:
		blockScope := s.child()
		for _, item := range st.List {
			fs.walkStmt(item, blockScope)
		}
	case *ast.ExprStmt:
		fs.walkExpr(st.X, s)
	case *ast.SendStmt:
		fs.walkExpr(st.Chan, s)
		fs.walkExpr(st.Value, s)
	case *ast.IncDecStmt:
		fs.walkExpr(st.X, s)
	case *ast.ReturnStmt:
		for _, res := range st.Results {
			fs.walkExpr(res, s)
		}
	case *ast.GoStmt:
		if st.Call != nil {
			fs.walkExpr(st.Call, s)
		}
	case *ast.DeferStmt:
		if st.Call != nil {
			fs.walkExpr(st.Call, s)
		}
	case *ast.LabeledStmt:
		fs.walkStmt(st.Stmt, s)
	case *ast.DeclStmt:
		if genDecl, ok := st.Decl.(*ast.GenDecl); ok {
			fs.walkGenDecl(genDecl, s)
		}
	case *ast.AssignStmt:
		if len(st.Rhs) == 1 && len(st.Lhs) == 3 {
			if id, ok := unwrapParens(st.Lhs[1]).(*ast.Ident); ok && id.Name == "_" {
				if call, ok := unwrapParens(st.Rhs[0]).(*ast.CallExpr); ok {
					fs.safeResolve[call] = struct{}{}
				}
			}
		}
		if st.Tok == token.DEFINE {
			for _, rhs := range st.Rhs {
				fs.walkExpr(rhs, s)
			}
			rhsKinds := classifyRhsList(len(st.Lhs), st.Rhs, s, fs.dots)
			for i, lhs := range st.Lhs {
				if id, ok := unwrapParens(lhs).(*ast.Ident); ok {
					s.shortDecl(id.Name, rhsKinds[i])
				}
			}
		} else {
			for _, lhs := range st.Lhs {
				fs.walkExpr(lhs, s)
			}
			for _, rhs := range st.Rhs {
				fs.walkExpr(rhs, s)
			}
			rhsKinds := classifyRhsList(len(st.Lhs), st.Rhs, s, fs.dots)
			for i, lhs := range st.Lhs {
				if id, ok := unwrapParens(lhs).(*ast.Ident); ok {
					s.assign(id.Name, rhsKinds[i])
				}
			}
		}
	case *ast.IfStmt:
		ifScope := s.child()
		fs.walkStmt(st.Init, ifScope)
		fs.walkExpr(st.Cond, ifScope)
		if st.Body != nil {
			fs.walkStmt(st.Body, ifScope)
		}
		fs.walkStmt(st.Else, ifScope)
	case *ast.ForStmt:
		forScope := s.child()
		fs.walkStmt(st.Init, forScope)
		fs.walkExpr(st.Cond, forScope)
		fs.walkStmt(st.Post, forScope)
		if st.Body != nil {
			fs.walkStmt(st.Body, forScope)
		}
	case *ast.RangeStmt:
		if st.Tok == token.DEFINE {
			fs.walkExpr(st.X, s)
			rangeScope := s.child()
			if id, ok := unwrapParens(st.Key).(*ast.Ident); ok {
				rangeScope.declare(id.Name, declOther)
			}
			if id, ok := unwrapParens(st.Value).(*ast.Ident); ok {
				rangeScope.declare(id.Name, declOther)
			}
			if st.Body != nil {
				fs.walkStmt(st.Body, rangeScope)
			}
		} else {
			fs.walkExpr(st.Key, s)
			fs.walkExpr(st.Value, s)
			fs.walkExpr(st.X, s)
			if st.Tok == token.ASSIGN {
				if id, ok := unwrapParens(st.Key).(*ast.Ident); ok {
					s.assign(id.Name, declOther)
				}
				if id, ok := unwrapParens(st.Value).(*ast.Ident); ok {
					s.assign(id.Name, declOther)
				}
			}
			if st.Body != nil {
				fs.walkStmt(st.Body, s.child())
			}
		}
	case *ast.SwitchStmt:
		switchScope := s.child()
		fs.walkStmt(st.Init, switchScope)
		fs.walkExpr(st.Tag, switchScope)
		if st.Body != nil {
			for _, item := range st.Body.List {
				if clause, ok := item.(*ast.CaseClause); ok {
					for _, expr := range clause.List {
						fs.walkExpr(expr, switchScope)
					}
					clauseScope := switchScope.child()
					for _, bodyStmt := range clause.Body {
						fs.walkStmt(bodyStmt, clauseScope)
					}
				}
			}
		}
	case *ast.TypeSwitchStmt:
		switchScope := s.child()
		fs.walkStmt(st.Init, switchScope)
		var guardName string
		switch guard := st.Assign.(type) {
		case *ast.ExprStmt:
			fs.walkExpr(guard.X, switchScope)
		case *ast.AssignStmt:
			for _, rhs := range guard.Rhs {
				fs.walkExpr(rhs, switchScope)
			}
			if len(guard.Lhs) == 1 {
				if id, ok := unwrapParens(guard.Lhs[0]).(*ast.Ident); ok && id.Name != "_" {
					guardName = id.Name
				}
			}
		}
		if st.Body != nil {
			for _, item := range st.Body.List {
				if clause, ok := item.(*ast.CaseClause); ok {
					for _, expr := range clause.List {
						fs.walkExpr(expr, switchScope)
					}
					clauseScope := switchScope.child()
					if guardName != "" {
						guardKind := declOther
						if len(clause.List) == 1 {
							guardKind = classifyType(clause.List[0], switchScope, fs.dots)
						}
						clauseScope.declare(guardName, guardKind)
					}
					for _, bodyStmt := range clause.Body {
						fs.walkStmt(bodyStmt, clauseScope)
					}
				}
			}
		}
	case *ast.SelectStmt:
		if st.Body != nil {
			for _, item := range st.Body.List {
				if clause, ok := item.(*ast.CommClause); ok {
					clauseScope := s.child()
					fs.walkStmt(clause.Comm, clauseScope)
					for _, bodyStmt := range clause.Body {
						fs.walkStmt(bodyStmt, clauseScope)
					}
				}
			}
		}
	}
}

func (fs *fileScanner) walkExpr(expr ast.Expr, s *declScope) {
	if expr == nil || fs.hit != "" {
		return
	}
	switch e := expr.(type) {
	case *ast.CallExpr:
		fs.checkCall(e, s)
		if fs.hit != "" {
			return
		}
		fs.walkExpr(e.Fun, s)
		for _, arg := range e.Args {
			fs.walkExpr(arg, s)
		}
	case *ast.FuncLit:
		fs.walkFunc(nil, e.Type, e.Body, s)
	case *ast.ParenExpr:
		fs.walkExpr(e.X, s)
	case *ast.SelectorExpr:
		fs.walkExpr(e.X, s)
	case *ast.StarExpr:
		fs.walkExpr(e.X, s)
	case *ast.UnaryExpr:
		fs.walkExpr(e.X, s)
	case *ast.BinaryExpr:
		fs.walkExpr(e.X, s)
		fs.walkExpr(e.Y, s)
	case *ast.KeyValueExpr:
		fs.walkExpr(e.Key, s)
		fs.walkExpr(e.Value, s)
	case *ast.CompositeLit:
		fs.walkExpr(e.Type, s)
		for _, elt := range e.Elts {
			fs.walkExpr(elt, s)
		}
	case *ast.IndexExpr:
		fs.walkExpr(e.X, s)
		fs.walkExpr(e.Index, s)
	case *ast.IndexListExpr:
		fs.walkExpr(e.X, s)
		for _, idx := range e.Indices {
			fs.walkExpr(idx, s)
		}
	case *ast.SliceExpr:
		fs.walkExpr(e.X, s)
		fs.walkExpr(e.Low, s)
		fs.walkExpr(e.High, s)
		fs.walkExpr(e.Max, s)
	case *ast.TypeAssertExpr:
		fs.walkExpr(e.X, s)
		fs.walkExpr(e.Type, s)
	case *ast.Ellipsis:
		fs.walkExpr(e.Elt, s)
	case *ast.ArrayType:
		fs.walkExpr(e.Len, s)
		fs.walkExpr(e.Elt, s)
	}
}

// findDirectProgramCallInPackage scans all files of a package for Program
// methods or import/utils functions matching mode whose receivers resolve at
// the call site to an unambiguous Program, RuleContext, or import/utils
// declaration.
func findDirectProgramCallInPackage(files []*ast.File, mode programScanMode) (string, int) {
	pkgScope := &declScope{}
	for _, f := range files {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name != nil && d.Name.Name != "init" {
					pkgScope.declare(d.Name.Name, declOther)
				}
			case *ast.GenDecl:
				for _, specItem := range d.Specs {
					switch spec := specItem.(type) {
					case *ast.ValueSpec:
						for _, id := range spec.Names {
							pkgScope.declare(id.Name, declOther)
						}
					case *ast.TypeSpec:
						if spec.Name != nil {
							pkgScope.declare(spec.Name.Name, declOther)
						}
					}
				}
			}
		}
	}

	fileScopes := make([]*declScope, len(files))
	fileDots := make([]dotImports, len(files))
	for i, f := range files {
		fileScopes[i], fileDots[i] = buildFileScope(f, pkgScope)
	}

	seenPkgDecl := make(map[string]declKind)
	recordPkgDecl := func(name string, kind declKind) {
		if name == "" || name == "_" {
			return
		}
		if prev, seen := seenPkgDecl[name]; seen && prev != kind {
			seenPkgDecl[name] = declOther
			pkgScope.declare(name, declOther)
			return
		}
		seenPkgDecl[name] = kind
		pkgScope.declare(name, kind)
	}
	for i, f := range files {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name != nil && d.Name.Name != "init" {
					recordPkgDecl(d.Name.Name, declOther)
				}
			case *ast.GenDecl:
				for _, specItem := range d.Specs {
					switch spec := specItem.(type) {
					case *ast.TypeSpec:
						if spec.Name != nil {
							recordPkgDecl(spec.Name.Name, declOther)
						}
					case *ast.ValueSpec:
						kind := declOther
						if d.Tok == token.VAR && spec.Type != nil {
							kind = classifyType(spec.Type, fileScopes[i], fileDots[i])
						}
						for _, id := range spec.Names {
							recordPkgDecl(id.Name, kind)
						}
					}
				}
			}
		}
	}

	for i, f := range files {
		fs := fileScanner{
			mode:        mode,
			dots:        fileDots[i],
			safeResolve: make(map[*ast.CallExpr]struct{}),
		}
		fScope := fileScopes[i]
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				fs.walkFunc(d.Recv, d.Type, d.Body, fScope)
			case *ast.GenDecl:
				if d.Tok == token.VAR || d.Tok == token.CONST {
					for _, specItem := range d.Specs {
						if vs, ok := specItem.(*ast.ValueSpec); ok {
							fs.markSafeResolveValueSpec(vs)
							for _, val := range vs.Values {
								fs.walkExpr(val, fScope)
							}
						}
					}
				}
			}
			if fs.hit != "" {
				return fs.hit, i
			}
		}
	}
	return "", -1
}

func findDirectCrossFileCallInPackage(files []*ast.File) (string, int) {
	return findDirectProgramCallInPackage(files, scanCrossFileAST)
}

func findDirectCrossFileCall(parsed *ast.File) string {
	hit, _ := findDirectCrossFileCallInPackage([]*ast.File{parsed})
	return hit
}

func findDirectModuleResolutionCall(parsed *ast.File) string {
	hit, _ := findDirectProgramCallInPackage([]*ast.File{parsed}, scanModuleResolution)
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
			if _, classified := importUtilsExportedFuncs[fn.Name.Name]; !classified {
				unclassified = append(unclassified, fmt.Sprintf("%s:%s", entry.Name(), fn.Name.Name))
			}
		}
	}
	if len(unclassified) > 0 {
		sort.Strings(unclassified)
		t.Fatalf("exported functions in internal/plugins/import/utils must be classified in importUtilsExportedFuncs: %v", unclassified)
	}
}

type ruleDirScan struct {
	selector string
	file     string
}

func newRulePackageScanner(t *testing.T, sourceParser *ruleSourceParser, mode programScanMode) func(key string, impl rule.Rule) ruleDirScan {
	t.Helper()
	scannedDirs := make(map[string]ruleDirScan)
	visitedInChain := make(map[string]bool)

	var scanDir func(pkgDir string) ruleDirScan
	scanDir = func(pkgDir string) ruleDirScan {
		if hit, cached := scannedDirs[pkgDir]; cached {
			return hit
		}
		if visitedInChain[pkgDir] {
			return ruleDirScan{}
		}
		visitedInChain[pkgDir] = true
		defer delete(visitedInChain, pkgDir)

		var helperDirs []string
		seenHelperDirs := make(map[string]struct{})
		var hit ruleDirScan

		entries, err := os.ReadDir(pkgDir)
		if err != nil {
			t.Fatalf("read rule package %s: %v", pkgDir, err)
		}
		var pkgFiles []*ast.File
		var pkgPaths []string
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			fullPath := filepath.Join(pkgDir, entry.Name())
			parsed, parseErr := sourceParser.parseFile(fullPath)
			if parseErr != nil {
				t.Fatalf("parse %s: %v", fullPath, parseErr)
			}
			pkgFiles = append(pkgFiles, parsed)
			pkgPaths = append(pkgPaths, fullPath)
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
		if found, idx := findDirectProgramCallInPackage(pkgFiles, mode); found != "" {
			hit = ruleDirScan{selector: found, file: pkgPaths[idx]}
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

	return func(key string, impl rule.Rule) ruleDirScan {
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
		return hit
	}
}

// TestAllRules_CrossFileProgramQueriesDeclareRequiresCrossFileAST statically
// checks directly recognizable cross-file AST and module-graph calls across
// non-type-aware rules that have not declared RequiresCrossFileAST: true.
func TestAllRules_CrossFileProgramQueriesDeclareRequiresCrossFileAST(t *testing.T) {
	catalog := rules.All().AllRules()
	keys := make([]string, 0, len(catalog))
	for k := range catalog {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	sourceParser := newRuleSourceParser()
	assertImportUtilsExportedFuncsClassified(t, sourceParser)
	scanRule := newRulePackageScanner(t, sourceParser, scanCrossFileAST)

	var failures []string
	for _, key := range keys {
		impl := catalog[key]
		if impl.RequiresTypeInfo || impl.RequiresCrossFileAST {
			continue
		}
		if hit := scanRule(key, impl); hit.selector != "" {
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

// checkAllRulesModuleResolutionInvariants statically enforces bidirectional
// accuracy of Rule.RequiresModuleResolution:
//   - every non-type-aware Go rule whose package (or transitive internal helper)
//     calls Program module-resolution methods or import/utils resolution helpers
//     must declare RequiresModuleResolution: true;
//   - no rule may declare RequiresModuleResolution: true when it is type-aware
//     or makes no module-resolution calls.
func checkAllRulesModuleResolutionInvariants(t *testing.T) {
	t.Helper()
	catalog := rules.All().AllRules()
	keys := make([]string, 0, len(catalog))
	for k := range catalog {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	sourceParser := newRuleSourceParser()
	assertImportUtilsExportedFuncsClassified(t, sourceParser)
	scanRule := newRulePackageScanner(t, sourceParser, scanModuleResolution)

	var failures []string
	for _, key := range keys {
		impl := catalog[key]
		if impl.RequiresTypeInfo {
			if impl.RequiresModuleResolution {
				failures = append(failures, fmt.Sprintf(
					"rule %q declares RequiresModuleResolution: true alongside RequiresTypeInfo: true (type-aware rules already require a full Program)",
					key,
				))
			}
			continue
		}
		hit := scanRule(key, impl)
		switch {
		case !impl.RequiresModuleResolution && hit.selector != "":
			failures = append(failures, fmt.Sprintf(
				"%s: rule %q calls module-resolution API %q without declaring RequiresModuleResolution: true",
				hit.file, key, hit.selector,
			))
		case impl.RequiresModuleResolution && hit.selector == "":
			failures = append(failures, fmt.Sprintf(
				"rule %q declares RequiresModuleResolution: true but calls no Program module-resolution or import/utils resolver API",
				key,
			))
		}
	}

	if len(failures) > 0 {
		t.Fatalf("Rule.RequiresModuleResolution static invariant violations:\n  %s",
			strings.Join(failures, "\n  "))
	}
}

// TestAllRules_ModuleResolutionQueriesDeclareRequiresModuleResolution statically
// enforces that non-type-aware Go rules querying Program module resolution declare
// RequiresModuleResolution: true, and rules that do not omit it.
func TestAllRules_ModuleResolutionQueriesDeclareRequiresModuleResolution(t *testing.T) {
	checkAllRulesModuleResolutionInvariants(t)
}

func TestFindDirectModuleResolutionCall_UnambiguousReceivers(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "resolve-module-discarding-target-ast-still-requires-module-resolution",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	resolved, _, ok := ctx.Program().ResolveModule(ctx.SourceFile, src)
	_, _ = resolved, ok
}`,
			want: "Program.ResolveModule",
		},
		{
			name: "resolve-module-name-at-discarding-target-ast-still-requires-module-resolution",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/program"
func helper(p *program.Program) {
	resolved, _, ok := p.ResolveModuleNameAt(nil, "x", nil)
	_, _ = resolved, ok
}`,
			want: "Program.ResolveModuleNameAt",
		},
		{
			name: "get-resolved-module-path-detected",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	_ = ctx.Program().GetResolvedModulePath(ctx.SourceFile, src, 0)
}`,
			want: "Program.GetResolvedModulePath",
		},
		{
			name: "import-utils-new-import-resolver-detected",
			src: `package sample
import import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
func run() {
	_ = import_utils.NewImportResolver(ctx)
}`,
			want: "import/utils.NewImportResolver",
		},
		{
			name: "import-utils-resolve-typescript-detected",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
func run() {
	_, _ = utils.ResolveTypeScript(ctx, "./a", src)
}`,
			want: "import/utils.ResolveTypeScript",
		},
		{
			name: "pure-import-utils-settings-not-flagged",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
func run() {
	_ = utils.SettingsFor(ctx)
}`,
			want: "",
		},
		{
			name: "shadowed-program-receiver-not-flagged",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/program"
func helper(p *program.Program, local other) {
	{
		p := local
		_ = p.GetResolvedModule(nil, "a", 0)
	}
}`,
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			parsed, err := parser.ParseFile(fset, "sample.go", tc.src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse snippet: %v", err)
			}
			if got := findDirectModuleResolutionCall(parsed); got != tc.want {
				t.Fatalf("findDirectModuleResolutionCall() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFindDirectCrossFileCall_UnambiguousReceivers(t *testing.T) {
	cases := []struct {
		name       string
		src        string
		extraFiles []string
		want       string
	}{
		{
			name: "interface-reassigned-to-local-view-is-not-flagged",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	var view rootView = ctx.Program()
	view = localView(view.CurrentDirectory())
	_ = view.RootFileNames()
}`,
			want: "",
		},
		{
			name: "interface-typed-var-without-reassignment-is-not-flagged",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	var view rootView = ctx.Program()
	_ = view.RootFileNames()
}`,
			want: "",
		},
		{
			name: "reassigned-short-decl-is-not-flagged",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	var view rootView
	view, ok := ctx.Program(), true
	view = localView{}
	_ = ok
	_ = view.RootFileNames()
}`,
			want: "",
		},
		{
			name: "program-from-context-direct-call-detected",
			src: `package sample
import (
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)
func run(ctx rule.RuleContext) {
	_ = program.FromContext(&ctx).RootFileNames()
}`,
			want: "Program.RootFileNames",
		},
		{
			name: "program-from-context-local-detected-in-closure",
			src: `package sample
import (
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)
var Rule = rule.Rule{
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		prog := lintprogram.FromContext(&ctx)
		return rule.RuleListeners{
			1: func() {
				_ = prog.SourceFiles()
			},
		}
	},
}`,
			want: "Program.SourceFiles",
		},
		{
			name: "direct-ctx-program-call-detected",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	_ = ctx.Program().RootFileNames()
}`,
			want: "Program.RootFileNames",
		},
		{
			name: "single-assignment-program-local-detected-in-closure",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
var Rule = rule.Rule{
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		prog := ctx.Program()
		return rule.RuleListeners{
			1: func() {
				_ = prog.SourceFiles()
			},
		}
	},
}`,
			want: "Program.SourceFiles",
		},
		{
			name: "explicit-program-parameter-detected",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/program"
func helper(p *program.Program) {
	_ = p.SourceFiles()
}`,
			want: "Program.SourceFiles",
		},
		{
			name: "resolve-module-discarding-target-ast-is-safe",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	resolved, _, ok := ctx.Program().ResolveModule(ctx.SourceFile, src)
	_, _ = resolved, ok
}`,
			want: "",
		},
		{
			name: "resolve-module-retaining-target-ast-is-detected",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	resolved, target, ok := ctx.Program().ResolveModule(ctx.SourceFile, src)
	_, _, _ = resolved, target, ok
}`,
			want: "Program.ResolveModule",
		},
		{
			name: "shadowed-local-or-param-is-not-guessed",
			src: `package sample
import (
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)
func check(ctx rule.RuleContext, p *program.Program, localCol collection) {
	files := localCol
	if files := ctx.Program(); files != nil {
		_ = files.CurrentDirectory()
	}
	_ = files.SourceFiles()
	{
		p := localCol
		_ = p.SourceFiles()
	}
}`,
			want: "",
		},
		{
			name: "shadowed-vs-unshadowed-import-utils",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
func shadowed(localHelper helper) {
	utils := localHelper
	_ = utils.FindExport()
}
func realCall() {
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
			name: "func-decl-without-body-does-not-panic",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func platformMarker()
func run(ctx rule.RuleContext) {
	_ = ctx.SourceFile
}`,
			want: "",
		},
		{
			name: "func-decl-without-body-still-scans-sibling-functions",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func platformMarker()
func run(ctx rule.RuleContext) {
	_ = ctx.Program().SourceFiles()
}`,
			want: "Program.SourceFiles",
		},
		{
			name: "if-scoped-program-var-does-not-leak-to-package-var",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	if files := ctx.Program(); files != nil {
		_ = files.CurrentDirectory()
	}
	_ = files.RootFileNames()
}`,
			extraFiles: []string{
				`package sample
var files localFiles`,
			},
			want: "",
		},
		{
			name: "if-scoped-program-var-detected-inside-if-block",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	if files := ctx.Program(); files != nil {
		_ = files.RootFileNames()
	}
}`,
			extraFiles: []string{
				`package sample
var files localFiles`,
			},
			want: "Program.RootFileNames",
		},
		{
			name: "inner-block-shadow-restores-outer-program-param-after-block",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/program"
func helper(p *program.Program) {
	{
		p := local()
		_ = p.SourceFiles()
	}
	_ = p.GetSourceFile("sibling.ts")
}`,
			want: "Program.GetSourceFile",
		},
		{
			name: "dot-import-rule-without-cross-file-call-is-not-flagged",
			src: `package sample
import . "github.com/web-infra-dev/rslint/internal/rule"
var SampleRule = Rule{
	Run: func(ctx RuleContext, options []any) RuleListeners {
		_ = ctx.SourceFile
		return nil
	},
}`,
			want: "",
		},
		{
			name: "dot-import-rule-with-cross-file-call-is-detected",
			src: `package sample
import . "github.com/web-infra-dev/rslint/internal/rule"
var SampleRule = Rule{
	Run: func(ctx RuleContext, options []any) RuleListeners {
		_ = ctx.Program().RootFileNames()
		return nil
	},
}`,
			want: "Program.RootFileNames",
		},
		{
			name: "dot-import-utils-single-file-vs-cross-file",
			src: `package sample
import . "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
func singleOnly() {
	_ = IsNodeBuiltinSpecifier("fs")
}`,
			extraFiles: []string{
				`package sample
import . "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
func crossCall() {
	_ = FindExport()
}`,
			},
			want: "import/utils.FindExport",
		},
		{
			name: "type-switch-program-case-does-not-leak-to-sibling-case",
			src: `package sample
import "github.com/web-infra-dev/rslint/internal/program"
func check(v any) {
	switch x := v.(type) {
	case *program.Program:
		_ = x.CurrentDirectory()
	case collection:
		_ = x.SourceFiles()
	}
}`,
			want: "",
		},
		{
			name: "excluded-platform-package-var-does-not-hide-file-import",
			src: `//go:build !windows

package sample
import "github.com/web-infra-dev/rslint/internal/rule"
func run(ctx rule.RuleContext) {
	_ = ctx.Program().GetSourceFile("sibling.ts")
}`,
			extraFiles: []string{
				`//go:build windows

package sample
var rule = 1`,
			},
			want: "Program.GetSourceFile",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			parsed, err := parser.ParseFile(fset, "sample.go", tc.src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse snippet: %v", err)
			}
			var got string
			if len(tc.extraFiles) == 0 {
				got = findDirectCrossFileCall(parsed)
			} else {
				files := make([]*ast.File, 0, 1+len(tc.extraFiles))
				files = append(files, parsed)
				for i, extra := range tc.extraFiles {
					extraParsed, extraErr := parser.ParseFile(fset, fmt.Sprintf("extra_%d.go", i), extra, parser.SkipObjectResolution)
					if extraErr != nil {
						t.Fatalf("parse extra snippet %d: %v", i, extraErr)
					}
					files = append(files, extraParsed)
				}
				got, _ = findDirectCrossFileCallInPackage(files)
			}
			if got != tc.want {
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
	for name, ruleImpl := range rules.All().AllRules() {
		if ruleImpl.IsEslintPluginRule {
			continue
		}
		if ruleImpl.Schema == nil {
			t.Errorf("rule %s declares no options schema; every registered rule must declare one", name)
			continue
		}
		if _, err := ruleschema.Compile(ruleImpl.Schema); err != nil {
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
	catalog := rules.All().AllRules()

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
		{
			ruleKey:  "@typescript-eslint/no-unused-vars",
			fileName: "no-unused-vars.ts",
			source:   `const unused = 1;`,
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
	host := hostfs.CreateCompilerHost(tmpDir, fs)
	program, err := hostfs.CreateProgramFromOptionsLenient(true, compilerOptions, []string{filePath}, host)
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
			if sf.FileName().AsString() != filePath {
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
	all := rules.All().AllRules()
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
	host := hostfs.CreateCompilerHost(tmpDir, fs)
	program, err := hostfs.CreateProgramFromOptionsLenient(true, compilerOptions, rootFiles, host)
	if err != nil {
		t.Fatalf("create program: %v", err)
	}
	return program
}

func TestDirectRuleCallsWithOmittedStoresDoNotPanic(t *testing.T) {
	t.Parallel()

	catalog := rules.All()
	cases := []struct {
		ruleName string
		source   string
		want     int
	}{
		{ruleName: "no-const-assign", source: "const x = 1; x = 2;", want: 0},
		{ruleName: "no-array-constructor", source: "Array();", want: 1},
		{ruleName: "no-warning-comments", source: "let x = 1;", want: 0},
	}

	for _, tc := range cases {
		t.Run(tc.ruleName, func(t *testing.T) {
			t.Parallel()
			r, ok := catalog.Lookup(tc.ruleName)
			if !ok {
				t.Fatalf("rule %q not found in catalog", tc.ruleName)
			}
			file := tsparser.ParseSourceFile(tsast.SourceFileParseOptions{
				FileName: "/probe.ts",
				PathKey:  "/probe.ts",
			}, tc.source, core.ScriptKindTS)
			got := 0
			ctx := rule.RuleContext{SourceFile: file}.WithReporter(
				r.Name,
				rule.SeverityError,
				func(rule.RuleDiagnostic) { got++ },
			)
			listeners := r.Run(ctx, nil)
			var walk func(*tsast.Node) bool
			walk = func(n *tsast.Node) bool {
				if fn := listeners[n.Kind]; fn != nil {
					fn(n)
				}
				return n.ForEachChild(walk)
			}
			walk(file.AsNode())
			if got != tc.want {
				t.Fatalf("rule %q reported %d diagnostics, want %d", tc.ruleName, got, tc.want)
			}
		})
	}
}

func TestAutofixPurityCleanFilesDoNotObserveProgram(t *testing.T) {
	t.Parallel()

	const root = "/autofix-purity"
	files := map[string]string{
		root + "/package.json": `{"name":"purity","version":"1.0.0","engines":{"node":">=20.0.0"}}`,
		root + "/src/clean.ts": `export const value = 1;
export function add(a: number, b: number) {
	const sum = a + b;
	return sum;
}
`,
		root + "/src/clean.tsx": `export const value = 1;
export function double(a: number) {
	return a * 2;
}
`,
		root + "/src/generic_no_jsx.tsx": `// generic helper without JSX
export function id<T>(x: T) {
	return x;
}
`,
		root + "/src/generic_no_jsx_unused_param.tsx": `// Select the second item.
export function second<T>(first: T, second: T) {
	return second;
}
`,
		root + "/src/generic_no_jsx_assign.tsx": `// generic helper without JSX
export function run<T>(flag: boolean, x: T) {
	let y: T | number = 1;
	y = x;
	return flag ? y : 0;
}
`,
		root + "/src/generic_no_jsx_promise.tsx": `// generic helper without JSX
declare function expect(v: unknown): any;
declare const p: Promise<number>;
export function check<T>(x: T) {
	return p.then((v) => {
		expect(v).toBe(x);
	});
}
`,
		root + "/src/script_clean.ts": `const value = 1;
console.log(value);
`,
		root + "/src/used_inline_global.ts": `/* global myGlobal */
export const x = myGlobal;
`,
		root + "/src/class_clean.ts": `export class Box {
	run(flag: boolean) {
		let x = 1;
		x = 2;
		return flag ? x : 0;
	}
}
export class Empty {}
export function make(flag: boolean) {
	class Inner {
		static uninit: number;
	}
	let x = 1;
	x = 2;
	return flag ? [Inner, x] : [];
}
`,
		root + "/src/class_promise.ts": `declare function expect(v: unknown): any;
declare const p: Promise<number>;
export class Suite {
	check() {
		return p.then((v) => {
			expect(v).toBe(1);
		});
	}
}
`,
		root + "/src/prefer_export_from_used.ts": `import { dep } from './dep';
const x = dep();
export { dep, x };
`,
		root + "/src/prefer_export_from_ns.ts": `import * as dep from './dep';
const x = dep.dep();
export default dep;
export { x };
`,
		root + "/src/useless_assign.ts": `export function run(flag: boolean) {
	let x = 1;
	x = 2;
	return flag ? x : 0;
}
`,
		root + "/src/expect_promise.ts": `declare function expect(v: unknown): any;
declare const p: Promise<number>;
export function check() {
	return p.then((v) => {
		expect(v).toBe(1);
	});
}
`,
		root + "/src/jest_clean.ts": `declare const jest: any;
const mock = 1;
export const fn = jest.fn(() => mock);
`,
		root + "/src/explicit_length.ts": `export function check(arr: number[]) {
	if (arr.length) {
		return true;
	}
	return false;
}
`,
		root + "/src/valid_expect.ts": `declare function expect(v: unknown): any;
export function testCase() {
	expect(1).toBe(1);
}
`,
		root + "/src/var_prop.ts": `export function read(obj: { var: number }) {
	return obj.var;
}
`,
		root + "/src/generic_ctor.ts": `export const a = new Map<string, number>();
export const b = new Map();
`,
		root + "/src/type_imports_value.ts": `import { dep } from './dep';
export const out = dep();
`,
		root + "/src/type_imports_jsx.tsx": `import { dep } from './dep';
export function Comp() {
	return <div>{dep()}</div>;
}
`,
		root + "/src/type_imports_decorator.ts": `import { dep } from './dep';
declare function dec(target: unknown): void;
@dec
export class Box {
	value = dep();
}
`,
		root + "/src/todo_comments.ts": `// TODO: plain note without brackets
// TODO [2099-01-01]: far future date
// TODO [JIRA-123]: non-date ticket reference
export const x = 1;
`,
		root + "/src/bigint_clean.ts": `export type B = BigInt;
export function wrap(x: number) {
	return BigInt(x);
}
`,
		root + "/src/es_builtins_explicit.ts": `export const arr = Array.from([1, 2]);
`,
		root + "/src/node_builtins_clean.ts": `import { dep } from './dep';
export const x = dep();
`,
		root + "/src/node_builtins_local_require.js": `const dep = require('./dep');
module.exports = dep;
`,
		root + "/src/async_await.ts": `export async function run(fn: () => Promise<number>) {
	return await fn();
}
`,
		root + "/src/import_only.ts": `import { dep } from './dep';
export const x = dep();
`,
		root + "/src/cjs_only.js": `module.exports = 1;
`,
		root + "/src/import_shadowed_module.ts": `import { dep } from './dep';
const module = { exports: dep() };
export const x = module.exports;
`,
		root + "/src/type_only_import.ts": `import type { Foo } from 'some-pkg';
export type Bar = Foo;
`,
		root + "/src/order_rel_builtin.ts": `import path from 'node:path';
import { dep } from './dep';
export const x = path.join('a', String(dep()));
`,
		root + "/src/bare_import.ts": `import pkg from 'some-pkg';
export const x = pkg;
`,
		root + "/src/builtin_import.ts": `import fs from 'node:fs';
export const x = fs;
`,
		root + "/src/require_comment.js": `// require('foo')
var x = 1;
`,
		root + "/src/builtin_require.js": `const fs = require('node:fs');
module.exports = fs;
`,
		root + "/src/dep.ts": `export function dep() { return 1; }
`,
	}

	rootFiles := make([]string, 0, len(files))
	for name := range files {
		if strings.HasSuffix(name, ".json") {
			continue
		}
		rootFiles = append(rootFiles, name)
	}
	sort.Strings(rootFiles)

	vfs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	baseProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		Host:            hostfs.CreateCompilerHost(root, vfs),
		CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
		RootFileNames:   rootFiles,
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}

	catalog := rules.All()
	cases := []struct {
		name     string
		ruleName string
		file     string
		options  []any
		settings map[string]any
		globals  map[string]rule.GlobalAccess
	}{
		{name: "no-unused-vars non-JSX", ruleName: "no-unused-vars", file: "/src/clean.ts"},
		{name: "no-unused-vars TSX generic without JSX", ruleName: "no-unused-vars", file: "/src/generic_no_jsx.tsx"},
		{name: "ts/no-unused-vars non-JSX", ruleName: "@typescript-eslint/no-unused-vars", file: "/src/clean.ts"},
		{name: "ts/no-unused-vars TSX without JSX", ruleName: "@typescript-eslint/no-unused-vars", file: "/src/clean.tsx"},
		{name: "ts/no-unused-vars TSX generic without JSX", ruleName: "@typescript-eslint/no-unused-vars", file: "/src/generic_no_jsx.tsx"},
		{name: "ts/no-unused-vars TSX generic unused leading param", ruleName: "@typescript-eslint/no-unused-vars", file: "/src/generic_no_jsx_unused_param.tsx"},
		{
			name:     "ts/naming-convention TSX generic unused leading param",
			ruleName: "@typescript-eslint/naming-convention",
			file:     "/src/generic_no_jsx_unused_param.tsx",
			options:  []any{map[string]any{"selector": "parameter", "modifiers": []any{"unused"}, "format": []any{"camelCase"}}},
		},
		{name: "ts/no-unused-vars clean script", ruleName: "@typescript-eslint/no-unused-vars", file: "/src/script_clean.ts"},
		{name: "ts/no-unused-vars script vars local", ruleName: "@typescript-eslint/no-unused-vars", file: "/src/script_clean.ts", options: []any{map[string]any{"vars": "local"}}},
		{name: "ts/no-unused-vars used inline global", ruleName: "@typescript-eslint/no-unused-vars", file: "/src/used_inline_global.ts"},
		{name: "no-useless-assignment non-class non-JSX", ruleName: "no-useless-assignment", file: "/src/useless_assign.ts"},
		{name: "no-useless-assignment TSX generic without JSX", ruleName: "no-useless-assignment", file: "/src/generic_no_jsx_assign.tsx"},
		{name: "no-useless-assignment plain class", ruleName: "no-useless-assignment", file: "/src/class_clean.ts"},
		{name: "jest/valid-expect-in-promise non-class non-JSX", ruleName: "jest/valid-expect-in-promise", file: "/src/expect_promise.ts"},
		{name: "jest/valid-expect-in-promise TSX generic without JSX", ruleName: "jest/valid-expect-in-promise", file: "/src/generic_no_jsx_promise.tsx"},
		{name: "jest/valid-expect-in-promise plain class", ruleName: "jest/valid-expect-in-promise", file: "/src/class_promise.ts"},
		{name: "jest/no-deprecated-functions no jest/require", ruleName: "jest/no-deprecated-functions", file: "/src/clean.ts"},
		{name: "jest/no-deprecated-functions non-deprecated jest.fn", ruleName: "jest/no-deprecated-functions", file: "/src/jest_clean.ts"},
		{name: "jest/valid-mock-module-path non-mock", ruleName: "jest/valid-mock-module-path", file: "/src/jest_clean.ts"},
		{name: "unicorn/explicit-length-check nil checker", ruleName: "unicorn/explicit-length-check", file: "/src/explicit_length.ts"},
		{name: "jest/valid-expect nil checker", ruleName: "jest/valid-expect", file: "/src/valid_expect.ts"},
		{name: "block-scoped-var property named var", ruleName: "block-scoped-var", file: "/src/var_prop.ts"},
		{name: "ts/consistent-generic-constructors clean", ruleName: "@typescript-eslint/consistent-generic-constructors", file: "/src/generic_ctor.ts"},
		{name: "ts/consistent-type-imports value import", ruleName: "@typescript-eslint/consistent-type-imports", file: "/src/type_imports_value.ts"},
		{name: "ts/consistent-type-imports TSX value import", ruleName: "@typescript-eslint/consistent-type-imports", file: "/src/type_imports_jsx.tsx"},
		{name: "ts/consistent-type-imports decorated value import", ruleName: "@typescript-eslint/consistent-type-imports", file: "/src/type_imports_decorator.ts"},
		{name: "unicorn/expiring-todo-comments plain and date-only", ruleName: "unicorn/expiring-todo-comments", file: "/src/todo_comments.ts"},
		{name: "unicorn/prefer-export-from checkUsedVariables false", ruleName: "unicorn/prefer-export-from", file: "/src/prefer_export_from_used.ts", options: []any{map[string]any{"checkUsedVariables": false}}},
		{name: "unicorn/prefer-export-from namespace default export", ruleName: "unicorn/prefer-export-from", file: "/src/prefer_export_from_ns.ts"},
		{name: "unicorn/prefer-bigint-literals non-literal BigInt", ruleName: "unicorn/prefer-bigint-literals", file: "/src/bigint_clean.ts"},
		{name: "node/es-builtins clean file", ruleName: "node/no-unsupported-features/es-builtins", file: "/src/clean.ts"},
		{name: "node/es-builtins explicit version", ruleName: "node/no-unsupported-features/es-builtins", file: "/src/es_builtins_explicit.ts", options: []any{map[string]any{"version": ">=20.0.0"}}},
		{name: "node/node-builtins clean ESM", ruleName: "node/no-unsupported-features/node-builtins", file: "/src/node_builtins_clean.ts"},
		{name: "node/node-builtins explicit version", ruleName: "node/no-unsupported-features/node-builtins", file: "/src/builtin_import.ts", options: []any{map[string]any{"version": ">=20.0.0"}}},
		{name: "node/es-syntax explicit version", ruleName: "node/no-unsupported-features/es-syntax", file: "/src/clean.ts", options: []any{map[string]any{"version": ">=20.0.0"}}},
		{name: "node/no-top-level-await nested async", ruleName: "node/no-top-level-await", file: "/src/async_await.ts"},
		{name: "import/no-import-module-exports ESM only", ruleName: "import/no-import-module-exports", file: "/src/import_only.ts"},
		{name: "import/no-import-module-exports CJS only", ruleName: "import/no-import-module-exports", file: "/src/cjs_only.js"},
		{name: "import/no-import-module-exports shadowed module", ruleName: "import/no-import-module-exports", file: "/src/import_shadowed_module.ts"},
		{
			name:     "import/no-restricted-paths outside zone",
			ruleName: "import/no-restricted-paths",
			file:     "/src/import_only.ts",
			options:  []any{map[string]any{"zones": []any{map[string]any{"target": "./other", "from": "./src"}}}},
		},
		{
			name:     "import/no-restricted-paths inside zone no imports",
			ruleName: "import/no-restricted-paths",
			file:     "/src/clean.ts",
			options:  []any{map[string]any{"zones": []any{map[string]any{"target": "./src", "from": "./other"}}}},
		},
		{name: "import/no-extraneous-dependencies no imports", ruleName: "import/no-extraneous-dependencies", file: "/src/clean.ts"},
		{name: "import/no-extraneous-dependencies type-only import", ruleName: "import/no-extraneous-dependencies", file: "/src/type_only_import.ts"},
		{name: "import/no-extraneous-dependencies builtin only", ruleName: "import/no-extraneous-dependencies", file: "/src/builtin_import.ts"},
		{name: "import/no-unresolved builtin only", ruleName: "import/no-unresolved", file: "/src/builtin_import.ts"},
		{name: "import/order relative and builtin only", ruleName: "import/order", file: "/src/order_rel_builtin.ts"},
		{name: "import/no-internal-modules no imports", ruleName: "import/no-internal-modules", file: "/src/clean.ts"},
		{name: "node/file-extension-in-import no imports", ruleName: "node/file-extension-in-import", file: "/src/clean.ts"},
		{name: "node/file-extension-in-import bare only", ruleName: "node/file-extension-in-import", file: "/src/bare_import.ts"},
		{name: "node/no-extraneous-import relative only", ruleName: "node/no-extraneous-import", file: "/src/import_only.ts"},
		{name: "node/no-extraneous-require comment only", ruleName: "node/no-extraneous-require", file: "/src/require_comment.js", globals: map[string]rule.GlobalAccess{"require": rule.GlobalAccessReadonly}},
		{name: "node/no-extraneous-require local only", ruleName: "node/no-extraneous-require", file: "/src/node_builtins_local_require.js", globals: map[string]rule.GlobalAccess{"require": rule.GlobalAccessReadonly, "module": rule.GlobalAccessWritable}},
		{name: "node/no-missing-import no imports", ruleName: "node/no-missing-import", file: "/src/clean.ts"},
		{name: "node/no-missing-import builtin only", ruleName: "node/no-missing-import", file: "/src/builtin_import.ts"},
		{name: "node/no-missing-require comment only", ruleName: "node/no-missing-require", file: "/src/require_comment.js", globals: map[string]rule.GlobalAccess{"require": rule.GlobalAccessReadonly}},
		{name: "node/no-missing-require builtin only", ruleName: "node/no-missing-require", file: "/src/builtin_require.js", globals: map[string]rule.GlobalAccess{"require": rule.GlobalAccessReadonly, "module": rule.GlobalAccessWritable}},
		{name: "node/no-unpublished-import no imports", ruleName: "node/no-unpublished-import", file: "/src/clean.ts"},
		{name: "node/no-unpublished-import builtin only", ruleName: "node/no-unpublished-import", file: "/src/builtin_import.ts"},
		{name: "node/no-unpublished-require comment only", ruleName: "node/no-unpublished-require", file: "/src/require_comment.js", globals: map[string]rule.GlobalAccess{"require": rule.GlobalAccessReadonly}},
		{name: "node/no-unpublished-require builtin only", ruleName: "node/no-unpublished-require", file: "/src/builtin_require.js", globals: map[string]rule.GlobalAccess{"require": rule.GlobalAccessReadonly, "module": rule.GlobalAccessWritable}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, ok := catalog.Lookup(tc.ruleName)
			if !ok {
				t.Fatalf("rule %q not found in catalog", tc.ruleName)
			}
			sf := baseProg.GetSourceFile(root + tc.file)
			if sf == nil {
				t.Fatalf("source file %q not found in program", tc.file)
			}
			var reads lintprogram.ExternalReadTracker
			trackedProg := baseProg.WithExternalReadTracker(&reads)
			env := &rule.RuleEnvironment{
				Settings: tc.settings,
				Globals:  tc.globals,
			}
			rt, langOpts, globals, exported := ruleruntime.NewFileRuntime(
				sf,
				baseProg.FS(),
				baseProg.Options(),
				nil,
				root,
				env,
				new(rule.OptionCache),
			)
			ctx := lintprogram.BindContext(rule.RuleContext{
				SourceFile:      sf,
				Settings:        tc.settings,
				LanguageOptions: langOpts,
				Globals:         globals,
				Exported:        exported,
				Comments:        rt.Comments(),
				Refs:            rt.Refs(),
				BOM:             rt.BOM(),
				DisableManager:  rt.DisableManager(),
			}, trackedProg).
				WithFileCache(rt.FileCache()).
				WithReporter(r.Name, rule.SeverityError, func(rule.RuleDiagnostic) {})

			listeners := r.Run(ctx, tc.options)
			if len(listeners) > 0 {
				var walk func(*tsast.Node) bool
				walk = func(n *tsast.Node) bool {
					if fn := listeners[n.Kind]; fn != nil {
						fn(n)
					}
					n.ForEachChild(walk)
					if fn := listeners[rule.ListenerOnExit(n.Kind)]; fn != nil {
						fn(n)
					}
					return false
				}
				walk(sf.AsNode())
			}

			if reads.ObservedProgram() || reads.ObservedExternalFS() {
				t.Fatalf("rule %q on %s observed Program=%v ExternalFS=%v, want false/false",
					tc.ruleName, tc.file, reads.ObservedProgram(), reads.ObservedExternalFS())
			}
		})
	}
}
