package class_methods_use_this

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed class_methods_use_this.schema.json
var schemaJSON []byte

// ClassMethodsUseThisRule mirrors @typescript-eslint/class-methods-use-this,
// which extends ESLint core's class-methods-use-this with two TS-specific
// options: `ignoreOverrideMethods` and `ignoreClassesThatImplementAnInterface`.
//
// https://typescript-eslint.io/rules/class-methods-use-this
var ClassMethodsUseThisRule = rule.CreateRule(rule.Rule{
	Name:   "class-methods-use-this",
	Schema: rule.NewSchema(schemaJSON),
	Run:    run,
})

type ignoreClassesMode int

const (
	ignoreClassesOff ignoreClassesMode = iota
	ignoreClassesAll
	ignoreClassesPublicFields
)

type ruleOptions struct {
	enforceForClassFields bool
	exceptMethods         map[string]struct{}
	ignoreClasses         ignoreClassesMode
	ignoreOverrideMethods bool
}

// parseOptions extracts the rule options. Defaults match the upstream
// `defaultOptions`: `enforceForClassFields: true`, all other flags off.
func parseOptions(raw []any) ruleOptions {
	opts := ruleOptions{enforceForClassFields: true}
	if len(raw) == 0 {
		return opts
	}
	m, _ := raw[0].(map[string]interface{})

	if v, ok := m["enforceForClassFields"]; ok {
		if b, ok := v.(bool); ok {
			opts.enforceForClassFields = b
		}
	}
	if v, ok := m["exceptMethods"]; ok {
		if arr, ok := v.([]interface{}); ok {
			opts.exceptMethods = make(map[string]struct{}, len(arr))
			for _, it := range arr {
				if s, ok := it.(string); ok {
					opts.exceptMethods[s] = struct{}{}
				}
			}
		}
	}
	if v, ok := m["ignoreClassesThatImplementAnInterface"]; ok {
		switch t := v.(type) {
		case bool:
			if t {
				opts.ignoreClasses = ignoreClassesAll
			}
		case string:
			if t == "public-fields" {
				opts.ignoreClasses = ignoreClassesPublicFields
			}
		}
	}
	if v, ok := m["ignoreOverrideMethods"]; ok {
		if b, ok := v.(bool); ok {
			opts.ignoreOverrideMethods = b
		}
	}
	return opts
}

var defaultRuleOptions = ruleOptions{enforceForClassFields: true}

type stackEntry struct {
	classNode *ast.Node // ClassDeclaration / ClassExpression — nil when no member
	member    *ast.Node // MethodDeclaration / GetAccessor / SetAccessor / Constructor / PropertyDeclaration — nil when anonymous
	usesThis  bool
}

func run(ctx rule.RuleContext, options []any) rule.RuleListeners {
	if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "class") {
		return nil
	}
	var opts ruleOptions
	if len(options) == 0 {
		opts = defaultRuleOptions
	} else {
		opts = rule.CachedByOptions(ctx, options, func() ruleOptions {
			return parseOptions(options)
		})
	}
	return buildListeners(ctx, opts)
}

func buildListeners(ctx rule.RuleContext, opts ruleOptions) rule.RuleListeners {
	var stack []stackEntry
	classDepth := 0

	// pushMember pushes a class-member context whose `member` is the given
	// node. Mirrors upstream's pushContext(member) when the member's parent
	// is a ClassBody (i.e., a real class member, not an object literal /
	// type-literal method).
	pushMember := func(member *ast.Node) {
		parent := member.Parent
		if parent != nil && ast.IsClassLike(parent) {
			stack = append(stack, stackEntry{classNode: parent, member: member})
			return
		}
		stack = append(stack, stackEntry{})
	}

	// pushAnonymous pushes a context with no member. Used for nested
	// function-likes that are not class members (e.g. inside a method body),
	// for class static blocks, and for the value-visit slot of a class field
	// (mirroring upstream's `PropertyDefinition > *.key:exit → pushContext()`).
	pushAnonymous := func() {
		stack = append(stack, stackEntry{})
	}

	popContext := func() (stackEntry, bool) {
		n := len(stack)
		if n == 0 {
			return stackEntry{}, false
		}
		old := stack[n-1]
		stack = stack[:n-1]
		return old, true
	}

	// classImplementsInterface reports whether the class node has an
	// `implements` heritage clause. Mirrors upstream's
	// `stackContext.class.implements.length > 0`.
	classImplementsInterface := func(classNode *ast.Node) bool {
		if classNode == nil {
			return false
		}
		hc := utils.GetHeritageClauses(classNode)
		if hc == nil {
			return false
		}
		for _, clause := range hc.Nodes {
			if clause == nil || utils.IsJSDocSyntaxNode(clause) {
				continue
			}
			hcNode := clause.AsHeritageClause()
			if hcNode == nil {
				continue
			}
			if hcNode.Token == ast.KindImplementsKeyword && hcNode.Types != nil {
				for _, heritageType := range hcNode.Types.Nodes {
					if !utils.IsJSDocSyntaxNode(heritageType) {
						return true
					}
				}
			}
		}
		return false
	}

	// isPublicField mirrors upstream's `isPublicField`: true when the
	// member has no `private` / `protected` accessibility modifier.
	//
	// PrivateIdentifier (`#x`) keys cannot syntactically carry an
	// accessibility modifier in TypeScript, so `isPublicField` always
	// returns `true` for them. Under `ignoreClassesThatImplementAnInterface:
	// 'public-fields'` this means `#`-keyed members of an `implements`-class
	// are *skipped* (treated as public). This is upstream's intentional
	// behaviour — the rule keys off the modifier, not the `#` prefix.
	isPublicField := func(member *ast.Node) bool {
		flags := utils.ESTreeModifierFlags(member)
		return flags&(ast.ModifierFlagsPrivate|ast.ModifierFlagsProtected) == 0
	}

	// isComputedKey reports whether the member's property-key is a
	// ComputedPropertyName. Upstream uses `node.computed`; tsgo encodes it
	// via the name node's kind.
	isComputedKey := func(member *ast.Node) bool {
		n := ast.GetNameOfDeclaration(member)
		return n != nil && n.Kind == ast.KindComputedPropertyName
	}

	// memberKey returns the canonical key used to match against
	// `exceptMethods`. Mirrors upstream's `(hashIfNeeded) + getStaticMemberAccessValue(node)`:
	// PrivateIdentifier text already carries the `#` prefix in tsgo, so no
	// additional prefixing is needed. Returns ("", false) when the key is
	// not statically resolvable (handled by callers as "no match").
	memberKey := func(member *ast.Node) (string, bool) {
		n := ast.GetNameOfDeclaration(member)
		if n == nil {
			return "", false
		}
		if n.Kind == ast.KindPrivateIdentifier {
			return n.AsPrivateIdentifier().Text, true
		}
		return utils.GetStaticPropertyName(n)
	}

	// isIncludedInstanceMethod mirrors upstream's predicate of the same
	// name. Order matches upstream so the early-out cases short-circuit
	// before the exceptMethods set lookup.
	isIncludedInstanceMethod := func(member *ast.Node) bool {
		if member == nil {
			return false
		}
		// static members and constructors are exempt.
		if ast.HasSyntacticModifier(member, ast.ModifierFlagsStatic) {
			return false
		}
		if member.Kind == ast.KindConstructor {
			return false
		}
		// Class fields (regular + auto-accessor) only participate when
		// `enforceForClassFields` is on (default true). Both shapes land
		// on KindPropertyDeclaration in tsgo — the `accessor` keyword is
		// modeled as `ModifierFlagsAccessor` on a PropertyDeclaration.
		if member.Kind == ast.KindPropertyDeclaration && !opts.enforceForClassFields {
			return false
		}
		// Computed keys: always included, regardless of `exceptMethods`
		// (upstream's `if (node.computed || exceptMethods.size === 0) return true`).
		if isComputedKey(member) {
			return true
		}
		if len(opts.exceptMethods) == 0 {
			return true
		}
		name, ok := memberKey(member)
		if !ok {
			return true
		}
		_, found := opts.exceptMethods[name]
		return !found
	}

	// classFieldOfFunctionLike returns the surrounding PropertyDeclaration
	// when `node` is the initializer of a class field, walking through any
	// ParenthesizedExpression wrappers. ESTree elides parentheses, so
	// upstream's `PropertyDefinition > ArrowFunctionExpression.value` selector
	// matches whether or not the arrow is paren-wrapped; tsgo preserves the
	// parens, so we recover the same shape via `ast.WalkUpParenthesizedExpressions`.
	classFieldOfFunctionLike := func(node *ast.Node) *ast.Node {
		parent := node.Parent
		if parent == nil {
			return nil
		}
		// WalkUpParenthesizedExpressions advances past ParenthesizedExpression
		// ancestors; passes through unchanged when `parent` is not itself a
		// paren (covering the common, non-wrapped case).
		parent = ast.WalkUpParenthesizedExpressions(parent)
		if parent != nil && parent.Kind == ast.KindPropertyDeclaration {
			return parent
		}
		return nil
	}

	// exitFunction pops the current stack frame and, if it represents a
	// reportable class member that did not use `this`/`super`, emits the
	// diagnostic. Mirrors upstream's `exitFunction`.
	exitFunction := func(node *ast.Node) {
		if classDepth == 0 {
			return
		}
		frame, ok := popContext()
		if !ok || frame.member == nil || frame.usesThis {
			return
		}
		if opts.ignoreOverrideMethods && utils.ESTreeModifierFlags(frame.member)&ast.ModifierFlagsOverride != 0 {
			return
		}
		if opts.ignoreClasses != ignoreClassesOff && classImplementsInterface(frame.classNode) {
			switch opts.ignoreClasses {
			case ignoreClassesAll:
				return
			case ignoreClassesPublicFields:
				if isPublicField(frame.member) {
					return
				}
			}
		}
		if !isIncludedInstanceMethod(frame.member) {
			return
		}

		// Class-field arrows / function expressions are classified as
		// "method" by ESLint v9's getFunctionNameWithKind (parent.value === node
		// && parent.type === PropertyDefinition branch). rslint's shared name
		// helper retains the function-kind tokens ("arrow function" /
		// "function"), so that one needs rewriting for class-field
		// initializers. An auto-accessor is ESTree's AccessorProperty, a kind
		// upstream has no case for, so its initializer is named as a plain
		// function even though the member itself is still what decides whether
		// to report.
		var name string
		if field := classFieldOfFunctionLike(node); field != nil &&
			!ast.HasSyntacticModifier(field, ast.ModifierFlagsAccessor) &&
			(node.Kind == ast.KindArrowFunction || node.Kind == ast.KindFunctionExpression) {
			name = classFieldFunctionDisplayName(field, node)
		} else {
			name = utils.GetFunctionNameWithKind(node)
		}
		loc := utils.GetFunctionHeadLoc(ctx.SourceFile, node)
		ctx.ReportRange(
			loc,
			rule.RuleMessage{
				Id:          "missingThis",
				Description: fmt.Sprintf("Expected 'this' to be used by class %s.", name),
			},
		)
	}

	// enterClassLikeMember handles direct class-body function-likes:
	// MethodDeclaration, GetAccessor, SetAccessor, Constructor. Pushes a
	// member context only when the parent is a class (object-literal /
	// type-literal members fall into the anonymous bucket).
	//
	// Bodyless members (`abstract foo(): void`, overload signatures,
	// ambient declarations) have Body() == nil; upstream's ESTree
	// representation routes those through TSAbstractMethodDefinition /
	// TSDeclareMethod nodes so the FunctionExpression listener never sees
	// them, and tsgo collapses them onto the same kind. Match upstream by
	// pushing an anonymous frame so the matching exit pop is balanced but
	// never reports.
	//
	// Computed-key members defer the push until ComputedPropertyName:exit
	// so `this` inside `[this.foo]() {}` attributes to the enclosing scope,
	// not the method itself. Mirrors upstream's effective traversal order:
	// in ESTree the key visits BEFORE pushContext(member) because pushContext
	// is invoked from FunctionExpression entry, after the MethodDefinition's
	// key has already been visited.
	//
	// The computed-key deferral also applies to *bodyless* members:
	// `abstract [this.foo](): void` must let `this` in the computed key flow
	// to the enclosing scope, not be eaten by the bodyless anonymous frame.
	// The matching ComputedPropertyName:exit branch handles bodyless and
	// bodied identically — pushing anonymous when Body() == nil, member when
	// non-nil — keeping the stack balanced against the unconditional pop on
	// the member's exit listener.
	enterClassLikeMember := func(node *ast.Node) {
		if classDepth == 0 {
			return
		}
		if name := ast.GetNameOfDeclaration(node); name != nil && name.Kind == ast.KindComputedPropertyName {
			// Defer push to ComputedPropertyName:exit.
			return
		}
		if node.Body() == nil {
			pushAnonymous()
			return
		}
		pushMember(node)
	}

	// enterFreestandingFunction handles FunctionExpression and ArrowFunction
	// occurrences. Per upstream:
	//   - FunctionExpression: enterFunction unconditionally — anonymous push
	//     unless parent is a class field with the function as its initializer.
	//   - ArrowFunction: NO listener unless the arrow is a class-field
	//     initializer. ESLint's selectors
	//     `PropertyDefinition > ArrowFunctionExpression.value` and
	//     `AccessorProperty > ArrowFunctionExpression.value` only match
	//     those shapes; arrows nested inside method bodies inherit the
	//     enclosing `this` instead of getting their own frame.
	enterFreestandingFunction := func(node *ast.Node) {
		if classDepth == 0 {
			return
		}
		field := classFieldOfFunctionLike(node)
		if node.Kind == ast.KindArrowFunction {
			if field == nil {
				// Arrow inside a method body / variable initializer /
				// argument: inherits enclosing `this`, no frame push.
				return
			}
			pushMember(field)
			return
		}
		// FunctionExpression.
		if field != nil {
			pushMember(field)
			return
		}
		pushAnonymous()
	}

	exitFreestandingFunction := func(node *ast.Node) {
		if classDepth == 0 {
			return
		}
		if node.Kind == ast.KindArrowFunction {
			if classFieldOfFunctionLike(node) == nil {
				return
			}
		}
		exitFunction(node)
	}

	markUsesThis := func(*ast.Node) {
		if len(stack) > 0 {
			stack[len(stack)-1].usesThis = true
		}
	}

	enterClass := func(*ast.Node) { classDepth++ }
	exitClass := func(*ast.Node) { classDepth-- }

	return rule.RuleListeners{
		ast.KindClassDeclaration:                      enterClass,
		rule.ListenerOnExit(ast.KindClassDeclaration): exitClass,
		ast.KindClassExpression:                       enterClass,
		rule.ListenerOnExit(ast.KindClassExpression):  exitClass,

		// Function declarations always carry their own `this` context but
		// are never reportable members — push anonymous, pop on exit.
		ast.KindFunctionDeclaration: func(*ast.Node) {
			if classDepth > 0 {
				pushAnonymous()
			}
		},
		rule.ListenerOnExit(ast.KindFunctionDeclaration): func(*ast.Node) {
			if classDepth > 0 {
				popContext()
			}
		},

		ast.KindFunctionExpression:                      enterFreestandingFunction,
		rule.ListenerOnExit(ast.KindFunctionExpression): exitFreestandingFunction,

		ast.KindArrowFunction:                      enterFreestandingFunction,
		rule.ListenerOnExit(ast.KindArrowFunction): exitFreestandingFunction,

		ast.KindMethodDeclaration:                      enterClassLikeMember,
		rule.ListenerOnExit(ast.KindMethodDeclaration): exitFunction,
		ast.KindGetAccessor:                            enterClassLikeMember,
		rule.ListenerOnExit(ast.KindGetAccessor):       exitFunction,
		ast.KindSetAccessor:                            enterClassLikeMember,
		rule.ListenerOnExit(ast.KindSetAccessor):       exitFunction,
		ast.KindConstructor:                            enterClassLikeMember,
		rule.ListenerOnExit(ast.KindConstructor):       exitFunction,

		// Class field key/value scope split. Upstream:
		//   `PropertyDefinition > *.key:exit` → pushContext()
		//   `PropertyDefinition:exit`         → popContext()
		// This anonymous frame catches `this`/`super` that appear in the
		// field's value position (e.g. `class C { x = this.y }`) without
		// charging the enclosing method's frame. For computed keys
		// (`[this.expr]`), the push must happen AFTER the key is visited so
		// `this` inside the key flows to the enclosing scope — that's why
		// non-computed keys push on enter, but computed keys defer the push
		// to ComputedPropertyName:exit.
		ast.KindPropertyDeclaration: func(node *ast.Node) {
			if classDepth == 0 || isComputedKey(node) {
				return
			}
			pushAnonymous()
		},
		rule.ListenerOnExit(ast.KindPropertyDeclaration): func(*ast.Node) {
			if classDepth > 0 {
				popContext()
			}
		},
		rule.ListenerOnExit(ast.KindComputedPropertyName): func(node *ast.Node) {
			if classDepth == 0 {
				return
			}
			parent := node.Parent
			if parent == nil {
				return
			}
			switch parent.Kind {
			case ast.KindPropertyDeclaration:
				pushAnonymous()
			case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
				// Deferred push for computed-key class members. Bodyless
				// members (abstract / overload signatures) get an anonymous
				// frame so the matching exit pop stays balanced without
				// reporting; bodied members get a real member frame.
				if parent.Body() == nil {
					pushAnonymous()
				} else {
					pushMember(parent)
				}
			}
		},

		// Static blocks have their own `this`; isolate them.
		ast.KindClassStaticBlockDeclaration: func(*ast.Node) {
			if classDepth > 0 {
				pushAnonymous()
			}
		},
		rule.ListenerOnExit(ast.KindClassStaticBlockDeclaration): func(*ast.Node) {
			if classDepth > 0 {
				popContext()
			}
		},

		ast.KindThisKeyword:  markUsesThis,
		ast.KindSuperKeyword: markUsesThis,
	}
}

// classFieldFunctionDisplayName produces ESLint's diagnostic name for a
// class-field arrow / function-expression initializer (`class C { foo = () => {} }`,
// including paren-wrapped variants `class C { foo = (() => {}); }`).
// Upstream's `getFunctionNameWithKind` classifies these as `method`, optionally
// prefixed by `static` / `private` / `async` / `generator` and suffixed with
// the property key in single quotes. rslint's shared `GetFunctionNameWithKind`
// retains the function-kind tokens ("arrow function" / "function") because
// that's what other consumers expect; reproducing upstream's relabeling here
// keeps the public message text aligned without disturbing the shared helper.
func classFieldFunctionDisplayName(field, node *ast.Node) string {
	var tokens []string
	flags := field.ModifierFlags()
	if flags&ast.ModifierFlagsStatic != 0 {
		tokens = append(tokens, "static")
	}
	keyNode := field.Name()
	if keyNode != nil && keyNode.Kind == ast.KindPrivateIdentifier {
		tokens = append(tokens, "private")
	}
	fnFlags := ast.GetFunctionFlags(node)
	if fnFlags&ast.FunctionFlagsAsync != 0 {
		tokens = append(tokens, "async")
	}
	if fnFlags&ast.FunctionFlagsGenerator != 0 {
		tokens = append(tokens, "generator")
	}
	tokens = append(tokens, "method")
	if name := utils.GetPropertyDisplayName(keyNode); name != "" {
		tokens = append(tokens, fmt.Sprintf("'%s'", name))
	}
	return strings.Join(tokens, " ")
}
