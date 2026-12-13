package utils

import "github.com/web-infra-dev/rslint/internal/rule"

// GlobalAccess is an alias of [rule.GlobalAccess] kept for compatibility with
// callers outside internal/rule.
type GlobalAccess = rule.GlobalAccess

const (
	GlobalAccessUnset    = rule.GlobalAccessUnset
	GlobalAccessOff      = rule.GlobalAccessOff
	GlobalAccessReadonly = rule.GlobalAccessReadonly
	GlobalAccessWritable = rule.GlobalAccessWritable
)

// NormalizeGlobalAccess forwards to [rule.NormalizeGlobalAccess].
func NormalizeGlobalAccess(value any) (access GlobalAccess, ok bool) {
	return rule.NormalizeGlobalAccess(value)
}

// NormalizeInlineGlobalAccess forwards to [rule.NormalizeInlineGlobalAccess].
func NormalizeInlineGlobalAccess(setting string, hasSetting bool) (access GlobalAccess, ok bool) {
	return rule.NormalizeInlineGlobalAccess(setting, hasSetting)
}
