package nodeutil

import (
	"sync"

	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/npmsemver"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

const (
	defaultNodeVersionText = ">=16.0.0"
	maxCachedSemverEntries = 256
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

var (
	semverCacheMu sync.RWMutex
	semverCache   = map[string]cachedSemverResult{
		defaultNodeVersionText: {version: defaultNodeVersion, ok: true},
	}
)

// parseCachedNodeVersion parses an immutable npmsemver.Range from raw text.
// Results depend solely on text and carry no Program or filesystem state.
func parseCachedNodeVersion(text string) (npmsemver.Range, bool) {
	if text == defaultNodeVersionText {
		return defaultNodeVersion, true
	}
	if len(text) > maxCachedSemverTextLen {
		return npmsemver.Parse(text)
	}
	semverCacheMu.RLock()
	cached, found := semverCache[text]
	semverCacheMu.RUnlock()
	if found {
		return cached.version, cached.ok
	}
	version, ok := npmsemver.Parse(text)
	semverCacheMu.Lock()
	if len(semverCache) < maxCachedSemverEntries {
		semverCache[text] = cachedSemverResult{version: version, ok: ok}
	}
	semverCacheMu.Unlock()
	return version, ok
}

type packageNodeVersionKey string

type packageNodeVersion struct {
	version npmsemver.Range
	ok      bool
}

// ConfiguredNodeVersion follows options, settings.n, settings.node, package
// engines.node, devEngines.runtime, then the upstream >=16.0.0 fallback.
func ConfiguredNodeVersion(ctx rule.RuleContext, options map[string]any) npmsemver.Range {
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
			return version
		}
	}
	if p := program.FromContext(&ctx); p != nil {
		if pkg := packagejson.FindNearestValid(p, ctx.SourceFile.FileName().AsString()); pkg != nil {
			resolved := program.CachedByUniverse(p, packageNodeVersionKey(pkg.Directory()), func() packageNodeVersion {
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
