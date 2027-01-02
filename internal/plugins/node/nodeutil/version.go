package nodeutil

import (
	"strings"

	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/npmsemver"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

const (
	defaultNodeVersionText = ">=16.0.0"
	maxCachedSemverPerGen  = 256
	maxCachedSemverTextLen = 128
)

var defaultNodeVersion = func() npmsemver.Range {
	version, ok := npmsemver.Parse(defaultNodeVersionText)
	if !ok {
		panic("invalid default node version: " + defaultNodeVersionText)
	}
	return version
}()

type cachedSemverResult struct {
	version npmsemver.Range
	ok      bool
}

var semverCache = utils.NewRotatingCache[string, cachedSemverResult](maxCachedSemverPerGen)

// parseCachedNodeVersion parses an immutable npmsemver.Range from raw text.
// Results depend solely on text and carry no Program or filesystem state.
func parseCachedNodeVersion(text string) (npmsemver.Range, bool) {
	if text == defaultNodeVersionText {
		return defaultNodeVersion, true
	}
	if len(text) > maxCachedSemverTextLen {
		return npmsemver.Parse(text)
	}
	if cached, found := semverCache.Get(text); found {
		return cached.version, cached.ok
	}
	version, ok := npmsemver.Parse(text)
	cached, _ := semverCache.LoadOrStore(strings.Clone(text), cachedSemverResult{version: version, ok: ok})
	return cached.version, cached.ok
}

type packageNodeVersionKey string

type packageNodeVersion struct {
	version npmsemver.Range
	ok      bool
}

// ExplicitNodeVersion returns the configured Node version from rule options,
// settings.n, or settings.node without observing Program or reading package.json.
func ExplicitNodeVersion(ctx rule.RuleContext, options map[string]any) (npmsemver.Range, bool) {
	var candidates [3]any
	candidates[0] = options["version"]
	if n, ok := ctx.Settings["n"].(map[string]any); ok {
		candidates[1] = n["version"]
	}
	if node, ok := ctx.Settings["node"].(map[string]any); ok {
		candidates[2] = node["version"]
	}
	for _, raw := range candidates {
		if raw == nil || raw == "" || raw == false || raw == float64(0) {
			continue
		}
		text, isString := raw.(string)
		if !isString {
			text = ecmascript.JSONValueToString(raw)
		}
		if version, ok := parseCachedNodeVersion(text); ok {
			return version, true
		}
	}
	return npmsemver.Range{}, false
}

// ConfiguredNodeVersion follows options, settings.n, settings.node, package
// engines.node, devEngines.runtime, then the upstream >=16.0.0 fallback.
func ConfiguredNodeVersion(ctx rule.RuleContext, options map[string]any) npmsemver.Range {
	if version, ok := ExplicitNodeVersion(ctx, options); ok {
		return version
	}
	if p := program.FromContext(&ctx); p != nil {
		if pkg := packagejson.FindNearestValid(p, ctx.SourceFile.FileName().AsString()); pkg != nil {
			resolved := program.CachedByFS(p, packageNodeVersionKey(pkg.Directory()), func() packageNodeVersion {
				return parsePackageNodeVersion(pkg)
			})
			if resolved.ok {
				return resolved.version
			}
		}
	}
	return defaultNodeVersion
}

func parsePackageNodeVersion(pkg *packagejson.Package) packageNodeVersion {
	if engines, ok := pkg.Field("engines").(map[string]any); ok {
		if text, ok := engines["node"].(string); ok {
			if version, valid := parseCachedNodeVersion(text); valid {
				return packageNodeVersion{version: version, ok: true}
			}
		}
	}
	if devEngines, ok := pkg.Field("devEngines").(map[string]any); ok {
		rawRuntime := devEngines["runtime"]
		entries, ok := rawRuntime.([]any)
		if !ok && rawRuntime != nil {
			entries = []any{rawRuntime}
		}
		for _, raw := range entries {
			entry, _ := raw.(map[string]any)
			if entry["name"] != "node" {
				continue
			}
			if text, ok := entry["version"].(string); ok {
				if version, valid := parseCachedNodeVersion(text); valid {
					return packageNodeVersion{version: version, ok: true}
				}
				break
			}
		}
	}
	return packageNodeVersion{}
}
