package staticeval

import "github.com/web-infra-dev/rslint/internal/rule"

type (
	evaluatorFileKey            struct{}
	evaluatorCallEscapesFileKey struct{}
)

func referenceResolver(ctx rule.RuleContext) StaticReferenceResolver {
	if ctx.Refs == nil {
		return nil
	}
	return ctx.Refs
}

// For returns the per-file static expression evaluator wired with TypeChecker,
// SourceFile, Refs, and Globals.Access. Contexts without a FileCache construct
// a fresh evaluator.
func For(ctx rule.RuleContext) *StaticStringEvaluator {
	return rule.CachedByFile(ctx, evaluatorFileKey{}, func() *StaticStringEvaluator {
		evaluator := NewStaticStringEvaluatorWithReferenceResolver(
			ctx.TypeChecker,
			ctx.SourceFile,
			referenceResolver(ctx),
		)
		evaluator.GlobalAccess = ctx.Globals.Access
		return evaluator
	})
}

// ForWithCallEscapes returns the per-file static expression evaluator with
// conservative call-escape tracking enabled, wired with TypeChecker,
// SourceFile, Refs, and Globals.Access. Contexts without a FileCache construct
// a fresh evaluator.
func ForWithCallEscapes(ctx rule.RuleContext) *StaticStringEvaluator {
	return rule.CachedByFile(ctx, evaluatorCallEscapesFileKey{}, func() *StaticStringEvaluator {
		evaluator := NewStaticStringEvaluatorWithCallEscapes(
			ctx.TypeChecker,
			ctx.SourceFile,
			referenceResolver(ctx),
		)
		evaluator.GlobalAccess = ctx.Globals.Access
		return evaluator
	})
}
