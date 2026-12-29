package complexity

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed complexity.schema.json
var schemaJSON []byte

const defaultThreshold = 20

// complexityFrame tracks one active code-path owner on the stack.
// startPos is the inclusive source offset where the owner's own code path
// begins (e.g. Initializer.Pos() for a class field initializer, Name().End()
// for a method/accessor so decorators and computed keys stay outside it).
// Branching nodes with node.Pos() < startPos belong to an enclosing frame.
type complexityFrame struct {
	count    int
	startPos int
}

// complexityState groups per-file state into a single struct so listener
// closures capture one pointer rather than escaping individual locals.
type complexityState struct {
	ctx       rule.RuleContext
	threshold int
	stackBuf  [8]complexityFrame
	stack     []complexityFrame
}

func (s *complexityState) push(startPos int) {
	s.stack = append(s.stack, complexityFrame{count: 1, startPos: startPos})
}

func (s *complexityState) pop() (int, bool) {
	n := len(s.stack)
	if n == 0 {
		return 0, false
	}
	count := s.stack[n-1].count
	s.stack = s.stack[:n-1]
	return count, true
}

func (s *complexityState) increment(node *ast.Node) {
	pos := node.Pos()
	for i := len(s.stack) - 1; i >= 0; i-- {
		if pos >= s.stack[i].startPos {
			s.stack[i].count++
			return
		}
	}
}

func (s *complexityState) startFunc(node *ast.Node) {
	s.push(node.Pos())
}

func (s *complexityState) startMemberFunc(node *ast.Node) {
	startPos := node.Pos()
	if name := node.Name(); name != nil {
		startPos = name.End()
	}
	s.push(startPos)
}

func (s *complexityState) endFunc(node *ast.Node) {
	complexity, ok := s.pop()
	if !ok {
		return
	}
	if complexity > s.threshold {
		name := utils.UpperCaseFirstASCII(utils.GetFunctionNameWithKindCore(node))
		loc := utils.GetFunctionHeadLoc(s.ctx.SourceFile, node)
		s.ctx.ReportRange(loc, makeMessage(name, complexity, s.threshold))
	}
}

func (s *complexityState) startStaticBlock(node *ast.Node) {
	s.push(node.Pos())
}

func (s *complexityState) endStaticBlock(node *ast.Node) {
	complexity, ok := s.pop()
	if !ok {
		return
	}
	if complexity > s.threshold {
		// Report at the `static` keyword token, matching ESLint's
		// `sourceCode.getFirstToken(node).loc`.
		trimmedStart := utils.TrimNodeTextRange(s.ctx.SourceFile, node).Pos()
		tokenRange := scanner.GetRangeOfTokenAtPosition(s.ctx.SourceFile, trimmedStart)
		s.ctx.ReportRange(tokenRange, makeMessage("Class static block", complexity, s.threshold))
	}
}

// PropertyDeclaration: only push when the initializer exists and is not itself
// a function-like (when the initializer is a function, the function code path
// takes over). Setting startPos to Initializer.Pos() keeps decorators, computed
// keys, and type annotations attributed to the enclosing scope.
func (s *complexityState) startProp(node *ast.Node) {
	propDecl := node.AsPropertyDeclaration()
	if propDecl == nil || propDecl.Initializer == nil ||
		ast.IsFunctionLikeDeclaration(propDecl.Initializer) {
		return
	}
	s.push(propDecl.Initializer.Pos())
}

func (s *complexityState) endProp(node *ast.Node) {
	propDecl := node.AsPropertyDeclaration()
	if propDecl == nil || propDecl.Initializer == nil ||
		ast.IsFunctionLikeDeclaration(propDecl.Initializer) {
		return
	}
	complexity, ok := s.pop()
	if !ok {
		return
	}
	if complexity > s.threshold {
		loc := utils.TrimNodeTextRange(s.ctx.SourceFile, propDecl.Initializer)
		s.ctx.ReportRange(loc, makeMessage("Class field initializer", complexity, s.threshold))
	}
}

// ComplexityRule enforces a maximum cyclomatic complexity allowed in a program.
// https://eslint.org/docs/latest/rules/complexity
var ComplexityRule = rule.Rule{
	Name:   "complexity",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		threshold, isModified := parseOptions(options)

		state := &complexityState{
			ctx:       ctx,
			threshold: threshold,
		}
		state.stack = state.stackBuf[:0]

		startFunc := state.startFunc
		startMemberFunc := state.startMemberFunc
		endFunc := state.endFunc
		increment := state.increment

		listeners := make(rule.RuleListeners, 33)
		listeners[ast.KindFunctionDeclaration] = startFunc
		listeners[rule.ListenerOnExit(ast.KindFunctionDeclaration)] = endFunc
		listeners[ast.KindFunctionExpression] = startFunc
		listeners[rule.ListenerOnExit(ast.KindFunctionExpression)] = endFunc
		listeners[ast.KindArrowFunction] = startFunc
		listeners[rule.ListenerOnExit(ast.KindArrowFunction)] = endFunc
		listeners[ast.KindMethodDeclaration] = startMemberFunc
		listeners[rule.ListenerOnExit(ast.KindMethodDeclaration)] = endFunc
		listeners[ast.KindGetAccessor] = startMemberFunc
		listeners[rule.ListenerOnExit(ast.KindGetAccessor)] = endFunc
		listeners[ast.KindSetAccessor] = startMemberFunc
		listeners[rule.ListenerOnExit(ast.KindSetAccessor)] = endFunc
		listeners[ast.KindConstructor] = startFunc
		listeners[rule.ListenerOnExit(ast.KindConstructor)] = endFunc
		listeners[ast.KindClassStaticBlockDeclaration] = state.startStaticBlock
		listeners[rule.ListenerOnExit(ast.KindClassStaticBlockDeclaration)] = state.endStaticBlock
		listeners[ast.KindPropertyDeclaration] = state.startProp
		listeners[rule.ListenerOnExit(ast.KindPropertyDeclaration)] = state.endProp

		listeners[ast.KindCatchClause] = increment
		listeners[ast.KindConditionalExpression] = increment
		listeners[ast.KindIfStatement] = increment
		listeners[ast.KindWhileStatement] = increment
		listeners[ast.KindDoStatement] = increment
		listeners[ast.KindForStatement] = increment
		listeners[ast.KindForInStatement] = increment
		listeners[ast.KindForOfStatement] = increment

		// LogicalExpression / logical-assignment AssignmentExpression both
		// collapse into BinaryExpression in tsgo; branch on the operator.
		listeners[ast.KindBinaryExpression] = func(node *ast.Node) {
			bin := node.AsBinaryExpression()
			if bin == nil || bin.OperatorToken == nil {
				return
			}
			switch bin.OperatorToken.Kind {
			case ast.KindAmpersandAmpersandToken,
				ast.KindBarBarToken,
				ast.KindQuestionQuestionToken,
				ast.KindAmpersandAmpersandEqualsToken,
				ast.KindBarBarEqualsToken,
				ast.KindQuestionQuestionEqualsToken:
				state.increment(node)
			}
		}

		// AssignmentPattern equivalents: parameter defaults
		// (`function f(x = 1)`) and destructuring defaults
		// (`{x = 1}` / `[x = 1]` in either parameters or `let`/`const`).
		listeners[ast.KindParameter] = func(node *ast.Node) {
			pd := node.AsParameterDeclaration()
			if pd != nil && pd.Initializer != nil {
				state.increment(node)
			}
		}
		listeners[ast.KindBindingElement] = func(node *ast.Node) {
			be := node.AsBindingElement()
			if be != nil && be.Initializer != nil {
				state.increment(node)
			}
		}

		// Register only the switch listener active for the configured variant:
		// SwitchCase[test] in classic mode (CaseClause has an Expression;
		// DefaultClause is its own kind), or SwitchStatement in modified mode.
		if isModified {
			listeners[ast.KindSwitchStatement] = increment
		} else {
			listeners[ast.KindCaseClause] = increment
		}

		// Optional-chain segments: ESLint counts each `?.` once. The punctuator
		// `?.` must appear verbatim in source text, so skip the hot access/call
		// listeners entirely on files without optional chaining.
		if ctx.SourceFile == nil || strings.Contains(ctx.SourceFile.Text(), "?.") {
			listeners[ast.KindPropertyAccessExpression] = func(node *ast.Node) {
				pae := node.AsPropertyAccessExpression()
				if pae != nil && pae.QuestionDotToken != nil {
					state.increment(node)
				}
			}
			listeners[ast.KindElementAccessExpression] = func(node *ast.Node) {
				eae := node.AsElementAccessExpression()
				if eae != nil && eae.QuestionDotToken != nil {
					state.increment(node)
				}
			}
			listeners[ast.KindCallExpression] = func(node *ast.Node) {
				ce := node.AsCallExpression()
				if ce != nil && ce.QuestionDotToken != nil {
					state.increment(node)
				}
			}
		}

		return listeners
	},
}

func makeMessage(name string, complexity, threshold int) rule.RuleMessage {
	return rule.RuleMessage{
		Id: "complex",
		Description: fmt.Sprintf(
			"%s has a complexity of %d. Maximum allowed is %d.",
			name, complexity, threshold,
		),
	}
}

// parseOptions extracts the threshold and modified-variant flag from the
// rule's options. The threshold accepts the bare-number form (`["error", 2]`)
// or the object form
// `{ max?: number, maximum?: number, variant?: "classic"|"modified" }`, which
// shares ESLint's legacy `maximum || max` coercion with the max-* rules.
func parseOptions(options []any) (int, bool) {
	if len(options) == 0 {
		return defaultThreshold, false
	}
	threshold := utils.ResolveLegacyMaxOption(options[0], defaultThreshold)
	isModified := false
	if m, ok := options[0].(map[string]interface{}); ok {
		if v, ok := m["variant"].(string); ok && v == "modified" {
			isModified = true
		}
	}
	return threshold, isModified
}
