package rule

import "sync"

// Schema holds a rule's options JSON Schema bytes and a lazy compilation cache
// slot. Compilation and validation live in internal/rule/schema so rules and
// rule contracts do not transitively pull in the JSON Schema engine.
//
// By convention the schema describes the ESLint-style options array
// (context.options — the config array after the severity level) as a tuple: a
// top-level `{"type": "array", "items": [...]}` — or, for a rule that takes no
// options, `{"type": "array", "maxItems": 0}` with `items` omitted (draft-04's
// own metaschema requires a non-empty schemaArray, so `"items": []` is itself
// invalid). See the <rule-name>.schema.json convention.
type Schema struct {
	rawJSON            []byte
	allowsEmptyOptions bool

	once     sync.Once
	compiled any
	err      error
}

// NewSchema returns a Schema holding rawJSON for lazy compilation on first use.
// rawJSON is typically a `//go:embed`-ed <rule-name>.schema.json sitting beside
// the rule's source.
//
// Rules that take no options should reference the shared [EmptyArraySchema]
// instead of constructing their own copy of the same schema.
func NewSchema(rawJSON []byte) *Schema {
	return &Schema{rawJSON: rawJSON}
}

// NewSchemaAllowingEmptyOptions returns a Schema that is explicitly verified to
// compile cleanly and accept an empty options array ([]). Severity-only rule
// configs (no configured options) may skip compiling such schemas at startup.
func NewSchemaAllowingEmptyOptions(rawJSON []byte) *Schema {
	return &Schema{rawJSON: rawJSON, allowsEmptyOptions: true}
}

// EmptyArraySchema validates that a rule's resolved options array
// (context.options) is empty. Rules that take no options should reference
// this shared schema rather than each carrying their own copy of the same
// schema.json; the lazy once in [Schema.CachedCompile] means it compiles a
// single time process-wide regardless of how many rules use it.
var EmptyArraySchema = NewSchemaAllowingEmptyOptions([]byte(`{"type": "array", "maxItems": 0}`))

// AllowsEmptyOptions reports whether this schema is verified to compile cleanly
// and accept an empty options array ([]).
func (s *Schema) AllowsEmptyOptions() bool {
	return s != nil && s.allowsEmptyOptions
}

// WithAllowsEmptyOptions returns a Schema sharing rawJSON with
// [Schema.AllowsEmptyOptions] set to true. If s is nil or already allows empty
// options, s is returned unchanged. The receiver is never mutated.
func (s *Schema) WithAllowsEmptyOptions() *Schema {
	if s == nil || s.allowsEmptyOptions {
		return s
	}
	return &Schema{rawJSON: s.rawJSON, allowsEmptyOptions: true}
}

// RawJSON returns the schema's original, not-yet-compiled JSON — the same bytes
// passed to NewSchema. Exposed for tooling that needs the schema text
// itself rather than a compiled validator (e.g. tools/dump_rule_schemas, which
// dumps every registered rule's schema for the TypeScript rule-options
// generator).
func (s *Schema) RawJSON() []byte {
	return s.rawJSON
}

// CachedCompile runs fn at most once for this Schema using its raw JSON bytes
// and returns the memoized result across goroutines. Callers should pass a
// consistent compiler function (such as internal/rule/schema's compiler).
func (s *Schema) CachedCompile(fn func(rawJSON []byte) (any, error)) (any, error) {
	s.once.Do(func() {
		s.compiled, s.err = fn(s.rawJSON)
	})
	return s.compiled, s.err
}
