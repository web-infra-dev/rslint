package rulectx

import (
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

type (
	evaluatorFileKey            struct{ hasTypeChecker, hasRefs bool }
	evaluatorNoGlobalsFileKey   struct{ hasTypeChecker, hasRefs bool }
	evaluatorCallEscapesFileKey struct{ hasTypeChecker, hasRefs bool }
	primitiveConstantsFileKey   struct{ hasTypeChecker, hasRefs bool }
	withoutScopeFileKey         struct{}
)

func referenceResolver(ctx rule.RuleContext) staticeval.StaticReferenceResolver {
	if ctx.Refs == nil {
		return nil
	}
	return ctx.Refs
}

// For returns the per-file static expression evaluator wired with TypeChecker,
// SourceFile, Refs, and Globals.Access. Contexts without a FileCache construct
// a fresh evaluator.
func For(ctx rule.RuleContext) *staticeval.StaticStringEvaluator {
	key := evaluatorFileKey{hasTypeChecker: ctx.TypeChecker != nil, hasRefs: ctx.Refs != nil}
	return rule.CachedByFile(ctx, key, func() *staticeval.StaticStringEvaluator {
		evaluator := staticeval.NewStaticStringEvaluatorWithReferenceResolver(
			ctx.TypeChecker,
			ctx.SourceFile,
			referenceResolver(ctx),
		)
		evaluator.GlobalAccess = ctx.Globals.Access
		return evaluator
	})
}

// ForWithoutGlobals returns the per-file static expression evaluator wired with
// TypeChecker, SourceFile, and Refs, leaving GlobalAccess nil so disabled lint
// globals (e.g. `/* global NaN:off */`) do not suppress folding. Use it only
// for conservative safety checks (such as autofix vetoes) that must still see
// standard language constants.
func ForWithoutGlobals(ctx rule.RuleContext) *staticeval.StaticStringEvaluator {
	key := evaluatorNoGlobalsFileKey{hasTypeChecker: ctx.TypeChecker != nil, hasRefs: ctx.Refs != nil}
	return rule.CachedByFile(ctx, key, func() *staticeval.StaticStringEvaluator {
		return staticeval.NewStaticStringEvaluatorWithReferenceResolver(
			ctx.TypeChecker,
			ctx.SourceFile,
			referenceResolver(ctx),
		)
	})
}

// ForPrimitiveConstants resolves only primitive constants for edits that
// depend on a computed property key or a constructor argument.
func ForPrimitiveConstants(ctx rule.RuleContext) *staticeval.StaticStringEvaluator {
	key := primitiveConstantsFileKey{hasTypeChecker: ctx.TypeChecker != nil, hasRefs: ctx.Refs != nil}
	return rule.CachedByFile(ctx, key, func() *staticeval.StaticStringEvaluator {
		evaluator := staticeval.NewStaticStringEvaluatorWithPrimitiveConstants(
			ctx.TypeChecker,
			ctx.SourceFile,
			referenceResolver(ctx),
		)
		evaluator.GlobalAccess = ctx.Globals.Access
		evaluator.HasBlockFunctionCopy = scopeanalysis.BlockFunctions(ctx).Affects
		return evaluator
	})
}

// ForWithCallEscapes returns the per-file static expression evaluator with
// conservative call-escape tracking enabled, wired with TypeChecker,
// SourceFile, Refs, and Globals.Access. Contexts without a FileCache construct
// a fresh evaluator.
func ForWithCallEscapes(ctx rule.RuleContext) *staticeval.StaticStringEvaluator {
	key := evaluatorCallEscapesFileKey{hasTypeChecker: ctx.TypeChecker != nil, hasRefs: ctx.Refs != nil}
	return rule.CachedByFile(ctx, key, func() *staticeval.StaticStringEvaluator {
		evaluator := staticeval.NewStaticStringEvaluatorWithCallEscapes(
			ctx.TypeChecker,
			ctx.SourceFile,
			referenceResolver(ctx),
		)
		evaluator.GlobalAccess = ctx.Globals.Access
		evaluator.HasBlockFunctionCopy = scopeanalysis.BlockFunctions(ctx).Affects
		return evaluator
	})
}

// WithoutScope returns the per-file literal-only static expression evaluator
// without binding or scope resolution. It is cached per file via FileCache
// (never globally) because StaticStringEvaluator mutates internal evaluation
// buffers while folding expressions. Contexts without a FileCache construct a
// fresh evaluator.
func WithoutScope(ctx rule.RuleContext) *staticeval.StaticStringEvaluator {
	return rule.CachedByFile(ctx, withoutScopeFileKey{}, func() *staticeval.StaticStringEvaluator {
		return staticeval.NewStaticStringEvaluatorWithoutScope()
	})
}
