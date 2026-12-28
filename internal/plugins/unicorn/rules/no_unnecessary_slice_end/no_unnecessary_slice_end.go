// Ported from eslint-plugin-unicorn v75.0.0; see LICENSE.
package no_unnecessary_slice_end

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

var (
	sliceArgCount = 2
	sliceCallOpts = unicornutil.DotMethodCallOptions{
		Method:              "slice",
		ArgumentsLength:     &sliceArgCount,
		RejectSpreadElement: true,
		AllowOptionalMember: true,
	}
	sliceStringReceiverOpts = unicornutil.StringReceiverOptions{
		CheckClassSyntax:  true,
		CheckObjectSyntax: true,
	}
	sliceArrayReceiverOpts = unicornutil.ArrayReceiverOptions{
		CheckClassHeritage: true,
		CheckClassSyntax:   true,
		UseTypeInformation: true,
	}
)

var NoUnnecessarySliceEndRule = rule.Rule{
	Name: "unicorn/no-unnecessary-slice-end", Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "slice") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{ast.KindCallExpression: func(node *ast.Node) {
			call, ok := unicornutil.MatchDotMethodCall(node, sliceCallOpts)
			if !ok || !hasCandidateUnnecessaryEndArgument(call.Call.Arguments()[1]) {
				return
			}
			if hasUserDefinedSliceMethod(ruleCtx, call) {
				return
			}
			nonString := unicornutil.IsKnownNonStringWithOptions(ruleCtx, call.Object, sliceStringReceiverOpts)
			if !nonString && ruleCtx.TypeChecker != nil {
				nonString = unicornutil.IsKnownNonStringType(ruleCtx, call.Object)
			}
			if nonString &&
				unicornutil.IsKnownNonIndexedCollectionWithOptions(ruleCtx, call.Object, sliceArrayReceiverOpts) {
				return
			}
			unicornutil.ReportUnnecessaryLengthArgument(ruleCtx, call, "no-unnecessary-slice-end", "end")
		}}
	},
}

func hasCandidateUnnecessaryEndArgument(raw *ast.Node) bool {
	arg := utils.ESTreeRuntimeExpression(raw)
	if arg == nil {
		return false
	}
	if ast.IsIdentifier(arg) {
		return arg.Text() == "Infinity"
	}
	if !ast.IsPropertyAccessExpression(arg) {
		return false
	}
	member := arg.AsPropertyAccessExpression()
	if member == nil || member.Name() == nil || !ast.IsIdentifier(member.Name()) {
		return false
	}
	switch member.Name().Text() {
	case "length":
		return true
	case "POSITIVE_INFINITY":
		if ast.IsOptionalChain(arg) {
			return false
		}
		receiver := utils.ESTreeRuntimeExpression(member.Expression)
		return ast.IsIdentifier(receiver) && receiver.Text() == "Number"
	default:
		return false
	}
}

func hasUserDefinedSliceMethod(ctx rule.RuleContext, call unicornutil.DotMethodCall) bool {
	if ctx.TypeChecker == nil {
		return false
	}
	prog := lintprogram.FromContext(&ctx)
	if prog == nil {
		return false
	}
	propSym := ctx.TypeChecker.GetSymbolAtLocation(call.Property)
	if isUserOnlySymbol(prog, propSym) {
		return true
	}

	hasMergedUserDecl := isUserDefinedSymbol(prog, propSym)
	constituents := collectNonNullishSliceConstituents(ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(call.Object))
	for _, part := range constituents {
		if hasUserOnlySliceProperty(ctx.TypeChecker, prog, part) {
			return true
		}
		if !hasMergedUserDecl && isUserDefinedSymbol(prog, checker.Checker_getPropertyOfType(ctx.TypeChecker, part, "slice")) {
			hasMergedUserDecl = true
		}
	}
	if !hasMergedUserDecl {
		return false
	}

	sig := ctx.TypeChecker.GetResolvedSignature(call.Call)
	if sig != nil && sig.Declaration() != nil && !isDefaultLibraryNode(prog, sig.Declaration()) {
		return true
	}

	args := call.Call.Arguments()
	arg0Type := ctx.TypeChecker.GetTypeAtLocation(args[0])
	oneArg := []*checker.Type{arg0Type}
	checkTwoArgs := len(constituents) >= 2 || sig == nil || sig.Declaration() == nil
	var twoArgs []*checker.Type
	if checkTwoArgs {
		twoArgs = []*checker.Type{arg0Type, ctx.TypeChecker.GetTypeAtLocation(args[1])}
	}

	checkPropType := func(receiverType, propType *checker.Type) bool {
		if propType == nil {
			return false
		}
		if hasMatchingUserCallSignature(ctx.TypeChecker, prog, call, receiverType, propType, oneArg) {
			return true
		}
		return checkTwoArgs && hasMatchingUserCallSignature(ctx.TypeChecker, prog, call, receiverType, propType, twoArgs)
	}

	if len(constituents) > 0 {
		for _, part := range constituents {
			if checkPropType(part, ctx.TypeChecker.GetTypeOfPropertyOfType(part, "slice")) {
				return true
			}
		}
		return false
	}
	return checkPropType(ctx.TypeChecker.GetTypeAtLocation(call.Object), ctx.TypeChecker.GetTypeAtLocation(call.Property))
}

func hasUserOnlySliceProperty(tc *checker.Checker, prog *lintprogram.Program, t *checker.Type) bool {
	if utils.IsIntersectionType(t) {
		return hasUserOnlyIntersectionSliceMember(tc, prog, t)
	}
	return isUserOnlySymbol(prog, checker.Checker_getPropertyOfType(tc, t, "slice"))
}

func hasMatchingUserCallSignature(
	tc *checker.Checker,
	prog *lintprogram.Program,
	call unicornutil.DotMethodCall,
	receiverType *checker.Type,
	propType *checker.Type,
	argTypes []*checker.Type,
) bool {
	for _, sig := range tc.GetSignaturesOfType(propType, checker.SignatureKindCall) {
		decl := sig.Declaration()
		if decl == nil || isDefaultLibraryNode(prog, decl) {
			continue
		}
		if signatureAcceptsArgs(tc, call, receiverType, sig, argTypes) {
			return true
		}
	}
	return false
}

func signatureAcceptsArgs(
	tc *checker.Checker,
	call unicornutil.DotMethodCall,
	receiverType *checker.Type,
	sig *checker.Signature,
	argTypes []*checker.Type,
) bool {
	argCount := len(argTypes)
	if argCount < checker.Checker_getMinArgumentCount(tc, sig) {
		return false
	}
	params := sig.Parameters()
	if !sig.HasRestParameter() && argCount > len(params) {
		return false
	}
	sigTypeParams := sig.TypeParameters()
	if thisParam := sig.ThisParameter(); thisParam != nil && !ast.IsSuperProperty(ast.SkipParentheses(call.Call.Expression())) {
		thisParamType := tc.GetTypeOfSymbolAtLocation(thisParam, call.Call)
		if thisParamType != tc.GetVoidType() && !isArgAssignableToParam(tc, receiverType, thisParamType, sigTypeParams) {
			return false
		}
	}
	for i, argType := range argTypes {
		paramType, ok := sliceSignatureParamTypeAt(tc, call.Call, sig, params, i)
		if !ok {
			// Conservative on complex rest parameters (tuples/unions) whose positional
			// type cannot be ruled out without full call resolution.
			continue
		}
		if !isArgAssignableToParam(tc, argType, paramType, sigTypeParams) {
			return false
		}
	}
	return true
}

func sliceSignatureParamTypeAt(
	tc *checker.Checker,
	callNode *ast.Node,
	sig *checker.Signature,
	params []*ast.Symbol,
	index int,
) (*checker.Type, bool) {
	if len(params) == 0 {
		return nil, false
	}
	last := len(params) - 1
	if sig.HasRestParameter() && index >= last {
		restType := tc.GetTypeOfSymbolAtLocation(params[last], callNode)
		if restType == nil || utils.IsTypeAnyType(restType) || utils.IsTypeUnknownType(restType) {
			return restType, true
		}
		if checker.IsTupleType(restType) || utils.IsUnionType(restType) {
			return nil, false
		}
		elemType := checker.Checker_getIndexTypeOfType(tc, restType, tc.GetNumberType())
		return elemType, elemType != nil
	}
	if index >= len(params) {
		return nil, false
	}
	return tc.GetTypeOfSymbolAtLocation(params[index], callNode), true
}

func isArgAssignableToParam(tc *checker.Checker, argType, paramType *checker.Type, sigTypeParams []*checker.Type) bool {
	var seen []*checker.Type
	var check func(*checker.Type) bool
	check = func(param *checker.Type) bool {
		if argType == nil || utils.IsTypeAnyType(argType) || utils.IsTypeUnknownType(argType) {
			return true
		}
		if param == nil || utils.IsTypeAnyType(param) || utils.IsTypeUnknownType(param) {
			return true
		}
		if tc.IsTypeAssignableTo(argType, param) {
			return true
		}
		if len(sigTypeParams) == 0 || slices.Contains(seen, param) {
			return false
		}
		seen = append(seen, param)
		if utils.IsTypeParameter(param) {
			if !slices.Contains(sigTypeParams, param) {
				return false
			}
			constraint := checker.Checker_getBaseConstraintOfType(tc, param)
			if constraint == nil || constraint == param {
				return true
			}
			return check(constraint)
		}
		if utils.IsUnionType(param) {
			return slices.ContainsFunc(utils.UnionTypeParts(param), check)
		}
		return checker.Checker_couldContainTypeVariables(tc)(param)
	}
	return check(paramType)
}

func isDefaultLibraryNode(prog *lintprogram.Program, node *ast.Node) bool {
	if node == nil {
		return false
	}
	sourceFile := ast.GetSourceFileOfNode(node)
	return sourceFile != nil && prog.IsSourceFileDefaultLibrary(sourceFile)
}

func collectNonNullishSliceConstituents(tc *checker.Checker, root *checker.Type) []*checker.Type {
	if root == nil {
		return nil
	}
	var out []*checker.Type
	var visiting []*checker.Type
	var visit func(*checker.Type)
	visit = func(t *checker.Type) {
		if t == nil || utils.IsTypeFlagSet(t, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
			return
		}
		if utils.IsTypeParameter(t) && !slices.Contains(visiting, t) {
			if constraint := checker.Checker_getBaseConstraintOfType(tc, t); constraint != nil && constraint != t {
				visiting = append(visiting, t)
				visit(constraint)
				visiting = visiting[:len(visiting)-1]
				return
			}
		}
		if utils.IsUnionType(t) {
			for _, part := range utils.UnionTypeParts(t) {
				visit(part)
			}
			return
		}
		out = append(out, t)
	}
	visit(root)
	return out
}

func hasUserOnlyIntersectionSliceMember(tc *checker.Checker, prog *lintprogram.Program, root *checker.Type) bool {
	var seen []*checker.Type
	var check func(*checker.Type) bool
	check = func(t *checker.Type) bool {
		if t == nil || slices.Contains(seen, t) {
			return false
		}
		seen = append(seen, t)
		if utils.IsTypeParameter(t) {
			if constraint := checker.Checker_getBaseConstraintOfType(tc, t); constraint != nil && constraint != t {
				return check(constraint)
			}
		}
		if utils.IsIntersectionType(t) {
			return slices.ContainsFunc(utils.IntersectionTypeParts(t), check)
		}
		if utils.IsUnionType(t) {
			for _, part := range utils.UnionTypeParts(t) {
				if part == nil || utils.IsTypeFlagSet(part, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
					continue
				}
				if check(part) {
					return true
				}
			}
			return false
		}
		return isUserOnlySymbol(prog, checker.Checker_getPropertyOfType(tc, t, "slice"))
	}
	return check(root)
}

func isUserOnlySymbol(prog *lintprogram.Program, sym *ast.Symbol) bool {
	return isUserDefinedSymbol(prog, sym) && !typeutil.IsSymbolFromDefaultLibrary(prog, sym)
}

func isUserDefinedSymbol(prog *lintprogram.Program, sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	for _, decl := range sym.Declarations() {
		if sourceFile := ast.GetSourceFileOfNode(decl); sourceFile != nil && !prog.IsSourceFileDefaultLibrary(sourceFile) {
			return true
		}
	}
	return false
}
