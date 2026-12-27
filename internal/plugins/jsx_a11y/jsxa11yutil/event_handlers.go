package jsxa11yutil

import (
	"math"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// Event handler name groups mirror jsx-ast-utils'
// `eventHandlersByType` map. Each group corresponds to a single key in that
// upstream map; rules that need a multi-group default (e.g. the
// no-noninteractive-element-interactions / no-static-element-interactions
// defaults of `focus + image + keyboard + mouse`) compose these slices
// themselves rather than depending on a fixed shape.
//
// Source: https://github.com/jsx-eslint/jsx-ast-utils/blob/main/src/eventHandlers.js
// Order within each group matches the upstream array — semantically
// irrelevant (every consumer uses set membership) but kept for auditability.
var (
	// EventHandlersMouse mirrors `eventHandlersByType.mouse`.
	EventHandlersMouse = []string{
		"onClick",
		"onContextMenu",
		"onDblClick",
		"onDoubleClick",
		"onDrag",
		"onDragEnd",
		"onDragEnter",
		"onDragExit",
		"onDragLeave",
		"onDragOver",
		"onDragStart",
		"onDrop",
		"onMouseDown",
		"onMouseEnter",
		"onMouseLeave",
		"onMouseMove",
		"onMouseOut",
		"onMouseOver",
		"onMouseUp",
	}

	// EventHandlersKeyboard mirrors `eventHandlersByType.keyboard`.
	EventHandlersKeyboard = []string{
		"onKeyDown",
		"onKeyPress",
		"onKeyUp",
	}

	// EventHandlersFocus mirrors `eventHandlersByType.focus`.
	EventHandlersFocus = []string{
		"onFocus",
		"onBlur",
	}

	// EventHandlersImage mirrors `eventHandlersByType.image`.
	EventHandlersImage = []string{
		"onLoad",
		"onError",
	}
)

// InteractiveEventHandlerNames mirrors the
// `[].concat(eventHandlersByType.mouse, eventHandlersByType.keyboard)`
// constant that `interactive-supports-focus` (and any future rule that
// imports `interactiveProps` from jsx-ast-utils) hands to `hasAnyProp`.
//
// Order matches the upstream concat (mouse first, then keyboard) for
// auditability — semantically irrelevant because every consumer uses set
// membership rather than ordering.
var InteractiveEventHandlerNames = func() []string {
	out := make([]string, 0, len(EventHandlersMouse)+len(EventHandlersKeyboard))
	out = append(out, EventHandlersMouse...)
	out = append(out, EventHandlersKeyboard...)
	return out
}()

// DefaultStaticInteractionHandlers mirrors upstream's
// `defaultInteractiveProps` constant in `no-static-element-interactions`:
//
//	[].concat(
//	  eventHandlersByType.focus,
//	  eventHandlersByType.keyboard,
//	  eventHandlersByType.mouse,
//	);
//
// Composed from the per-group slices above to keep the source-of-truth in one
// place. Order matches the upstream concat (focus → keyboard → mouse);
// consumers iterate to check `hasProp + non-null value`, so order is
// semantically irrelevant.
var DefaultStaticInteractionHandlers = func() []string {
	out := make([]string, 0, len(EventHandlersFocus)+len(EventHandlersKeyboard)+len(EventHandlersMouse))
	out = append(out, EventHandlersFocus...)
	out = append(out, EventHandlersKeyboard...)
	out = append(out, EventHandlersMouse...)
	return out
}()

const (
	fnvOffset64 = 14695981039346656037
	fnvPrime64  = 1099511628211
)

func isASCIIString(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// asciiUpperFNV64 computes the FNV-1a 64-bit hash of an all-ASCII string after
// ASCII uppercasing, without allocating.
func asciiUpperFNV64(s string) uint64 {
	var h uint64 = fnvOffset64
	for i := range len(s) {
		c := s[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		h ^= uint64(c)
		h *= fnvPrime64
	}
	return h
}

// PropNameSet is a precomputed case-insensitive (ECMAScript
// String.prototype.toUpperCase) set of JSX attribute names, mirroring
// jsx-ast-utils' `ignoreCase: true` comparison with O(1) lookup and zero
// allocations on ASCII attribute names of any length.
type PropNameSet struct {
	upper          map[string]string
	longByHash     map[uint64][]string // all-ASCII uppercased entries with len > 64, indexed by asciiUpperFNV64
	asciiFirstMask [2]uint64
	minLen         int
	maxLen         int
}

// NewPropNameSet builds a PropNameSet from names using ECMAScript uppercasing.
func NewPropNameSet(names []string) PropNameSet {
	if len(names) == 0 {
		return PropNameSet{}
	}
	s := PropNameSet{
		upper:  make(map[string]string, len(names)),
		minLen: math.MaxInt,
	}
	for _, name := range names {
		u := ecmascript.StringToUpperCase(name)
		if _, exists := s.upper[u]; exists {
			continue
		}
		s.upper[u] = u
		if len(u) > 64 && isASCIIString(u) {
			if s.longByHash == nil {
				s.longByHash = make(map[uint64][]string)
			}
			h := asciiUpperFNV64(u)
			s.longByHash[h] = append(s.longByHash[h], u)
		}
		if len(u) < s.minLen {
			s.minLen = len(u)
		}
		if len(u) > s.maxLen {
			s.maxLen = len(u)
		}
		if len(u) > 0 && u[0] < utf8.RuneSelf {
			s.asciiFirstMask[u[0]>>6] |= 1 << (u[0] & 63)
		}
	}
	return s
}

// Len returns the number of distinct uppercased prop names in the set.
func (s *PropNameSet) Len() int {
	if s == nil {
		return 0
	}
	return len(s.upper)
}

// canonical returns the interned uppercased name matching propName and true if
// present, or ("", false) otherwise. All ASCII lookups (including names longer
// than 64 bytes) run in O(1) without heap allocations.
func (s *PropNameSet) canonical(propName string) (string, bool) {
	if s == nil || len(s.upper) == 0 {
		return "", false
	}
	if len(propName) == 0 {
		u, ok := s.upper[""]
		return u, ok
	}
	first := propName[0]
	if first < utf8.RuneSelf {
		if first >= 'a' && first <= 'z' {
			first -= 'a' - 'A'
		}
		// Every ASCII byte uppercases to a single ASCII byte in ECMAScript's
		// locale-independent toUpperCase, independent of following bytes.
		if s.asciiFirstMask[first>>6]&(1<<(first&63)) == 0 {
			return "", false
		}
		var buf [64]byte
		if len(propName) <= len(buf) {
			buf[0] = first
			for i := 1; i < len(propName); i++ {
				c := propName[i]
				if c >= utf8.RuneSelf {
					u, ok := s.upper[ecmascript.StringToUpperCase(propName)]
					return u, ok
				}
				if c >= 'a' && c <= 'z' {
					c -= 'a' - 'A'
				}
				buf[i] = c
			}
			if len(propName) < s.minLen || len(propName) > s.maxLen {
				return "", false
			}
			u, ok := s.upper[string(buf[:len(propName)])]
			return u, ok
		}
		// len(propName) > 64: stay O(1) and allocation-free for ASCII strings
		// via longByHash; fall through to StringToUpperCase only on non-ASCII bytes.
		if isASCIIString(propName[1:]) {
			if len(s.longByHash) == 0 || len(propName) < s.minLen || len(propName) > s.maxLen {
				return "", false
			}
			for _, candidate := range s.longByHash[asciiUpperFNV64(propName)] {
				if asciiUpperEquals(propName, candidate) {
					return candidate, true
				}
			}
			return "", false
		}
	}
	u, ok := s.upper[ecmascript.StringToUpperCase(propName)]
	return u, ok
}

// asciiUpperEquals reports whether all-ASCII src equals upperTarget after
// ASCII uppercasing.
func asciiUpperEquals(src, upperTarget string) bool {
	if len(src) != len(upperTarget) {
		return false
	}
	for i := range len(src) {
		c := src[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c != upperTarget[i] {
			return false
		}
	}
	return true
}

// Has reports whether propName matches any entry in s under ECMAScript
// String.prototype.toUpperCase equality (identical to
// ecmascript.EqualsWhenUppercased).
func (s *PropNameSet) Has(propName string) bool {
	_, ok := s.canonical(propName)
	return ok
}

// InteractiveEventHandlerSet is the precomputed [PropNameSet] view of
// [InteractiveEventHandlerNames] (mouse + keyboard).
var InteractiveEventHandlerSet = NewPropNameSet(InteractiveEventHandlerNames)

// DefaultStaticInteractionHandlerSet is the precomputed [PropNameSet] view of
// [DefaultStaticInteractionHandlers] (focus + keyboard + mouse).
var DefaultStaticInteractionHandlerSet = NewPropNameSet(DefaultStaticInteractionHandlers)

// HasAnyJsxPropStrictSet is the precomputed-set counterpart of
// [HasAnyJsxPropStrict]: returns true iff any direct JsxAttribute in attrs
// matches a name in names (case-insensitive via ECMAScript toUpperCase;
// spread attributes are opaque).
func HasAnyJsxPropStrictSet(attrs []*ast.Node, names *PropNameSet) bool {
	if names == nil || names.Len() == 0 {
		return false
	}
	for _, attr := range attrs {
		if attr.Kind != ast.KindJsxAttribute {
			continue
		}
		if names.Has(reactutil.GetJsxPropName(attr)) {
			return true
		}
	}
	return false
}

// HasNonNullInteractiveHandler reports whether attrs contains at least one
// direct JsxAttribute whose name is in handlers (case-insensitive) AND whose
// resolved attribute value is non-nullish (!PropValueIsNullish).
//
// When resolveLiteralSpreads is true, mirrors upstream's
// `handlers.some(h => hasProp(attrs, h) && getPropValue(getProp(attrs, h)) != null)`:
// `hasProp` requires a direct JsxAttribute (spreadStrict: true), while
// `getProp` resolves the first matching attribute in source order including
// literal object spreads.
//
// When resolveLiteralSpreads is false, mirrors the spreadStrict `getProp`
// variant (used by no-static-element-interactions): only direct JsxAttributes
// participate, and for duplicate direct attributes only the first occurrence
// for each case-folded handler name is inspected.
func HasNonNullInteractiveHandler(attrs []*ast.Node, handlers *PropNameSet, resolveLiteralSpreads bool) bool {
	if handlers == nil || handlers.Len() == 0 {
		return false
	}
	// Track canonical uppercased names whose earliest occurrence has already
	// been evaluated as nullish (using firstNullish + hasFirstNullish to avoid
	// allocating a map for 0 or 1 nullish handlers while still supporting `""`).
	// Literal object spreads are flushed lazily via a monotonic cursor only
	// when a subsequent direct handler attribute is encountered, keeping
	// spread-only elements and trailing spreads at 0 allocations while staying
	// strictly single-pass O(N).
	var firstNullish string
	var hasFirstNullish bool
	var seen map[string]struct{}
	var literalSpreadProps map[string]*ast.Node
	nextSpreadIdx := 0
	hasPendingSpread := false

	for i, attr := range attrs {
		switch attr.Kind {
		case ast.KindJsxSpreadAttribute:
			if resolveLiteralSpreads && spreadObjectLiteral(attr) != nil {
				if !hasPendingSpread {
					nextSpreadIdx = i
					hasPendingSpread = true
				}
			}
		case ast.KindJsxAttribute:
			canonical, ok := handlers.canonical(reactutil.GetJsxPropName(attr))
			if !ok {
				continue
			}
			if seen != nil {
				if _, dup := seen[canonical]; dup {
					continue
				}
			} else if hasFirstNullish && canonical == firstNullish {
				continue
			}
			if hasPendingSpread {
				for ; nextSpreadIdx < i; nextSpreadIdx++ {
					if attrs[nextSpreadIdx].Kind == ast.KindJsxSpreadAttribute {
						recordLiteralSpreadHandlers(attrs[nextSpreadIdx], handlers, hasFirstNullish, firstNullish, seen, &literalSpreadProps)
					}
				}
				hasPendingSpread = false
			}
			resolved := attr
			if spreadProp, inSpread := literalSpreadProps[canonical]; inSpread {
				resolved = spreadProp
			}
			if !PropValueIsNullish(resolved) {
				return true
			}
			if !hasFirstNullish {
				firstNullish = canonical
				hasFirstNullish = true
				if handlers.Len() == 1 {
					return false
				}
			} else {
				if seen == nil {
					seen = make(map[string]struct{}, 4)
					seen[firstNullish] = struct{}{}
				}
				seen[canonical] = struct{}{}
				if len(seen) == handlers.Len() {
					return false
				}
			}
		}
	}
	return false
}

func recordLiteralSpreadHandlers(
	attr *ast.Node,
	handlers *PropNameSet,
	hasFirstNullish bool,
	firstNullish string,
	seen map[string]struct{},
	literalSpreadProps *map[string]*ast.Node,
) {
	obj := spreadObjectLiteral(attr)
	if obj == nil || obj.Properties == nil {
		return
	}
	for _, prop := range obj.Properties.Nodes {
		propName, ok := spreadObjectLiteralPropName(prop)
		if !ok {
			continue
		}
		canonical, ok := handlers.canonical(propName)
		if !ok || canonical == "KEY" {
			continue
		}
		if seen != nil {
			if _, dup := seen[canonical]; dup {
				continue
			}
		} else if hasFirstNullish && canonical == firstNullish {
			continue
		}
		if *literalSpreadProps == nil {
			*literalSpreadProps = make(map[string]*ast.Node, 4)
		}
		if _, exists := (*literalSpreadProps)[canonical]; !exists {
			(*literalSpreadProps)[canonical] = prop
		}
	}
}
