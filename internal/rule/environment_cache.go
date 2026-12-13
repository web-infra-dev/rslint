package rule

import "github.com/web-infra-dev/rslint/internal/program"

// CachedByEnvironment shares immutable configuration-derived values across
// files using the same environment and Program generation. Keys must include
// other construction inputs, such as cwd, and use a consumer-owned named type.
// Values must not retain a Program, RuleContext, or file-specific state.
//
// Manually assembled contexts without a bound environment call build directly,
// allowing consumers to retain their content-based compatibility cache.
func CachedByEnvironment[T any](ctx RuleContext, key any, build func() T) T {
	if ctx.fileCache == nil || ctx.fileCache.environment == nil {
		return build()
	}
	return program.CachedScoped(ctx.Program(), ctx.fileCache.environment, key, build)
}

type optionSlot[T any] *any
type optionSpan[T any] struct {
	first  *any
	length int
}

// CachedByOptions shares a value derived solely from one rule's immutable
// options. T must be a distinct configuration type owned by the caller.
// A pointer keeps the backing array live and lets the common single-option
// lookup avoid boxing a slice key. Slices with the same start may differ
// in length. Callers can handle constant defaults before this lookup.
func CachedByOptions[T any](ctx RuleContext, options []any, build func() T) T {
	if len(options) == 0 {
		return build()
	}
	var key any = optionSlot[T](&options[0])
	if len(options) > 1 {
		key = optionSpan[T]{&options[0], len(options)}
	}
	return CachedByEnvironment(ctx, key, build)
}
