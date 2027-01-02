package scopeanalysis

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

type jsxRuntimeKey struct{}

type compilerJSXRuntimeKey struct{}

type classicJSXRuntimeKey struct{}

// JSXRuntime describes how a file's JSX elements and fragments resolve
// implicit factory and fragment-factory bindings according to file pragmas,
// optional `settings.react` overrides, and TypeScript compiler options.
type JSXRuntime struct {
	// Automatic reports whether JSX resolves via an implicit runtime import
	// (`react-jsx`, `react-jsxdev`, `jsxImportSource`, `@jsxImportSource`,
	// `@jsxRuntime automatic`, or `settings.react.runtime: "automatic"`,
	// unless overridden by a higher-precedence classic directive). When true,
	// JSX never consumes local factory or fragment bindings, so Factory and
	// Fragment are empty.
	Automatic bool
	// Factory is the root identifier consumed implicitly by JSX elements and
	// fragments in non-automatic modes (for example "React" or "h"), or empty
	// in automatic mode.
	Factory string
	// Fragment is the root identifier consumed implicitly by JSX fragments in
	// non-automatic modes when explicitly configured or distinct from Factory,
	// or empty in automatic mode or when fragments reuse Factory's namespace.
	Fragment string
	// Configured reports whether the owning Program came from a tsconfig.
	Configured bool
	// FactoryKnown and FragmentKnown report whether Factory / Fragment were
	// determined by a loaded tsconfig, an explicit compiler/file automatic
	// runtime, or a parsed `@jsx` / `@jsxFrag` pragma rather than a lint-only
	// setting or unconfigured fallback.
	FactoryKnown       bool
	FragmentKnown      bool
	PreserveConstEnums bool
	// A direct identifier lookup can be safe even when a member access
	// rooted at the same binding could invoke a getter.
	directFactory, directFragment bool
}

// JSXFactoryRoot parses a JSX factory or fragment-factory expression such as
// `"React.createElement"` or `"preact.h"` as a TypeScript entity name and
// returns its root identifier, or `""` when empty or invalid.
func JSXFactoryRoot(raw string) string {
	return parseJSXName(raw).root
}

type jsxName struct {
	root   string
	direct bool
}

func parseJSXName(raw string) jsxName {
	if raw != "" {
		if entity := parser.ParseIsolatedEntityName(raw); entity != nil {
			return jsxName{root: ast.GetFirstIdentifier(entity).Text(), direct: ast.IsIdentifier(entity)}
		}
	}
	return jsxName{}
}

// JSXRuntimeFor returns the cached effective JSX runtime configuration for
// TypeScript-aligned lint rules on the current file, honoring leading file
// pragmas, explicit project compiler JSX options, and (when tsconfig leaves
// JSX unspecified, such as bare `preserve`, `react-native`, or unconfigured
// files) `settings.react` overrides, with a conservative classic `"React"`
// fallback.
func JSXRuntimeFor(ctx rule.RuleContext) JSXRuntime {
	return rule.CachedByFile(ctx, jsxRuntimeKey{}, func() JSXRuntime {
		return resolveJSXRuntimeWithLanguageOptions(compilerOptionsFor(ctx), ctx.SourceFile, ctx.Settings, ctx.LanguageOptions, true, false)
	})
}

// CompilerJSXRuntimeFor returns the cached TypeScript compiler JSX runtime for
// the current file, derived solely from compiler options and leading file
// pragmas (ignoring lint-only `settings.react` overrides). Use this only when
// reasoning about TypeScript's own emit or type-checking behavior.
func CompilerJSXRuntimeFor(ctx rule.RuleContext) JSXRuntime {
	return rule.CachedByFile(ctx, compilerJSXRuntimeKey{}, func() JSXRuntime {
		return ResolveJSXRuntime(compilerOptionsFor(ctx), ctx.SourceFile)
	})
}

// ResolveJSXRuntime resolves the effective TypeScript compiler JSX runtime and
// implicit factory bindings for `(opts, file)` following TypeScript's checker
// and JSX emit:
//
//   - Any automatic runtime (`ast.GetJSXImplicitImportBase(opts, file) != ""`,
//     covering `react-jsx`, `react-jsxdev`, `jsxImportSource`,
//     `@jsxImportSource`, and `@jsxRuntime automatic` unless overridden by
//     `@jsxRuntime classic`) leaves Factory and Fragment empty, ignoring stale
//     or conflicting classic factory options and pragmas.
//   - Classic, preserve, react-native, and syntax-only files resolve per-file
//     `@jsx` / `@jsxFrag` pragmas first, then `jsxFactory` /
//     `jsxFragmentFactory`, then `reactNamespace` / `"React"`.
func ResolveJSXRuntime(opts *core.CompilerOptions, file *ast.SourceFile) JSXRuntime {
	return resolveJSXRuntime(opts, file, nil, false, false)
}

func hasExplicitCompilerJSX(opts *core.CompilerOptions) bool {
	return opts.Jsx == core.JsxEmitReact ||
		opts.Jsx == core.JsxEmitReactJSX ||
		opts.Jsx == core.JsxEmitReactJSXDev ||
		opts.JsxImportSource != "" ||
		opts.JsxFactory != "" ||
		opts.JsxFragmentFactory != "" ||
		opts.ReactNamespace != ""
}

func compilerOptionsFor(ctx rule.RuleContext) *core.CompilerOptions {
	if prog := program.FromContext(&ctx); prog != nil {
		return prog.Options()
	}
	return nil
}

func resolveJSXRuntime(
	opts *core.CompilerOptions,
	file *ast.SourceFile,
	settings map[string]interface{},
	preferCompiler bool,
	requireExplicitClassic bool,
) JSXRuntime {
	return resolveJSXRuntimeWithLanguageOptions(opts, file, settings, rule.LanguageOptions{}, preferCompiler, requireExplicitClassic)
}

func resolveJSXRuntimeWithLanguageOptions(
	opts *core.CompilerOptions,
	file *ast.SourceFile,
	settings map[string]interface{},
	langOpts rule.LanguageOptions,
	preferCompiler bool,
	requireExplicitClassic bool,
) JSXRuntime {
	if opts == nil {
		opts = &core.CompilerOptions{}
	}
	configured := opts.ConfigFilePath != ""
	preserveConstEnums := opts.ShouldPreserveConstEnums()

	var reactSettings map[string]interface{}
	var parserJSX rule.LanguageOptions
	if !preferCompiler || !hasExplicitCompilerJSX(opts) {
		reactSettings, _ = settings["react"].(map[string]interface{})
		parserJSX = langOpts
	}
	setting := func(name string) string {
		value, _ := reactSettings[name].(string)
		return value
	}
	factoryPragma := parseJSXName(jsxPragmaArg(file, "jsx"))
	fragmentPragma := jsxPragma(file, "jsxfrag")
	fragmentName := parseJSXName(ast.GetPragmaArgument(fragmentPragma, "factory"))
	parserFactory := parseJSXName(parserJSX.JSXPragma)
	parserFragment := parseJSXName(parserJSX.JSXFragmentName)
	parserAutomatic := parserJSX.JSXPragmaSet && parserJSX.JSXPragma == ""
	parserFragmentDisabled := parserJSX.JSXFragmentNameSet && parserJSX.JSXFragmentName == ""
	factorySetting := parseJSXName(setting("pragma"))
	fragmentSetting := parseJSXName(setting("fragment"))

	// A transform consuming preserved JSX still needs its file factories.
	// Core JS rules honor an explicit lint runtime even with stale factories.
	hasFileFactory := factoryPragma.root != "" || fragmentName.root != ""
	settingRuntime := setting("runtime")
	if preferCompiler && hasFileFactory {
		settingRuntime = ""
	}
	runtime := jsxPragmaArg(file, "jsxruntime")
	compilerOrFileAutomatic := runtime == "automatic"
	if runtime != "classic" && runtime != "automatic" {
		compilerAutomatic := ast.GetJSXImplicitImportBase(opts, file) != ""
		switch {
		case jsxPragma(file, "jsximportsource") != nil:
			runtime = "automatic"
			compilerOrFileAutomatic = true
		case parserAutomatic && !hasFileFactory:
			runtime = "automatic"
		case settingRuntime == "classic" || settingRuntime == "automatic":
			runtime = settingRuntime
		case compilerAutomatic:
			runtime = "automatic"
			compilerOrFileAutomatic = true
		case hasFileFactory || opts.Jsx == core.JsxEmitReact ||
			parserFactory.root != "" || parserFragment.root != "" ||
			factorySetting.root != "" || fragmentSetting.root != "" ||
			opts.JsxFactory != "" || opts.JsxFragmentFactory != "" || opts.ReactNamespace != "":
			runtime = "classic"
		case !requireExplicitClassic:
			runtime = "classic"
		}
	}
	if runtime != "classic" {
		automatic := runtime == "automatic"
		known := configured || compilerOrFileAutomatic
		return JSXRuntime{
			Automatic:          automatic,
			Configured:         configured,
			FactoryKnown:       known,
			FragmentKnown:      known,
			PreserveConstEnums: preserveConstEnums,
		}
	}

	// In classic/preserved/syntax-only modes, per-file `@jsx` and `@jsxFrag`
	// directives override parserOptions, settings, and compiler options
	// (matching TypeScript checker's getJsxNamespace and
	// getJsxFragmentFactoryEntity). An unparseable `@jsx` falls back to
	// parserOptions, settings, then compiler options; when `jsxFactory` is
	// specified (even if unparseable), TypeScript ignores `reactNamespace`
	// (TS5053) and falls back to `"React"`. Any `@jsxFrag` suppresses
	// `parserOptions.jsxFragmentName`, `settings.react.fragment`, and
	// `jsxFragmentFactory`.
	namespace := JSXFactoryRoot(opts.ReactNamespace)
	if namespace == "" {
		namespace = "React"
	}
	compilerFactory := jsxName{root: namespace} // <namespace>.createElement
	if opts.JsxFactory != "" {
		compilerFactory = firstJSXName(parseJSXName(opts.JsxFactory), jsxName{root: "React"})
	}
	factory := firstJSXName(factoryPragma, parserFactory, factorySetting, compilerFactory)

	fragment := fragmentName
	if fragmentPragma == nil {
		if parserFragmentDisabled {
			fragment = jsxName{}
		} else {
			fragment = firstJSXName(parserFragment, fragmentSetting, parseJSXName(opts.JsxFragmentFactory))
		}
	}
	if fragment.root == "" && !parserFragmentDisabled && factory.root != namespace {
		// Under classic emit without an explicit fragment factory, TypeScript
		// emits `factory(<namespace>.Fragment, null)`.
		fragment.root = namespace
	}
	return JSXRuntime{
		Factory:            factory.root,
		Fragment:           fragment.root,
		directFactory:      factory.direct,
		directFragment:     fragment.direct,
		Configured:         configured,
		FactoryKnown:       configured || factoryPragma.root != "",
		FragmentKnown:      configured || fragmentName.root != "",
		PreserveConstEnums: preserveConstEnums,
	}
}

// ResolveJSXFactoryBinding resolves the runtime-emitted value binding of `name`
// at JSX site `node`, matching TypeScript's evaluation scopes (parameter
// defaults, decorators, computed method names, switch discriminants), skipping
// function-body declarations when `node` sits in a function header, skipping
// erased const enums and namespaces, and walking past ambient (`declare`)
// or bodyless declarations that emit no local runtime binding.
//
// It returns `(decls, true)` when `name` resolves to an emitted lexical binding
// in the file, `(nil, true)` when `name` resolves to a non-arrow function's
// implicit `arguments` binding, and `(nil, false)` when `name` escapes to the
// global environment.
func ResolveJSXFactoryBinding(
	manager *scope.Manager,
	node *ast.Node,
	name string,
	preserveConstEnums bool,
) ([]*scope.Variable, bool) {
	var emitted []*scope.Variable
	resolved := WalkJSXFactoryBindings(manager, node, name, preserveConstEnums, func(decls []*scope.Variable, isEmitted bool) {
		if isEmitted {
			emitted = decls
		}
	})
	return emitted, resolved
}

// WalkJSXFactoryBindings walks lexical scopes outward from `node` resolving
// classic JSX factory `name`. It invokes `visit(decls, false)` at most once for
// the nearest ambient (`declare`) value declaration that TypeScript uses for
// type-checking but erases at emit time, and `visit(decls, true)` for the
// runtime-emitted binding where lookup terminates. It returns true when lookup
// terminates at an emitted binding or a non-arrow function's implicit
// `arguments` binding, and false when lookup escapes to the global environment.
func WalkJSXFactoryBindings(
	manager *scope.Manager,
	node *ast.Node,
	name string,
	preserveConstEnums bool,
	visit func(decls []*scope.Variable, emitted bool),
) bool {
	if manager == nil || node == nil || name == "" {
		return false
	}
	pos := node.Pos()
	seenAmbient := false
	for current := manager.EvaluationScope(node); current != nil; current = current.Parent {
		decls := current.Declarations(name)
		hasEmitted, hasAmbient := classifyJSXValueBindingsAt(current, pos, decls, preserveConstEnums)
		if hasEmitted {
			if visit != nil {
				visit(decls, true)
			}
			return true
		}
		if hasAmbient && !seenAmbient {
			seenAmbient = true
			if visit != nil {
				visit(decls, false)
			}
		}
		if name == "arguments" && current.Kind == scope.KindFunction && current.Block != nil &&
			current.Block.Kind != ast.KindArrowFunction && current.Block.Body() != nil {
			return true
		}
	}
	return false
}

func functionHeaderBodyPos(s *scope.Scope, pos int) int {
	if s.Kind == scope.KindFunction && s.Block != nil {
		if body := s.Block.Body(); body != nil && pos < body.Pos() {
			return body.Pos()
		}
	}
	return -1
}

func classifyJSXValueBindingsAt(s *scope.Scope, pos int, decls []*scope.Variable, preserveConstEnums bool) (hasEmitted, hasAmbient bool) {
	if len(decls) == 0 {
		return false, false
	}
	bodyPos := functionHeaderBodyPos(s, pos)
	for _, decl := range decls {
		if bodyPos >= 0 && (decl.ID == nil || decl.ID.Pos() >= bodyPos) {
			continue
		}
		if !decl.Kind.DeclaresValue() {
			continue
		}
		if decl.Kind == scope.DefEnumName && !preserveConstEnums && decl.DefNode != nil && ast.IsEnumConst(decl.DefNode) {
			continue
		}
		if decl.Kind == scope.DefNamespaceName &&
			decl.DefNode != nil && decl.DefNode.Kind == ast.KindModuleDeclaration &&
			!ast.IsInstantiatedModule(decl.DefNode, preserveConstEnums) {
			continue
		}
		if decl.DeclareModifier || (decl.Kind == scope.DefFunctionName && decl.DefNode != nil && decl.DefNode.Body() == nil) {
			hasAmbient = true
			continue
		}
		hasEmitted = true
	}
	return hasEmitted, hasAmbient
}

// RequiresUnknownName reports whether JSX in `file` may invoke a classic
// factory or fragment factory whose name only an unseen tsconfig determines
// (for example, linting with `parserOptions.project: false` or an unmatched
// file). Automatic runtimes never require an unknown local binding.
func (r JSXRuntime) RequiresUnknownName(file *ast.SourceFile) bool {
	if r.Automatic || (r.FactoryKnown && r.FragmentKnown) {
		return false
	}
	if file == nil || file.AsNode().SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
		return false
	}
	// Every classic JSX element and fragment calls the factory; only
	// fragments also need the fragment factory.
	return !r.FactoryKnown || containsJSXFragment(file.AsNode())
}

// MayRequireBinding applies to files containing JSX. A type-only import can
// supply Factory.JSX or be resolved by the checker as a fragment factory in
// preserve mode. Syntax alone cannot exclude either use.
func (r JSXRuntime) MayRequireBinding(name string, hasFragment bool) bool {
	if r.Automatic {
		return false
	}
	return !r.FactoryKnown || name == r.Factory ||
		(hasFragment && (!r.FragmentKnown || (r.Fragment != "" && name == r.Fragment)))
}

// ContainsJSXFragment reports whether `file` contains at least one shorthand
// JSX fragment (`<>...</>`).
func ContainsJSXFragment(file *ast.SourceFile) bool {
	if file == nil || file.AsNode().SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
		return false
	}
	return containsJSXFragment(file.AsNode())
}

// CompilerReadsJSXImport checks the alias that TypeScript credits as a
// value in markJsxAliasReferenced. An ambient declaration may satisfy the
// checker even though the emitted factory call resolves to an outer import.
func CompilerReadsJSXImport(ctx rule.RuleContext, node *ast.Node, binding *scope.Variable) bool {
	if ctx.TypeChecker == nil || binding.Kind != scope.DefImport {
		return false
	}
	jsx := CompilerJSXRuntimeFor(ctx)
	// At an opening fragment the checker resolves the fragment namespace
	// independently of a file's @jsx directive, then credits the factory.
	if !jsx.Configured || jsx.Automatic {
		return false
	}
	if binding.Name != jsx.Factory &&
		(node.Kind != ast.KindJsxOpeningFragment || binding.Name != ctx.TypeChecker.GetJsxNamespace(node)) {
		return false
	}
	flags := ast.SymbolFlagsValue
	if opts := compilerOptionsFor(ctx); opts.Jsx == core.JsxEmitPreserve || opts.Jsx == core.JsxEmitReactNative {
		flags &^= ast.SymbolFlagsEnum
	}
	if ast.IsJsxOpeningLikeElement(node) {
		node = node.TagName()
	}
	if sym := ctx.TypeChecker.ResolveName(binding.Name, node, flags, false); sym != nil {
		for _, decl := range sym.Declarations() {
			if decl.Name() == binding.ID {
				return true
			}
		}
	}
	return false
}

// JSXTypeNamespaceFor returns the compiler's classic namespace root. A
// same-named value (for example a function parameter) can shadow a factory
// without shadowing the namespace that supplies its JSX types.
func JSXTypeNamespaceFor(ctx rule.RuleContext) string {
	if ctx.TypeChecker == nil {
		return ""
	}
	return CompilerJSXRuntimeFor(ctx).Factory
}

// ResolveJSXTypeNamespaceBinding resolves `name` as a namespace at JSX site
// `node` through `tc` (mirroring TypeScript's `getJsxNamespaceAt`) and returns
// the resolved symbol when it exports a `JSX` namespace.
func ResolveJSXTypeNamespaceBinding(tc *checker.Checker, node *ast.Node, name string) *ast.Symbol {
	if tc == nil || node == nil || name == "" {
		return nil
	}
	sym := tc.ResolveName(name, node, ast.SymbolFlagsNamespace, false /*excludeGlobals*/)
	if !symbolProvidesJSXNamespace(tc, sym) {
		return nil
	}
	return sym
}

func symbolProvidesJSXNamespace(tc *checker.Checker, sym *ast.Symbol) bool {
	if tc == nil || sym == nil {
		return false
	}
	target := tc.SkipAlias(sym)
	if target == nil || tc.IsUnknownSymbol(target) {
		return false
	}
	if merged := tc.GetMergedSymbol(target); merged != nil {
		target = merged
	}
	var jsx *ast.Symbol
	if target.Flags()&ast.SymbolFlagsModule != 0 {
		jsx = tc.TryGetMemberInModuleExports(checker.JsxNames.JSX, target)
	} else if exports := target.Exports(); exports != nil {
		jsx = exports.Get(checker.JsxNames.JSX)
	}
	if jsx == nil {
		return false
	}
	jsx = tc.SkipAlias(jsx)
	if jsx == nil || tc.IsUnknownSymbol(jsx) {
		return false
	}
	if merged := tc.GetMergedSymbol(jsx); merged != nil {
		jsx = merged
	}
	return jsx.Flags()&ast.SymbolFlagsNamespace != 0
}

// ClassicJSXRuntimeWithReactSettings resolves implicit JSX factory bindings for
// core JavaScript rules (such as ESLint's `no-unused-vars` and
// `no-useless-assignment`) that honor `settings.react` overrides and require an
// explicit classic runtime or factory declaration in preserve-mode files rather
// than marking `React` implicitly.
func ClassicJSXRuntimeWithReactSettings(ctx rule.RuleContext) JSXRuntime {
	file := ctx.SourceFile
	if file == nil || file.LanguageVariant != core.LanguageVariantJSX {
		return JSXRuntime{}
	}
	return rule.CachedByFile(ctx, classicJSXRuntimeKey{}, func() JSXRuntime {
		return resolveJSXRuntimeWithLanguageOptions(compilerOptionsFor(ctx), file, ctx.Settings, ctx.LanguageOptions, false, true)
	})
}

func firstJSXName(values ...jsxName) jsxName {
	for _, name := range values {
		if name.root != "" {
			return name
		}
	}
	return jsxName{}
}

func jsxPragma(file *ast.SourceFile, name string) *ast.Pragma {
	if file == nil {
		return nil
	}
	return ast.GetPragmaFromSourceFile(file, name)
}

func jsxPragmaArg(file *ast.SourceFile, name string) string {
	return ast.GetPragmaArgument(jsxPragma(file, name), "factory")
}

func containsJSXFragment(root *ast.Node) bool {
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindJsxFragment {
			return true
		}
		return node.SubtreeFacts()&ast.SubtreeContainsJsx != 0 && node.ForEachChild(visit)
	}
	return root.ForEachChild(visit)
}
