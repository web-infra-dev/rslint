package utils

import (
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// LiteralModuleSource applies moduleVisitor's string and AMD filters to the
// shared syntax collection. Callers choose whether to include type-only imports.
func LiteralModuleSource(ref modules.Source) *ast.Node {
	if utils.IsJSDocSyntaxNode(ref.Declaration()) {
		return nil
	}
	if ref.Kind() == modules.ModuleReferenceAMD && len(ref.Declaration().AsCallExpression().Arguments.Nodes) != 2 {
		return nil
	}
	source := utils.ESTreeRuntimeExpression(ref.Specifier())
	if source == nil || source.Kind != ast.KindStringLiteral {
		return nil
	}
	if ref.Kind() == modules.ModuleReferenceAMD && (source.Text() == "require" || source.Text() == "exports") {
		return nil
	}
	return source
}

type VisitModulesOptions struct {
	Commonjs       bool
	AMD            bool
	ESModule       bool
	Ignore         []string
	CompiledIgnore []*esregexp.RegExp
	// SourceFile, when provided, allows VisitModules to skip registering
	// ast.KindCallExpression when the file cannot contain dynamic import(),
	// require(), or define() calls. Prefer setting Context when a RuleContext is
	// available so identifier pre-filters share the per-file adaptive cache.
	SourceFile *ast.SourceFile
	// Context, when provided with a non-nil SourceFile, enables file-cached
	// adaptive identifier pre-filtering for CommonJS require() and AMD
	// require()/define() calls.
	Context rule.RuleContext
}

// MayHaveDynamicImport reports whether sourceFile may contain a runtime
// `import(...)` call expression using tsgo's parser-computed flags, falling
// back conservatively when sourceFile is nil or has parse diagnostics.
func MayHaveDynamicImport(sourceFile *ast.SourceFile) bool {
	if sourceFile == nil || sourceFile.AsNode().Kind != ast.KindSourceFile {
		return true
	}
	if len(sourceFile.Diagnostics()) != 0 || len(sourceFile.JSDocDiagnostics()) != 0 {
		return true
	}
	return hasRuntimeDynamicImport(sourceFile)
}

// CompileModuleIgnorePatterns compiles moduleVisitor ignore regexps once so
// rules can cache them via rule.CachedByOptions across files.
func CompileModuleIgnorePatterns(patterns []string) []*esregexp.RegExp {
	if len(patterns) == 0 {
		return nil
	}
	ignored := make([]*esregexp.RegExp, 0, len(patterns))
	for _, pattern := range patterns {
		// Rule schemas reject invalid user patterns before listeners are built.
		if expression, err := esregexp.Compile(moduleIgnorePattern(pattern), ""); err == nil {
			ignored = append(ignored, expression)
		}
	}
	return ignored
}

// See https://github.com/import-js/eslint-plugin-import/blob/v2.32.0/utils/moduleVisitor.js
func VisitModules(visitor func(source modules.Source), options VisitModulesOptions) rule.RuleListeners {
	visitors := rule.RuleListeners{}
	ignored := options.CompiledIgnore
	if len(options.Ignore) > 0 {
		compiled := CompileModuleIgnorePatterns(options.Ignore)
		if len(ignored) == 0 {
			ignored = compiled
		} else if len(compiled) > 0 {
			combined := make([]*esregexp.RegExp, 0, len(ignored)+len(compiled))
			combined = append(combined, ignored...)
			combined = append(combined, compiled...)
			ignored = combined
		}
	}

	checkSourceValue := func(source *ast.StringLiteralLike, node *ast.Node, kind modules.ReferenceKind, typeOnly bool) {
		if source == nil || !ast.IsStringLiteral(source) {
			return
		}

		if len(ignored) > 0 {
			units := ecmascript.StringCodeUnitRunes(source.Text())
			for _, pattern := range ignored {
				matched, err := pattern.TestRunesWithErr(units)
				// An ignore pattern that times out must not produce false positives.
				if matched || err != nil {
					return
				}
			}
		}

		request := modules.SourceFromSpecifier(source)
		if kind == modules.ModuleReferenceDynamicImport || kind == modules.ModuleReferenceRequire || kind == modules.ModuleReferenceAMD {
			request = modules.SourceFromCall(source, node, kind)
		}
		visitor(request)
	}

	checkSource := func(node *ast.Node) {
		kind := modules.ModuleReferenceImport
		if node.Kind == ast.KindExportDeclaration {
			kind = modules.ModuleReferenceExport
		}
		checkSourceValue(node.ModuleSpecifier(), node, kind, ast.IsTypeOnlyImportOrExportDeclaration(node))
	}

	// for esmodule dynamic `import()` calls
	checkImportCall := func(node *ast.Node) {
		call := node.AsCallExpression()

		if call.Expression.Kind != ast.KindImportKeyword {
			return
		}

		// A recovered parse of incomplete source can leave `import()` with no
		// arguments at all.
		if call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
			return
		}

		modulePath := utils.ESTreeRuntimeExpression(call.Arguments.Nodes[0])
		// Upstream accepts string Literals, not static TemplateLiterals.
		if modulePath == nil || modulePath.Kind != ast.KindStringLiteral {
			return
		}

		checkSourceValue(modulePath, call.AsNode(), modules.ModuleReferenceDynamicImport, false)
	}

	// for CommonJS `require` calls
	checkCommon := func(call *ast.CallExpression) {
		checkSourceValue(CommonJSRequireSource(call), call.AsNode(), modules.ModuleReferenceRequire, false)
	}

	checkAMD := func(call *ast.CallExpression) {
		callee := utils.ESTreeCallCallee(call.Expression)
		if callee == nil || !ast.IsIdentifier(callee) ||
			(callee.Text() != "require" && callee.Text() != "define") ||
			call.Arguments == nil || len(call.Arguments.Nodes) != 2 {
			return
		}
		moduleList := utils.ESTreeRuntimeExpression(call.Arguments.Nodes[0])
		if moduleList == nil || moduleList.Kind != ast.KindArrayLiteralExpression {
			return
		}
		for _, element := range moduleList.AsArrayLiteralExpression().Elements.Nodes {
			source := utils.ESTreeRuntimeExpression(element)
			if source == nil || source.Kind != ast.KindStringLiteral ||
				source.Text() == "require" || source.Text() == "exports" {
				continue
			}
			checkSourceValue(source, call.AsNode(), modules.ModuleReferenceAMD, false)
		}
	}

	if options.ESModule {
		visitors[ast.KindJSImportDeclaration] = checkSource
		visitors[ast.KindImportDeclaration] = checkSource
		visitors[ast.KindExportDeclaration] = checkSource
		// There is not `ImportExpression` in TypeScript
	}

	sf := options.SourceFile
	if sf == nil {
		sf = options.Context.SourceFile
	}
	mayHaveImportCall := options.ESModule && (sf == nil || MayHaveDynamicImport(sf))
	var mayHaveCommon, mayHaveAMD bool
	if options.Context.SourceFile != nil {
		mayHaveCommon = options.Commonjs && utils.SourceFileMayHaveIdentifierInContext(options.Context, "require")
		mayHaveAMD = options.AMD && utils.SourceFileMayHaveAnyIdentifierInContext(options.Context, "require", "define")
	} else {
		mayHaveCommon = options.Commonjs && (sf == nil || utils.SourceFileMayHaveIdentifier(sf, "require"))
		mayHaveAMD = options.AMD && (sf == nil || utils.SourceFileMayHaveAnyIdentifier(sf, "require", "define"))
	}

	switch {
	case !mayHaveImportCall && !mayHaveCommon && !mayHaveAMD:
		// No CallExpression in this file can produce a dynamic import, require, or AMD reference.
	case mayHaveImportCall && !mayHaveCommon && !mayHaveAMD:
		visitors[ast.KindCallExpression] = checkImportCall
	case !mayHaveImportCall && mayHaveCommon && !mayHaveAMD:
		visitors[ast.KindCallExpression] = func(node *ast.Node) {
			checkCommon(node.AsCallExpression())
		}
	case !mayHaveImportCall && !mayHaveCommon && mayHaveAMD:
		visitors[ast.KindCallExpression] = func(node *ast.Node) {
			checkAMD(node.AsCallExpression())
		}
	default:
		visitors[ast.KindCallExpression] = func(node *ast.Node) {
			if mayHaveImportCall {
				checkImportCall(node)
			}
			if mayHaveCommon || mayHaveAMD {
				call := node.AsCallExpression()
				if mayHaveCommon {
					checkCommon(call)
				}
				if mayHaveAMD {
					checkAMD(call)
				}
			}
		}
	}

	return visitors
}

// Module ignore patterns have no Unicode flag. Spell supplementary literals as
// surrogate escapes so both the pattern and subject match UTF-16 code units.
func moduleIgnorePattern(pattern string) string {
	var source strings.Builder
	source.Grow(len(pattern))
	inClass := false
	for offset := 0; offset < len(pattern); {
		remaining := pattern[offset:]
		// Capture names are identifiers, not characters to match.
		if !inClass && (strings.HasPrefix(remaining, `\k<`) ||
			strings.HasPrefix(remaining, "(?<") && len(remaining) > 3 && remaining[3] != '=' && remaining[3] != '!') {
			if end := strings.IndexByte(remaining, '>'); end >= 0 {
				source.WriteString(remaining[:end+1])
				offset += end + 1
				continue
			}
		}
		r, size := ecmascript.DecodeStringRune(remaining)
		if r == '\\' && offset+size < len(pattern) {
			next, nextSize := ecmascript.DecodeStringRune(pattern[offset+size:])
			if next <= 0xffff && !utf16.IsSurrogate(next) {
				source.WriteString(pattern[offset : offset+size+nextSize])
				offset += size + nextSize
				continue
			}
			// A backslash before a supplementary literal is an identity escape.
			offset += size
			r, size = next, nextSize
		}
		switch {
		case r > 0xffff:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&source, `\u%04x\u%04x`, high, low)
		case utf16.IsSurrogate(r):
			fmt.Fprintf(&source, `\u%04x`, r)
		default:
			source.WriteString(pattern[offset : offset+size])
			switch r {
			case '[':
				inClass = true
			case ']':
				inClass = false
			}
		}
		offset += size
	}
	return source.String()
}

// CommonJSRequireSource returns the string literal in a direct require call.
// Import rules recognize the call syntactically, including shadowed require,
// without evaluating arguments or following aliases. Parentheses and JSDoc
// casts are transparent; TypeScript assertions and template literals are not.
// Callers decide whether an optional call is eligible in their AST context.
func CommonJSRequireSource(call *ast.CallExpression) *ast.StringLiteralLike {
	callee := utils.ESTreeCallCallee(call.Expression)
	if callee == nil || !ast.IsIdentifier(callee) || callee.Text() != "require" || call.Arguments == nil || len(call.Arguments.Nodes) != 1 {
		return nil
	}
	source := utils.ESTreeRuntimeExpression(call.Arguments.Nodes[0])
	if source == nil || !ast.IsStringLiteral(source) {
		return nil
	}
	return source
}
