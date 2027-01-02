package expiring_todo_comments

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/npmsemver"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
	"github.com/web-infra-dev/rslint/internal/utils/warningcomments"
)

//go:embed expiring_todo_comments.schema.json
var schemaJSON []byte

// ExpiringTodoCommentsRule follows eslint-plugin-unicorn v76.0.0.
var ExpiringTodoCommentsRule = rule.Rule{
	Name:   "unicorn/expiring-todo-comments",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := getOptions(ctx, options)
		if len(opts.terms) == 0 {
			return nil
		}
		sourceText := ctx.SourceFile.Text()
		if opts.allowWarningComments {
			lbrack := strings.IndexByte(sourceText, '[')
			if lbrack < 0 || strings.IndexByte(sourceText[lbrack+1:], ']') < 0 {
				return nil
			}
		}
		if !textMayContainAnyTerm(sourceText, opts) {
			return nil
		}
		comments := ctx.Comments.All()
		if len(comments) == 0 {
			return nil
		}
		var pkg *packagejson.Package
		pkgLoaded := false
		getPackage := func() *packagejson.Package {
			if !pkgLoaded {
				pkgLoaded = true
				pkg = packagejson.FindNearest(program.FromContext(&ctx), ctx.SourceFile.FileName().AsString())
			}
			return pkg
		}
		// Upstream parseArgument checks package availability from cwd, while
		// comparisons read the package nearest the linted file.
		hasPackageLoaded := false
		hasPackageVal := false
		hasPackage := func() bool {
			if !hasPackageLoaded {
				hasPackageLoaded = true
				p := program.FromContext(&ctx)
				cwd := ctx.ProcessCurrentDirectory()
				if cwd == "" {
					cwd = p.CurrentDirectory()
				}
				hasPackageVal = packagejson.FindNearest(p, tspath.ResolvePath(cwd, "__rslint__.js")) != nil
			}
			return hasPackageVal
		}
		var cachedNowDate string
		currentDate := func() string {
			if opts.hasExplicitDate {
				return opts.date
			}
			if cachedNowDate == "" {
				cachedNowDate = time.Now().UTC().Format(time.DateOnly)
			}
			return cachedNowDate
		}
		for _, comment := range comments {
			value := utils.CommentValue(sourceText, comment)
			trimmed := ecmascript.StringTrim(value)
			if utils.IsDirectiveComment(comment.Kind, trimmed) {
				pattern := disableDirective
				// ESLint only treats disable-line/disable-next-line as line
				// directives; rslint also accepts its own block controls here.
				if comment.Kind == ast.KindSingleLineCommentTrivia && strings.HasPrefix(trimmed, "eslint-") {
					pattern = lineDisableDirective
				}
				if pattern.Test(value) {
					continue
				}
			}
			var unused []string
			for line := range strings.SplitSeq(value, "\n") {
				ignored := false
				for _, pattern := range opts.ignore {
					if pattern.TestOrTimeout(line) {
						ignored = true
						break
					}
				}
				if ignored {
					continue
				}
				report := func(id, message string) {
					ctx.ReportRange(core.NewTextRange(comment.Pos(), comment.End()), rule.RuleMessage{Id: id, Description: message})
				}
				if processComment(line, opts, currentDate, hasPackage, getPackage, report) || opts.allowWarningComments {
					continue
				}
				if utils.IsDirectiveComment(comment.Kind, ecmascript.StringTrim(line)) && selfConfig.Test(line) {
					continue
				}
				unused = append(unused, line)
			}
			// Upstream checks expiration conditions before its warning fallback.
			// Several lines of a block share one diagnostic range.
			for _, line := range unused {
				for i, pattern := range opts.patterns {
					if pattern != nil && pattern.Test(line) {
						ctx.ReportRange(core.NewTextRange(comment.Pos(), comment.End()), rule.RuleMessage{
							Id:          "unexpectedComment",
							Description: fmt.Sprintf("Unexpected '%s': '%s'.", opts.terms[i], warningcomments.Display(line)),
						})
					}
				}
			}
		}
		return nil
	},
}

type ruleOptions struct {
	terms                []string
	lowerTerms           []string
	asciiFirstByteMask   [128]bool
	allTermsASCII        bool
	hasEmptyTerm         bool
	ignore               []*esregexp.RegExp
	patterns             []*esregexp.RegExp
	date                 string
	hasExplicitDate      bool
	checkDates           bool
	allowWarningComments bool
}

var defaultOptions = buildRuleOptions(
	[]string{"todo", "fixme", "xxx"},
	nil,
	"",
	false,
	false,
	true,
)

func getOptions(ctx rule.RuleContext, options []any) *ruleOptions {
	if len(options) == 0 {
		return &defaultOptions
	}
	return rule.CachedByOptions(ctx, options, func() *ruleOptions {
		parsed := parseOptions(options)
		return &parsed
	})
}

func buildRuleOptions(terms []string, ignore []*esregexp.RegExp, date string, hasExplicitDate, checkDates, allowWarningComments bool) ruleOptions {
	opts := ruleOptions{
		terms:                terms,
		lowerTerms:           make([]string, len(terms)),
		allTermsASCII:        true,
		ignore:               ignore,
		date:                 date,
		hasExplicitDate:      hasExplicitDate,
		checkDates:           checkDates,
		allowWarningComments: allowWarningComments,
	}
	for i, term := range terms {
		lower := ecmascript.StringToLowerCase(term)
		opts.lowerTerms[i] = lower
		if len(term) == 0 {
			opts.hasEmptyTerm = true
			continue
		}
		termASCII := true
		for j := range len(term) {
			if term[j] >= utf8.RuneSelf {
				termASCII = false
				break
			}
		}
		if !termASCII {
			opts.allTermsASCII = false
		} else {
			first := lower[0]
			opts.asciiFirstByteMask[first] = true
			if first >= 'a' && first <= 'z' {
				opts.asciiFirstByteMask[first-('a'-'A')] = true
			}
		}
	}
	if !allowWarningComments && len(terms) > 0 {
		opts.patterns = make([]*esregexp.RegExp, len(terms))
		for i, term := range terms {
			// Unicorn passes no location to the core rule, which selects anywhere.
			opts.patterns[i] = warningcomments.Pattern(term, "anywhere", "")
		}
	}
	return opts
}

func parseOptions(options []any) ruleOptions {
	if len(options) == 0 {
		return defaultOptions
	}
	terms := defaultOptions.terms
	var ignore []*esregexp.RegExp
	date := ""
	hasExplicitDate := false
	allowWarningComments := true
	checkDates := false
	object, _ := options[0].(map[string]any)
	if rawTerms, ok := object["terms"].([]any); ok {
		terms = nil
		for _, term := range rawTerms {
			if text, ok := term.(string); ok {
				terms = append(terms, text)
			}
		}
	}
	if rawDate, ok := object["date"].(string); ok {
		date = rawDate
		hasExplicitDate = true
	}
	if value, ok := object["allowWarningComments"].(bool); ok {
		allowWarningComments = value
	}
	checkDates, _ = object["checkDates"].(bool)
	patterns, _ := object["ignore"].([]any)
	for _, value := range patterns {
		pattern := ecmascript.JSONValueToString(value)
		if compiled, err := esregexp.Compile(pattern, "u"); err == nil {
			ignore = append(ignore, compiled)
		}
	}
	return buildRuleOptions(terms, ignore, date, hasExplicitDate, checkDates, allowWarningComments)
}

func textMayContainAnyTerm(text string, opts *ruleOptions) bool {
	if !opts.allTermsASCII || opts.hasEmptyTerm {
		return true
	}
	for i := range len(text) {
		b := text[i]
		if b >= utf8.RuneSelf {
			// Non-ASCII bytes can participate in Unicode case folding (e.g.
			// U+017F 'ſ' -> 's', U+212A 'K' -> 'k'); fall back conservatively.
			return true
		}
		if !opts.asciiFirstByteMask[b] {
			continue
		}
		for _, term := range opts.lowerTerms {
			if matchASCIILowerAt(text, i, term) {
				return true
			}
		}
	}
	return false
}

func matchASCIILowerAt(text string, start int, lowerTerm string) bool {
	if start+len(lowerTerm) > len(text) {
		return false
	}
	for j := range len(lowerTerm) {
		b := text[start+j]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if b != lowerTerm[j] {
			return false
		}
	}
	return true
}

var (
	argumentsPattern      = esregexp.MustCompile(`\[([^}]+)]`, "")
	datePattern           = esregexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`, "")
	inclusionPattern      = esregexp.MustCompile(`^[+-]\s*(\S+)`, "")
	comparisonPattern     = esregexp.MustCompile(`^(\S+)@(>|>=)(\d+(?:\.\d+){0,2}(?:-[\d\-a-z]+(?:\.[\d\-a-z]+)*)?(?:\+[\d\-a-z]+(?:\.[\d\-a-z]+)*)?)`, "i")
	packageVersionPattern = esregexp.MustCompile(`^(>|>=)(\d+(?:\.\d+){0,2}(?:-[\d\-a-z]+(?:\.[\d\-a-z]+)*)?(?:\+[\d\-a-z]+(?:\.[\d\-a-z]+)*)?)\s*$`, "")
	disableDirective      = esregexp.MustCompile(`^\s*(?:eslint|rslint)-(?:enable|disable(?:-next-line|-line)?)(?:\s|$)`, "u")
	lineDisableDirective  = esregexp.MustCompile(`^\s*eslint-disable-(?:next-line|line)(?:\s|$)`, "u")
	selfConfig            = esregexp.MustCompile(`\bno-warning-comments\b`, "u")
)

type argument struct{ kind, name, condition, version string }

func captures(pattern *esregexp.RegExp, text string) []string {
	match, _ := pattern.FindStringSubmatch(text)
	return match
}

func parseArgument(text string, hasPackage func() bool) argument {
	if datePattern.Test(text) {
		return argument{kind: "dates", version: text}
	}
	// Upstream's non-Unicode \S{2,} counts UTF-16 units, so one emoji
	// qualifies. Keep that length check outside the code-point matcher.
	if match := captures(inclusionPattern, text); match != nil && ecmascript.StringCodeUnitCount(match[1]) >= 2 {
		if !hasPackage() {
			return argument{kind: "unknowns", name: text}
		}
		return argument{kind: "dependencies", name: ecmascript.StringTrim(text[1:]), condition: text[:1]}
	}
	if match := captures(comparisonPattern, text); match != nil && ecmascript.StringCodeUnitCount(match[1]) >= 2 {
		if !hasPackage() {
			return argument{kind: "unknowns", name: text}
		}
		arg := argument{kind: "dependencies", name: match[1], condition: match[2], version: match[3]}
		switch {
		case arg.name == "engine:node":
			arg.kind = "engines"
		case strings.HasPrefix(arg.name, "engine:"):
			return argument{kind: "unknowns", name: text}
		case strings.HasPrefix(arg.name, "peer:"):
			arg.kind = "peerDependencies"
			arg.name = strings.TrimPrefix(arg.name, "peer:")
		}
		return arg
	}
	if match := captures(packageVersionPattern, text); match != nil {
		if hasPackage() {
			return argument{kind: "packageVersions", condition: match[1], version: match[2]}
		}
	}
	return argument{kind: "unknowns", name: text}
}

func processComment(text string, opts *ruleOptions, currentDate func() string, hasPackage func() bool, getPackage func() *packagejson.Package, report func(string, string)) bool {
	if !strings.Contains(text, "[") {
		return false
	}
	lower := ecmascript.StringToLowerCase(text)
	hasTerm := false
	for _, term := range opts.lowerTerms {
		if strings.Contains(lower, term) {
			hasTerm = true
			break
		}
	}
	if !hasTerm {
		return false
	}
	match := captures(argumentsPattern, text)
	if match == nil {
		return false
	}
	groups := make(map[string][]argument)
	for raw := range strings.SplitSeq(match[1], ",") {
		arg := parseArgument(ecmascript.StringTrim(raw), hasPackage)
		groups[arg.kind] = append(groups[arg.kind], arg)
	}
	message := ecmascript.StringTrim(text[strings.IndexByte(text, ']')+1:])
	message = ecmascript.StringTrim(strings.TrimPrefix(message, ":"))
	emit := func(id, prefix string) { report("unicorn/"+id, prefix+". "+message) }
	field := func(names ...string) any {
		pkg := getPackage()
		if pkg == nil {
			return nil
		}
		return pkg.Field(names...)
	}
	used := len(groups) > 1 || len(groups["unknowns"]) == 0
	if dates := groups["dates"]; len(dates) > 1 {
		values := make([]string, len(dates))
		for i, date := range dates {
			values[i] = date.version
		}
		emit("avoidMultipleDates", "Avoid using multiple expiration dates: "+strings.Join(values, ", "))
	} else if len(dates) == 1 && opts.checkDates && reachedDate(dates[0].version, currentDate()) {
		emit("expiredTodo", "Past due date: "+dates[0].version)
	}
	if versions := groups["packageVersions"]; len(versions) > 1 {
		values := make([]string, len(versions))
		for i, v := range versions {
			values[i] = v.condition + v.version
		}
		emit("avoidMultiplePackageVersions", "Avoid using multiple package versions: "+strings.Join(values, ", "))
	} else if len(versions) == 1 && versionMatches(field("version"), versions[0]) {
		emit("reachedPackageVersion", "Past due package version: "+versions[0].condition+versions[0].version)
	}
	for _, dependency := range groups["dependencies"] {
		raw := field("dependencies", dependency.name)
		if dev, ok := field("devDependencies").(map[string]any); ok {
			if value, exists := dev[dependency.name]; exists {
				raw = value
			}
		}
		switch dependency.condition {
		case "+":
			if truthy(raw) {
				emit("havePackage", "Due since "+dependency.name+" was installed")
			}
		case "-":
			if !truthy(raw) {
				emit("dontHavePackage", "Due since "+dependency.name+" was removed")
			}
		default:
			if isCatalog(raw) {
				emit("unsupportedCatalogProtocol", "Cannot check dependency version because "+dependency.name+" uses the unsupported `catalog:` protocol")
			} else if versionMatches(raw, dependency) {
				emit("versionMatches", "Due since package version matched: "+dependency.name+" "+dependency.condition+" "+dependency.version)
			}
		}
	}
	for _, peer := range groups["peerDependencies"] {
		raw, _ := field("peerDependencies", peer.name).(string)
		if isCatalog(raw) {
			emit("unsupportedCatalogProtocol", "Cannot check peer dependency version because "+peer.name+" uses the unsupported `catalog:` protocol")
			continue
		}
		if versions, ok := npmsemver.Parse(raw); ok && raw != "" {
			if floor, ok := versions.MinVersion(); ok && npmsemver.SatisfiesComparison(floor, peer.condition+peer.version) {
				emit("peerVersionMatches", "Due since peer dependency version matched: "+peer.name+" "+peer.condition+" "+peer.version)
			}
		}
	}
	for _, engine := range groups["engines"] {
		if versionMatches(field("engines", "node"), engine) {
			emit("engineMatches", "Due since Node.js version matched: node"+engine.condition+engine.version)
		}
	}
	for _, unknown := range groups["unknowns"] {
		original := unknown.name
		if index := strings.IndexByte(original, '>'); index >= 0 && !strings.Contains(original, "@") {
			fixed := original[:index] + "@" + original[index:]
			if parseArgument(fixed, hasPackage).kind != "unknowns" {
				used = true
				emit("missingAtSymbol", fmt.Sprintf("Missing '@' on TODO argument. On '%s' use '%s'", original, fixed))
				continue
			}
		}
		fixed := strings.ReplaceAll(original, " ", "")
		if parseArgument(fixed, hasPackage).kind != "unknowns" {
			used = true
			emit("removeWhitespaces", fmt.Sprintf("Avoid using whitespace on TODO argument. On '%s' use '%s'", original, fixed))
		}
	}
	return used
}

func isCatalog(value any) bool { text, _ := value.(string); return strings.HasPrefix(text, "catalog:") }

func truthy(value any) bool {
	switch value := value.(type) {
	case nil:
		return false
	case bool:
		return value
	case string:
		return value != ""
	case float64:
		return value != 0
	default:
		return true
	}
}

func versionMatches(raw any, arg argument) bool {
	if !truthy(raw) {
		return false
	}
	text := ecmascript.JSONValueToString(raw)
	for _, prefix := range []string{">=", "<=", ">", "<", "~", "^"} {
		if strings.HasPrefix(text, prefix) {
			text = strings.TrimPrefix(text, prefix)
			break
		}
	}
	text, _, _ = strings.Cut(text, " ")
	version, ok := npmsemver.CoerceVersion(text)
	return ok && npmsemver.SatisfiesComparison(version, arg.condition+arg.version)
}

func reachedDate(past, now string) bool {
	parse := func(text string) (time.Time, bool) {
		if !datePattern.Test(text) {
			return time.Time{}, false
		}
		year, _ := strconv.Atoi(text[:4])
		month, _ := strconv.Atoi(text[5:7])
		day, _ := strconv.Atoi(text[8:])
		if month < 1 || month > 12 || day < 1 || day > 31 {
			return time.Time{}, false
		}
		// Date.parse normalizes e.g. February 30, but rejects day 32.
		return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC), true
	}
	before, validBefore := parse(past)
	after, validAfter := parse(now)
	return validBefore && validAfter && before.Before(after)
}
