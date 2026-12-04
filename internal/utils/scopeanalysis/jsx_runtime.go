package scopeanalysis

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

type jsxRuntimeKey struct{}

// JSXRuntime describes how a file's JSX elements and fragments resolve
// implicit factory and fragment-factory bindings according to TypeScript's
// compiler options and leading file pragmas.
type JSXRuntime struct {
	// Automatic reports whether TypeScript resolves JSX via an implicit
	// runtime import (`react-jsx`, `react-jsxdev`, `jsxImportSource`,
	// `@jsxImportSource`, or `@jsxRuntime automatic`, unless overridden by
	// `@jsxRuntime classic`). When true, JSX never consumes local factory or
	// fragment bindings, so Factory and Fragment are empty.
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
	// EmitsJSX reports whether TypeScript's compiler options instruct `tsc` to
	// transform JSX into factory or jsx-runtime calls (`react`, `react-jsx`, or
	// `react-jsxdev`) rather than preserving JSX syntax (`preserve`,
	// `react-native`, or unset).
	EmitsJSX bool
	// FactoryKnown and FragmentKnown report whether Factory / Fragment were
	// determined by a loaded tsconfig, an explicit automatic runtime, or a
	// parsed `@jsx` / `@jsxFrag` pragma rather than a tsconfig-less fallback.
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

// JSXRuntimeFor returns the cached TypeScript JSX runtime configuration for
// the current file.
func JSXRuntimeFor(ctx rule.RuleContext) JSXRuntime {
	return rule.CachedByFile(ctx, jsxRuntimeKey{}, func() JSXRuntime {
		var opts *core.CompilerOptions
		if program := ctx.Program(); program != nil {
			opts = program.Options()
		}
		return ResolveJSXRuntime(opts, ctx.SourceFile)
	})
}

// ResolveJSXRuntime resolves the effective JSX runtime and implicit factory
// bindings for `(opts, file)` following TypeScript's checker and JSX emit:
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
	if opts == nil {
		opts = &core.CompilerOptions{}
	}
	configured := opts.ConfigFilePath != ""
	emitsJSX := jsxModeEmits(opts.Jsx)
	preserveConstEnums := opts.ShouldPreserveConstEnums()

	if ast.GetJSXImplicitImportBase(opts, file) != "" {
		return JSXRuntime{
			Automatic:          true,
			Configured:         configured,
			EmitsJSX:           emitsJSX,
			FactoryKnown:       true,
			FragmentKnown:      true,
			PreserveConstEnums: preserveConstEnums,
		}
	}

	namespace := JSXFactoryRoot(opts.ReactNamespace)
	if namespace == "" {
		namespace = "React"
	}

	// In classic/preserved/syntax-only modes, per-file `@jsx` and `@jsxFrag`
	// directives override compiler options (matching TypeScript checker's
	// getJsxNamespace and getJsxFragmentFactoryEntity). An unparseable `@jsx`
	// falls back to compiler options; when `jsxFactory` is specified (even if
	// unparseable), TypeScript ignores `reactNamespace` (TS5053) and falls back
	// to `"React"`. Any `@jsxFrag` suppresses `jsxFragmentFactory`.
	factoryPragma := JSXFactoryRoot(jsxPragmaArg(file, "jsx"))
	factory := factoryPragma
	if factory == "" {
		if opts.JsxFactory != "" {
			factory = JSXFactoryRoot(opts.JsxFactory)
			if factory == "" {
				factory = "React"
			}
		} else {
			factory = namespace
		}
	}

	var fragment string
	if fragPragma := ast.GetPragmaFromSourceFile(file, "jsxfrag"); fragPragma != nil {
		fragment = JSXFactoryRoot(ast.GetPragmaArgument(fragPragma, "factory"))
	} else {
		fragment = JSXFactoryRoot(opts.JsxFragmentFactory)
	}

	factoryKnown := configured || factoryPragma != ""
	fragmentKnown := configured || fragment != ""
	if fragment == "" && factory != namespace {
		// Under classic emit without an explicit fragment factory, TypeScript
		// emits `factory(<namespace>.Fragment, null)`.
		fragment = namespace
	}

	return JSXRuntime{
		Factory:            factory,
		Fragment:           fragment,
		Configured:         configured,
		EmitsJSX:           emitsJSX,
		FactoryKnown:       factoryKnown,
		FragmentKnown:      fragmentKnown,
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

// ClassicJSXRuntimeWithReactSettings resolves implicit JSX factory bindings for
// core JavaScript rules (such as ESLint's `no-unused-vars`) that honor
// `settings.react` overrides and require an explicit classic runtime or factory
// declaration in preserve-mode files rather than marking `React` implicitly.
func ClassicJSXRuntimeWithReactSettings(ctx rule.RuleContext) JSXRuntime {
	file := ctx.SourceFile
	if file == nil || file.SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
		return JSXRuntime{}
	}
	opts := &core.CompilerOptions{}
	if program := ctx.Program(); program != nil && program.Options() != nil {
		opts = program.Options()
	}
	configured := opts.ConfigFilePath != ""
	emitsJSX := jsxModeEmits(opts.Jsx)
	preserveConstEnums := opts.ShouldPreserveConstEnums()

	reactSettings, _ := ctx.Settings["react"].(map[string]interface{})
	setting := func(name string) string {
		value, _ := reactSettings[name].(string)
		return value
	}
	factoryPragma, fragmentPragma := jsxPragmaArg(file, "jsx"), jsxPragmaArg(file, "jsxfrag")
	factorySetting, fragmentSetting := setting("pragma"), setting("fragment")

	// Resolve an explicit runtime before using factory declarations to infer
	// classic JSX. A stale factory never overrides an explicit automatic
	// runtime. File pragmas override settings; settings override compiler
	// options.
	runtime := jsxPragmaArg(file, "jsxruntime")
	if runtime != "classic" && runtime != "automatic" {
		switch {
		case jsxPragmaArg(file, "jsximportsource") != "":
			runtime = "automatic"
		case setting("runtime") == "classic" || setting("runtime") == "automatic":
			runtime = setting("runtime")
		case ast.GetJSXImplicitImportBase(opts, file) != "":
			runtime = "automatic"
		case opts.Jsx == core.JsxEmitReact:
			runtime = "classic"
		case factoryPragma != "" || fragmentPragma != "" ||
			factorySetting != "" || fragmentSetting != "" ||
			opts.JsxFactory != "" || opts.JsxFragmentFactory != "" || opts.ReactNamespace != "":
			runtime = "classic"
		}
	}
	if runtime != "classic" {
		automatic := runtime == "automatic"
		return JSXRuntime{
			Automatic:          automatic,
			Configured:         configured,
			EmitsJSX:           emitsJSX,
			FactoryKnown:       automatic || configured,
			FragmentKnown:      automatic || configured,
			PreserveConstEnums: preserveConstEnums,
		}
	}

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
	factorySettingRoot := JSXFactoryRoot(factorySetting)
	factory := firstNonEmpty(factoryPragmaRoot, factorySettingRoot, compilerFactory)

	var fragment string
	var fragmentExplicit bool
	if fragPragma := ast.GetPragmaFromSourceFile(file, "jsxfrag"); fragPragma != nil {
		fragment = JSXFactoryRoot(ast.GetPragmaArgument(fragPragma, "factory"))
		fragmentExplicit = fragment != ""
	} else if fragmentSettingRoot := JSXFactoryRoot(fragmentSetting); fragmentSettingRoot != "" {
		fragment = fragmentSettingRoot
		fragmentExplicit = true
	} else {
		fragment = JSXFactoryRoot(opts.JsxFragmentFactory)
	}
	if fragment == "" && factory != namespace {
		fragment = namespace
	}
	return JSXRuntime{
		Factory:            factory,
		Fragment:           fragment,
		Configured:         configured,
		EmitsJSX:           emitsJSX,
		FactoryKnown:       configured || factoryPragmaRoot != "" || factorySettingRoot != "",
		FragmentKnown:      configured || fragmentExplicit,
		PreserveConstEnums: preserveConstEnums,
	}
}

func jsxModeEmits(mode core.JsxEmit) bool {
	return mode == core.JsxEmitReact || mode == core.JsxEmitReactJSX || mode == core.JsxEmitReactJSXDev
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func jsxPragmaArg(file *ast.SourceFile, name string) string {
	return ast.GetPragmaArgument(ast.GetPragmaFromSourceFile(file, name), "factory")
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
