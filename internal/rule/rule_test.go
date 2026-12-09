package rule

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

func TestNormalizeOptions(t *testing.T) {
	// nil → empty (non-nil) slice: native rules key on len==0 for their defaults
	// branch, and the eslint-plugin host serializes context.options to JSON and
	// needs [] not null.
	got := NormalizeOptions(nil)
	if got == nil || len(got) != 0 {
		t.Errorf("nil → empty non-nil slice, got %#v", got)
	}

	// eslint-format array → passthrough preserving elements.
	arr := NormalizeOptions([]interface{}{"a", "b"})
	if len(arr) != 2 || arr[0] != "a" || arr[1] != "b" {
		t.Errorf("array → passthrough, got %v", arr)
	}

	// empty array → len 0 so the defaults branch still fires.
	if e := NormalizeOptions([]interface{}{}); len(e) != 0 {
		t.Errorf("empty array → len 0, got %v", e)
	}

	// bare single option (config.rules unwrapped a single map) → wrapped
	// 1-element array, so optArray[0] yields the option object.
	single := NormalizeOptions(map[string]interface{}{"k": 1})
	if len(single) != 1 || !reflect.DeepEqual(single[0], map[string]interface{}{"k": 1}) {
		t.Errorf("single map → [map], got %v", single)
	}

	// bare single string option → wrapped (e.g. no-cond-assign "always").
	str := NormalizeOptions("always")
	if len(str) != 1 || str[0] != "always" {
		t.Errorf("single string → [string], got %v", str)
	}

	// A lone array-valued option (["error", ["a","b"]] → Options [["a","b"]])
	// must surface as context.options == [["a","b"]]: one element that is the
	// array itself, not the two strings flattened into the options list.
	nested := NormalizeOptions([]interface{}{[]interface{}{"a", "b"}})
	if len(nested) != 1 || !reflect.DeepEqual(nested[0], []interface{}{"a", "b"}) {
		t.Errorf("lone array option → [[a,b]], got %v", nested)
	}
}

func TestListenerPhaseEncodingDisjointAndBounded(t *testing.T) {
	seen := make(map[ast.Kind]string, ListenerPhaseCount*int(ast.KindCount))
	phases := []struct {
		name   string
		encode func(ast.Kind) ast.Kind
	}{
		{"enter", func(k ast.Kind) ast.Kind { return k }},
		{"exit", ListenerOnExit},
		{"allowPattern", ListenerOnAllowPattern},
		{"allowPatternExit", func(k ast.Kind) ast.Kind { return ListenerOnExit(ListenerOnAllowPattern(k)) }},
		{"notAllowPattern", ListenerOnNotAllowPattern},
		{"notAllowPatternExit", func(k ast.Kind) ast.Kind { return ListenerOnExit(ListenerOnNotAllowPattern(k)) }},
	}

	for _, phase := range phases {
		for kind := ast.Kind(0); kind < ast.KindCount; kind++ {
			encoded := phase.encode(kind)
			if encoded < 0 || int(encoded) >= ListenerSlotCount {
				t.Fatalf("%s(%v) = %d, outside [0, %d)", phase.name, kind, encoded, ListenerSlotCount)
			}
			if prev, exists := seen[encoded]; exists {
				t.Fatalf("%s(%v) = %d collides with %s", phase.name, kind, encoded, prev)
			}
			seen[encoded] = phase.name
		}
	}
}
