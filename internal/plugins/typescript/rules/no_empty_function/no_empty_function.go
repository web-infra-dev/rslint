package no_empty_function

import (
	_ "embed"

	"github.com/web-infra-dev/rslint/internal/rule"
	core "github.com/web-infra-dev/rslint/internal/rules/no_empty_function"
)

//go:embed no_empty_function.schema.json
var schemaJSON []byte

// NoEmptyFunctionRule mirrors typescript-eslint's extension of ESLint's core
// no-empty-function rule. Upstream delegates every non-exempt function to the
// core rule; the Go implementation can share the core listener directly
// because it already understands TypeScript parameter properties, decorators,
// and override methods.
var NoEmptyFunctionRule = rule.CreateRule(rule.Rule{
	Name:   "no-empty-function",
	Schema: rule.NewSchema(schemaJSON),
	Run:    core.RunTSESLint,
})
