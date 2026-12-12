package scopeanalysis

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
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
}

// JSXFactoryRoot parses a JSX factory or fragment-factory expression such as
// `"React.createElement"` or `"preact.h"` as a TypeScript entity name and
// returns its root identifier, or `""` when empty or invalid.
func JSXFactoryRoot(raw string) string {
	if raw == "" {
		return ""
	}
	if entity := parser.ParseIsolatedEntityName(raw); entity != nil {
		return ast.GetFirstIdentifier(entity).Text()
	}
	return ""
}

// JSXRuntimeFor returns the cached effective JSX runtime configuration for
// TypeScript-aligned lint rules on the current file, honoring leading file
// pragmas, explicit project compiler JSX options, and (when tsconfig leaves
// JSX unspecified, such as bare `preserve`, `react-native`, or unconfigured
// files) `settings.react` overrides, with a conservative classic `"React"`
// fallback.
func JSXRuntimeFor(ctx rule.RuleContext) JSXRuntime {
	return rule.CachedByFile(ctx, jsxRuntimeKey{}, func() JSXRuntime {
		return resolveJSXRuntime(compilerOptionsFor(ctx), ctx.SourceFile, ctx.Settings, true, false)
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
	if program := ctx.Program(); program != nil {
		return program.Options()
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
	if opts == nil {
		opts = &core.CompilerOptions{}
	}
	configured := opts.ConfigFilePath != ""
	preserveConstEnums := opts.ShouldPreserveConstEnums()

	var reactSettings map[string]interface{}
	if !preferCompiler || !hasExplicitCompilerJSX(opts) {
		reactSettings, _ = settings["react"].(map[string]interface{})
	}
	setting := func(name string) string {
		value, _ := reactSettings[name].(string)
		return value
	}
	factoryPragma, fragmentPragma := jsxPragmaArg(file, "jsx"), jsxPragmaArg(file, "jsxfrag")
	factorySettingRoot := JSXFactoryRoot(setting("pragma"))
	fragmentSettingRoot := JSXFactoryRoot(setting("fragment"))

	// Resolve runtime before using factory declarations to infer classic JSX.
	// A stale classic factory never overrides an explicit automatic runtime.
	// Precedence: file pragmas -> explicit settings.react -> compiler options
	// (or file pragmas -> explicit compiler options -> settings.react when
	// preferCompiler is true).
	runtime := jsxPragmaArg(file, "jsxruntime")
	compilerOrFileAutomatic := runtime == "automatic"
	if runtime != "classic" && runtime != "automatic" {
		compilerAutomatic := opts.Jsx == core.JsxEmitReactJSX ||
			opts.Jsx == core.JsxEmitReactJSXDev ||
			opts.JsxImportSource != ""
		switch {
		case jsxPragma(file, "jsximportsource") != nil:
			runtime = "automatic"
			compilerOrFileAutomatic = true
		case setting("runtime") == "classic" || setting("runtime") == "automatic":
			runtime = setting("runtime")
		case compilerAutomatic:
			runtime = "automatic"
			compilerOrFileAutomatic = true
		case opts.Jsx == core.JsxEmitReact:
			runtime = "classic"
		case factoryPragma != "" || fragmentPragma != "" ||
			factorySettingRoot != "" || fragmentSettingRoot != "" ||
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
	// directives override settings and compiler options (matching TypeScript
	// checker's getJsxNamespace and getJsxFragmentFactoryEntity). An
	// unparseable `@jsx` falls back to settings, then compiler options; when
	// `jsxFactory` is specified (even if unparseable), TypeScript ignores
	// `reactNamespace` (TS5053) and falls back to `"React"`. Any `@jsxFrag`
	// suppresses `settings.react.fragment` and `jsxFragmentFactory`.
	namespace := JSXFactoryRoot(opts.ReactNamespace)
	if namespace == "" {
		namespace = "React"
	}
	compilerFactory := namespace
	if opts.JsxFactory != "" {
		if root := JSXFactoryRoot(opts.JsxFactory); root != "" {
			compilerFactory = root
		} else {
			compilerFactory = "React"
		}
	}
	factoryPragmaRoot := JSXFactoryRoot(factoryPragma)
	factory := firstNonEmpty(factoryPragmaRoot, factorySettingRoot, compilerFactory)

	var fragment string
	var fragmentPragmaExplicit bool
	if fragPragma := jsxPragma(file, "jsxfrag"); fragPragma != nil {
		fragment = JSXFactoryRoot(ast.GetPragmaArgument(fragPragma, "factory"))
		fragmentPragmaExplicit = fragment != ""
	} else if fragmentSettingRoot != "" {
		fragment = fragmentSettingRoot
	} else {
		fragment = JSXFactoryRoot(opts.JsxFragmentFactory)
	}
	if fragment == "" && factory != namespace {
		// Under classic emit without an explicit fragment factory, TypeScript
		// emits `factory(<namespace>.Fragment, null)`.
		fragment = namespace
	}
	return JSXRuntime{
		Factory:            factory,
		Fragment:           fragment,
		Configured:         configured,
		FactoryKnown:       configured || factoryPragmaRoot != "",
		FragmentKnown:      configured || fragmentPragmaExplicit,
		PreserveConstEnums: preserveConstEnums,
	}
}

// ResolveJSXFactoryBinding resolves the runtime-emitted value binding of `name`
// at JSX site `node`, matching TypeScript's evaluation scopes (parameter
// defaults, decorators, computed method names, switch discriminants), skipping
// function-body declarations when `node` sits in a function header, skipping
// non-instantiated (type-only) namespaces, and walking past ambient (`declare`)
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
		decls := current.ByName[name]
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

// MayRequireBinding reports whether an import binding named `name` may still be
// required by TypeScript for JSX checking or emit when the file contains JSX.
// Callers invoke this on `CompilerJSXRuntimeFor(ctx)` to withhold destructive
// autofixes whenever lint-only `settings.react` relaxes diagnostics in bare
// `preserve`, `react-native`, or unconfigured files.
func (r JSXRuntime) MayRequireBinding(name string, isTypeOnly bool, hasJSX bool, hasFragment bool) bool {
	if r.Automatic || !hasJSX {
		return false
	}
	if name == r.Factory || (hasFragment && r.Fragment != "" && name == r.Fragment) {
		return true
	}
	if isTypeOnly {
		return false
	}
	if !r.FactoryKnown {
		return true
	}
	return hasFragment && !r.FragmentKnown
}

// ContainsJSXFragment reports whether `file` contains at least one shorthand
// JSX fragment (`<>...</>`).
func ContainsJSXFragment(file *ast.SourceFile) bool {
	if file == nil || file.AsNode().SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
		return false
	}
	return containsJSXFragment(file.AsNode())
}

// JSXTypeNamespaceFor returns the compiler's classic JSX namespace root name
// (for example `"React"`) when TypeScript still resolves `JSX` type namespaces
// through that identifier even though the effective lint runtime (`jsx`) no
// longer marks it as a factory (such as `jsx: "preserve"` paired with
// `settings.react.runtime: "automatic"` or a custom `settings.react.pragma`).
func JSXTypeNamespaceFor(ctx rule.RuleContext, jsx JSXRuntime) string {
	if ctx.TypeChecker == nil {
		return ""
	}
	compiler := CompilerJSXRuntimeFor(ctx)
	if compiler.Automatic || compiler.Factory == "" || (!jsx.Automatic && compiler.Factory == jsx.Factory) {
		return ""
	}
	return compiler.Factory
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
		return resolveJSXRuntime(compilerOptionsFor(ctx), file, ctx.Settings, false, true)
	})
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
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
