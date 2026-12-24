package reactutil

import (
	"slices"
	"sync"
	"testing"
)

func TestSharedImmutableDefaultsAndConcurrency(t *testing.T) {
	t.Parallel()

	// DefaultComponentWrappers returns a 3-index clipped slice for default pragma.
	w1 := DefaultComponentWrappers("")
	w2 := DefaultComponentWrappers(DefaultReactPragma)
	if len(w1) != 4 || cap(w1) != len(w1) {
		t.Fatalf("DefaultComponentWrappers(\"\") len=%d cap=%d, want len==cap==4", len(w1), cap(w1))
	}
	if &w1[0] != &w2[0] {
		t.Fatal("expected DefaultComponentWrappers to share backing array for default pragma")
	}
	// Appending to the returned slice must not mutate the shared default array.
	extended := append(w1, ComponentWrapperEntry{Property: "custom", IsUserConfigured: true})
	if len(extended) != 5 || &extended[0] == &w1[0] {
		t.Fatal("append to DefaultComponentWrappers must allocate a new backing array")
	}
	if got := DefaultComponentWrappers(""); len(got) != 4 || got[0].Object != DefaultReactPragma {
		t.Fatalf("DefaultComponentWrappers mutated: %#v", got)
	}

	// DefaultLinkComponents / DefaultFormComponents have clipped slices and are
	// never mutated by ReadComponentsFromSettings.
	linkDef := DefaultLinkComponents()
	if len(linkDef["a"]) != 1 || cap(linkDef["a"]) != 1 || linkDef["a"][0] != "href" {
		t.Fatalf("unexpected DefaultLinkComponents: %#v (cap=%d)", linkDef, cap(linkDef["a"]))
	}
	formDef := DefaultFormComponents()
	if len(formDef["form"]) != 1 || cap(formDef["form"]) != 1 || formDef["form"][0] != "action" {
		t.Fatalf("unexpected DefaultFormComponents: %#v (cap=%d)", formDef, cap(formDef["form"]))
	}

	// Concurrent reads + settings customization must be race-free and leave
	// shared defaults untouched.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				_ = ReadComponentsFromSettings(nil, "linkComponents", "linkAttribute", "href", DefaultLinkComponents())
				_ = ReadComponentsFromSettings(map[string]interface{}{}, "formComponents", "formAttribute", "action", DefaultFormComponents())
				customLinks := ReadComponentsFromSettings(map[string]interface{}{
					"linkComponents": []interface{}{
						map[string]interface{}{"name": "a", "linkAttribute": "to"},
						"Link",
					},
				}, "linkComponents", "linkAttribute", "href", DefaultLinkComponents())
				if !slices.Equal(customLinks["a"], []string{"to"}) || !slices.Equal(customLinks["Link"], []string{"href"}) {
					t.Errorf("unexpected customLinks: %#v", customLinks)
					return
				}
				customWrappers := GetComponentWrapperFunctions(map[string]interface{}{
					"componentWrapperFunctions": []interface{}{
						"observer",
						map[string]interface{}{"property": "wrap", "object": "<pragma>"},
					},
				}, "")
				if len(customWrappers) != 6 || customWrappers[5].Object != DefaultReactPragma {
					t.Errorf("unexpected customWrappers: %#v", customWrappers)
					return
				}
				_ = GetComponentWrapperFunctions(nil, DefaultReactPragma)
			}
		}()
	}
	wg.Wait()

	if got := DefaultLinkComponents(); len(got) != 1 || !slices.Equal(got["a"], []string{"href"}) {
		t.Fatalf("DefaultLinkComponents mutated after concurrent access: %#v", got)
	}
	if got := DefaultFormComponents(); len(got) != 1 || !slices.Equal(got["form"], []string{"action"}) {
		t.Fatalf("DefaultFormComponents mutated after concurrent access: %#v", got)
	}
	if got := DefaultComponentWrappers(DefaultReactPragma); len(got) != 4 || got[0].Property != "memo" {
		t.Fatalf("DefaultComponentWrappers mutated after concurrent access: %#v", got)
	}
}
