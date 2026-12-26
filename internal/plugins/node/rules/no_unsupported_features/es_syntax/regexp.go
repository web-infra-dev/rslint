// cspell:ignore Chrs Cpmn Diak Dogr Elym Hmnp Hrkt Maka Medf Nagm Nand Ougr Rohg Sogd Sogo Tnsa Vith Wcho Yezi dsuvy
package es_syntax

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils/regexputil"
)

func (c *syntaxChecker) regexpCall(node *ast.Node) {
	if !c.plan.hasAnyRegexp {
		return
	}
	args := node.Arguments()
	pattern, flags := "", ""
	if len(args) > 0 {
		pattern, _ = c.static().EvalToString(args[0])
	}
	if len(args) > 1 {
		flags, _ = c.static().EvalToString(args[1])
	}
	c.regexp(node, pattern, flags)
}

func (c *syntaxChecker) regexp(node *ast.Node, pattern, flags string) {
	if !c.plan.hasAnyRegexp {
		return
	}
	var found featureSet
	if flags != "" {
		for _, entry := range regexpFeatureTable {
			if entry.flag != 0 && c.has(entry.featureIdx) && strings.IndexByte(flags, entry.flag) >= 0 {
				found.set(entry.featureIdx)
			}
		}
	}

	report := func() {
		if found.isEmpty() {
			return
		}
		patternsReported := false
		for _, entry := range regexpFeatureTable {
			if entry.isPattern {
				if !c.has(entry.featureIdx) || patternsReported {
					continue
				}
				// Upstream combines pattern checks at the first enabled pattern
				// listener. Keep same-location diagnostics in that order.
				patternsReported = true
				for _, patternEntry := range regexpFeatureTable {
					if patternEntry.isPattern && found.has(patternEntry.featureIdx) {
						c.report(patternEntry.featureIdx, node)
					}
				}
			} else if found.has(entry.featureIdx) {
				c.report(entry.featureIdx, node)
			}
		}
	}

	hasUnicodeFlag := strings.IndexByte(flags, 'u') >= 0
	needGroupScan := c.plan.hasRegexpGroup && strings.Contains(pattern, "(?<")
	needUnicodePropScan := c.plan.hasRegexpUnicode && hasUnicodeFlag && (strings.Contains(pattern, `\p{`) || strings.Contains(pattern, `\P{`))
	if !needGroupScan && !needUnicodePropScan {
		report()
		return
	}

	// es-x 7.8.0 validates patterns with only its Unicode (u) switch, even for v.
	parsedFlags := regexputil.RegexFlags{Unicode: hasUnicodeFlag}
	if !regexputil.IsValidRegexPattern(pattern, parsedFlags) {
		report()
		return
	}
	inClass := false
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '\\':
			if needUnicodePropScan && i+2 < len(pattern) && (pattern[i+1] == 'p' || pattern[i+1] == 'P') && pattern[i+2] == '{' {
				if end := strings.IndexByte(pattern[i+3:], '}'); end >= 0 {
					property := pattern[i+3 : i+3+end]
					found.set(featRegexpUnicodePropertyEscapes)
					key, value, pair := strings.Cut(property, "=")
					for _, entry := range unicodeProperties {
						if pair && strings.Contains(" Script Script_Extensions sc scx ", " "+key+" ") && strings.Contains(" "+entry.scripts+" ", " "+value+" ") || !pair && strings.Contains(" "+entry.binary+" ", " "+key+" ") {
							found.set(*entry.featureIdx)
						}
					}
				}
			}
			step, ok := regexputil.SkipPatternEscape(pattern, i, parsedFlags)
			if !ok {
				return
			}
			i += step
		case '[':
			inClass = true
			i++
		case ']':
			inClass = false
			i++
		default:
			if needGroupScan && !inClass && strings.HasPrefix(pattern[i:], "(?<") && i+3 < len(pattern) {
				if pattern[i+3] == '=' || pattern[i+3] == '!' {
					found.set(featRegexpLookbehindAssertions)
				} else {
					found.set(featRegexpNamedCaptureGroups)
				}
			}
			i++
		}
	}
	report()
}

func regexpPatternFeature(name string) bool {
	return name == "regexp-lookbehind-assertions" || name == "regexp-named-capture-groups" || strings.HasPrefix(name, "regexp-unicode-property-escapes")
}

// New property names in the editions tracked by es-x 7.8.0. Validation and
// escape handling stay in the existing ECMAScript regular-expression helpers.
var unicodeProperties = []struct {
	featureIdx      *int
	scripts, binary string
}{
	{&featRegexpUnicodePropertyEscapes2019, "Dogr Dogra Gong Gunjala_Gondi Hanifi_Rohingya Maka Makasar Medefaidrin Medf Old_Sogdian Rohg Sogd Sogdian Sogo", "Extended_Pictographic"},
	{&featRegexpUnicodePropertyEscapes2020, "Elym Elymaic Hmnp Nand Nandinagari Nyiakeng_Puachue_Hmong Wancho Wcho", ""},
	{&featRegexpUnicodePropertyEscapes2021, "Chorasmian Chrs Diak Dives_Akuru Khitan_Small_Script Kits Yezi Yezidi", "EBase EComp EMod EPres ExtPict"},
	{&featRegexpUnicodePropertyEscapes2022, "Cpmn Cypro_Minoan Old_Uyghur Ougr Tangsa Tnsa Toto Vith Vithkuqi", ""},
	{&featRegexpUnicodePropertyEscapes2023, "Hrkt Katakana_Or_Hiragana Kawi Nag_Mundari Nagm Unknown Zzzz", ""},
}
