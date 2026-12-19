package rulectx

import (
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

type (
	evaluatorFileKey            struct{}
	evaluatorCallEscapesFileKey struct{}
	primitiveConstantsFileKey   struct{}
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
	return rule.CachedByFile(ctx, evaluatorFileKey{}, func() *staticeval.StaticStringEvaluator {
		evaluator := staticeval.NewStaticStringEvaluatorWithReferenceResolver(
			ctx.TypeChecker,
			ctx.SourceFile,
			referenceResolver(ctx),
		)
		evaluator.GlobalAccess = ctx.Globals.Access
		return evaluator
	})
}

// ForPrimitiveConstants resolves only primitive constants for edits that
// depend on a computed property key or a constructor argument.
func ForPrimitiveConstants(ctx rule.RuleContext) *staticeval.StaticStringEvaluator {
	return rule.CachedByFile(ctx, primitiveConstantsFileKey{}, func() *staticeval.StaticStringEvaluator {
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
	return rule.CachedByFile(ctx, evaluatorCallEscapesFileKey{}, func() *staticeval.StaticStringEvaluator {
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
