package program

import "github.com/web-infra-dev/rslint/internal/rule"

var _ rule.ProgramBinding = (*Program)(nil)

// BindContext binds sourceProgram onto ctx as its sole source authority.
// A nil sourceProgram passes an untyped nil binding so ctx never carries a
// typed-nil [rule.ProgramBinding] interface.
func BindContext(ctx rule.RuleContext, sourceProgram *Program) rule.RuleContext {
	if sourceProgram == nil {
		return ctx.WithProgramBinding(nil)
	}
	return ctx.WithProgramBinding(sourceProgram)
}

// FromContext returns the authoritative *Program bound to ctx after recording
// a rule access observation. Returns nil when ctx is nil or unbound.
func FromContext(ctx *rule.RuleContext) *Program {
	if ctx == nil {
		return nil
	}
	binding := ctx.ProgramBinding()
	if binding == nil {
		return nil
	}
	p, _ := binding.(*Program)
	return p
}

// CachedByProgram shares immutable derived state across every rule context in
// one source generation. Cache lifetime and backend ownership are encapsulated
// by Program; rules only provide a configuration-complete key and builder.
func CachedByProgram[T any](ctx rule.RuleContext, key any, build func() T) T {
	return Cached(FromContext(&ctx), key, build)
}

type environmentCacheKey struct {
	environment *rule.RuleEnvironment
	key         any
}

// CachedByEnvironment shares immutable configuration-derived values across
// files using the same environment and Program generation. Keys must include
// other construction inputs, such as cwd, and use a consumer-owned named type.
// Values must not retain a Program, RuleContext, or file-specific state.
//
// Manually assembled contexts without a bound environment call build directly,
// allowing consumers to retain their content-based compatibility cache.
func CachedByEnvironment[T any](ctx rule.RuleContext, key any, build func() T) T {
	env := ctx.Environment()
	if env == nil {
		return build()
	}
	return CachedByProgram(ctx, environmentCacheKey{env, key}, build)
}
