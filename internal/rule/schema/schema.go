package schema

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/web-infra-dev/rslint/internal/rule"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

type compiledSchema struct {
	schema *jsonschema.Schema
	// doc is the schema's own raw decoded document. It exists solely so
	// [literalDefault] can recover a literal `default` written directly
	// beside a bare `$ref` — a value the compiled *jsonschema.Schema itself
	// never carries, since the underlying library discards every sibling
	// keyword next to "$ref" for Draft 4.
	doc any
}

func compileCached(s *rule.Schema) (*compiledSchema, error) {
	val, err := s.CachedCompile(func(rawJSON []byte) (any, error) {
		compiled, doc, err := compileSchemaJSON(rawJSON)
		if err != nil {
			return nil, err
		}
		return &compiledSchema{schema: compiled, doc: doc}, nil
	})
	if err != nil {
		return nil, err
	}
	cs, _ := val.(*compiledSchema)
	return cs, nil
}

// Compile compiles the schema's raw JSON exactly once (memoized on s) and
// returns the compiled validator; every subsequent call — from any goroutine —
// returns the same compiled schema (or the same compile error).
//
// Each compilation uses its own private jsonschema.Compiler, so a `$ref` in
// one rule's schema can never resolve into another rule's `$defs` or
// resources, even if two schemas happen to reuse the same `$id`.
func Compile(s *rule.Schema) (*jsonschema.Schema, error) {
	cs, err := compileCached(s)
	if err != nil {
		return nil, err
	}
	return cs.schema, nil
}

// Validate compiles s (once), fills a rule's resolved options array
// (context.options — the config array after the severity level) with
// schema-declared defaults, then validates the result against the compiled
// schema. It returns the compile error, if any, otherwise any validation
// error. A nil options slice is validated as an empty options array, not as
// JSON null.
//
// Defaults are applied the way ajv's `useDefaults` option does: object
// `properties` (including keys only matched by `patternProperties` or a
// schema-valued `additionalProperties`, for keys already present) and array
// `items` — both tuple-style (a slot's own default can grow the array) and
// list-style (the same schema applied to every already-present element,
// never growing the array) — are filled in, including through a `$ref` once
// the property/item it's attached to is already present, and through every
// `allOf` branch (unambiguous, since all of them must hold) — see
// [applyDefaults]. Defaults are never applied inside `anyOf`/`oneOf`/`not`,
// since which branch applies (if any) is genuinely ambiguous.
//
// Like ajv — which fills defaults directly into the instance it validates —
// the fill mutates the options' own maps and slices in place, so a defaulted
// property lands in the caller's data. The one exception is a grown array:
// appending a missing tuple slot's default can't reach the caller's slice
// header, so the grown options exist only for the validation itself. That,
// too, matches observable ESLint behavior: ESLint validates a shallow copy
// (`ruleOptions.slice(1)`) of the very array it later re-slices the rule's
// runtime options from, so an ajv-grown tuple slot never reaches the rule
// either — only defaults filled into already-present (shared) objects do.
//
// The compiled schema itself is never mutated, so Validate is safe for
// concurrent use on distinct options values; two goroutines must not
// Validate the very same options value at once.
func Validate(s *rule.Schema, options []any) error {
	_, err := ValidateWithDefaults(s, options)
	return err
}

// ValidateWithDefaults is [Validate] with access to the defaults-applied
// options value — including a tuple-grown array that in-place mutation alone
// can't hand back.
func ValidateWithDefaults(s *rule.Schema, options []any) ([]any, error) {
	cs, err := compileCached(s)
	if err != nil {
		return options, err
	}
	if options == nil {
		options = []any{}
	}
	// applyDefaults returns a value of its input's own kind, so a []any in is
	// always a []any out (possibly grown by tuple defaults).
	applied, _ := applyDefaults(cs.schema, options, cs.doc).([]any)
	if err := cs.schema.Validate(applied); err != nil {
		return applied, err
	}
	return applied, nil
}

// compileSchemaJSON does the actual one-time compilation work behind
// [Compile], returning both the compiled schema and the raw decoded
// document it was compiled from (kept for [literalDefault]).
func compileSchemaJSON(rawJSON []byte) (*jsonschema.Schema, any, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(rawJSON))
	if err != nil {
		return nil, nil, err
	}

	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft4)
	c.UseRegexpEngine(jsRegexpEngine)
	c.RegisterFormat(&jsonschema.Format{
		Name:     "regex-u",
		Validate: validateUnicodeRegexp,
	})
	// An absolute URI in a private scheme, so the schema's base URL can never
	// be confused with (or resolve against) a real file path or another
	// resource's URL the way a bare relative "schema.json" could.
	const resourceURL = "rslint:///schema.json"
	if err := c.AddResource(resourceURL, doc); err != nil {
		return nil, nil, err
	}
	compiled, err := c.Compile(resourceURL)
	if err != nil {
		return nil, nil, err
	}
	return compiled, doc, nil
}

// applyDefaults recursively fills missing object properties and array items
// in v with the defaults declared on s. It mutates and returns v (or, for a
// tuple that must grow, a value built from appending onto v) rather than
// copying it — matching ajv's own useDefaults, which also inserts its
// defaults directly into the instance being validated rather than a copy.
func applyDefaults(s *jsonschema.Schema, v any, doc any) any {
	switch val := v.(type) {
	case map[string]any:
		for _, src := range defaultSources(s) {
			for key, prop := range src.Properties {
				if _, ok := val[key]; !ok {
					def, ok := literalDefault(prop, doc)
					if !ok {
						continue
					}
					val[key] = normalizeNumbers(DeepCopyJSON(def))
				}
				val[key] = applyDefaults(prop, val[key], doc)
			}
			for key, elem := range val {
				if _, declared := src.Properties[key]; declared {
					continue // already handled above
				}
				if propSchema, ok := matchAdditionalOrPattern(src, key); ok {
					val[key] = applyDefaults(propSchema, elem, doc)
				}
			}
		}
		return val
	case []any:
		switch items := resolveRef(s).Items.(type) {
		case []*jsonschema.Schema:
			origLen := len(val)
			for i, item := range items {
				if i < origLen {
					val[i] = applyDefaults(item, val[i], doc)
					continue
				}
				def, ok := literalDefault(item, doc)
				if !ok {
					// No default to contribute at this position: don't grow
					// the array on its account (ajv likewise emits no code
					// at all for a tuple position without a declared
					// default).
					continue
				}
				for len(val) < i {
					val = append(val, nil) // pad any not-yet-visited gap up to i
				}
				val = append(val, applyDefaults(item, normalizeNumbers(DeepCopyJSON(def)), doc))
			}
		case *jsonschema.Schema:
			// List-style items: the same schema governs every element, so
			// each element already present gets its own defaults filled in
			// independently — but, matching ajv, `items` never determines
			// the array's length, so a too-short array is never padded on
			// its account (unlike a tuple position with its own literal
			// default, which does grow the array — see the case above).
			for i := range val {
				val[i] = applyDefaults(items, val[i], doc)
			}
		}
		return val
	default:
		return v
	}
}

// defaultSources returns, in order, every schema whose own `properties` (and
// `patternProperties`/`additionalProperties`) should contribute when filling
// in an object's defaults at this level: s itself (after following its
// `$ref` chain via [resolveRef]), plus, recursively, every `allOf` branch's
// own sources.
func defaultSources(s *jsonschema.Schema) []*jsonschema.Schema {
	return collectDefaultSources(s, map[*jsonschema.Schema]bool{})
}

func collectDefaultSources(s *jsonschema.Schema, seen map[*jsonschema.Schema]bool) []*jsonschema.Schema {
	s = resolveRef(s)
	if seen[s] {
		return nil
	}
	seen[s] = true
	sources := []*jsonschema.Schema{s}
	for _, branch := range s.AllOf {
		sources = append(sources, collectDefaultSources(branch, seen)...)
	}
	return sources
}

// matchAdditionalOrPattern returns the schema that governs key on s when key
// isn't declared as one of s's own named `properties` — first checking
// `patternProperties`, then falling back to `additionalProperties` when it's
// itself a schema (as opposed to a bare boolean or absent).
func matchAdditionalOrPattern(s *jsonschema.Schema, key string) (*jsonschema.Schema, bool) {
	for re, propSchema := range s.PatternProperties {
		if re.MatchString(key) {
			return propSchema, true
		}
	}
	if propSchema, ok := s.AdditionalProperties.(*jsonschema.Schema); ok {
		return propSchema, true
	}
	return nil, false
}

// literalDefault returns the value [applyDefaults] should insert into an
// absent slot governed by s, or false if s declares none.
func literalDefault(s *jsonschema.Schema, doc any) (any, bool) {
	if s.Default != nil {
		return *s.Default, true
	}
	if s.Ref == nil {
		return nil, false
	}
	node, ok := lookupPointer(doc, locationFragment(s.Location))
	if !ok {
		return nil, false
	}
	obj, ok := node.(map[string]any)
	if !ok {
		return nil, false
	}
	def, ok := obj["default"]
	return def, ok
}

// locationFragment returns the JSON Pointer fragment of a compiled schema's
// Location — an absolute URL of the form "<base>#/json/pointer/segments".
func locationFragment(location string) string {
	if i := strings.IndexByte(location, '#'); i != -1 {
		return location[i+1:]
	}
	return ""
}

// lookupPointer resolves an RFC 6901 JSON Pointer against doc, the document
// originally decoded by [jsonschema.UnmarshalJSON] in [compileSchemaJSON].
func lookupPointer(doc any, pointer string) (any, bool) {
	cur := doc
	if pointer == "" {
		return cur, true
	}
	for _, tok := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		tok = strings.NewReplacer("~1", "/", "~0", "~").Replace(tok)
		switch v := cur.(type) {
		case map[string]any:
			next, ok := v[tok]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(tok)
			if err != nil || idx < 0 || idx >= len(v) {
				return nil, false
			}
			cur = v[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

// resolveRef follows s's `$ref` chain, if any, to the schema whose own
// `Properties`/`Items` [applyDefaults] should walk.
func resolveRef(s *jsonschema.Schema) *jsonschema.Schema {
	seen := map[*jsonschema.Schema]bool{}
	for s.Ref != nil && !seen[s] {
		seen[s] = true
		s = s.Ref
	}
	return s
}

// jsRegexpEngine compiles pattern the way ajv itself does: as a JavaScript
// RegExp, not a Go RE2 regexp.
func jsRegexpEngine(pattern string) (jsonschema.Regexp, error) {
	re, err := esregexp.Compile(pattern, "")
	if err != nil {
		return nil, err
	}
	return jsRegexp{re}, nil
}

// validateUnicodeRegexp verifies a rule option intended for
// `new RegExp(pattern, "u")`. This is deliberately a separate format from
// JSON Schema's standard "regex", whose semantics are an unflagged RegExp.
func validateUnicodeRegexp(v any) error {
	pattern, ok := v.(string)
	if !ok {
		return nil
	}
	_, err := esregexp.Compile(pattern, "u")
	return err
}

// jsRegexp adapts *esregexp.RegExp to satisfy jsonschema.Regexp.
type jsRegexp struct {
	re *esregexp.RegExp
}

func (r jsRegexp) String() string {
	return r.re.Source()
}

func (r jsRegexp) MatchString(s string) bool {
	return r.re.Test(s)
}

// DeepCopyJSON returns a copy of v in which every nested map[string]any and
// []any is freshly allocated, so mutating the result can never reach v itself.
func DeepCopyJSON(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, v2 := range val {
			out[k] = DeepCopyJSON(v2)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, v2 := range val {
			out[i] = DeepCopyJSON(v2)
		}
		return out
	default:
		return v
	}
}

// normalizeNumbers mutates v in place, converting any json.Number leaves to
// float64, and returns it.
func normalizeNumbers(v any) any {
	switch val := v.(type) {
	case map[string]any:
		for k, v2 := range val {
			val[k] = normalizeNumbers(v2)
		}
		return val
	case []any:
		for i, v2 := range val {
			val[i] = normalizeNumbers(v2)
		}
		return val
	case json.Number:
		f, _ := val.Float64()
		return f
	default:
		return v
	}
}
