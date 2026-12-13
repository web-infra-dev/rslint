package naming_convention

import "testing"

func TestNamingConventionOptionsSliceCacheZeroAlloc(t *testing.T) {
	opts := []any{
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase"},
			"custom": map[string]any{
				"regex": "^(?!legacy_).*$",
				"match": true,
			},
		},
	}

	first := getParsedNamingOptions(opts)
	second := getParsedNamingOptions(opts)
	if first == nil || first != second {
		t.Fatal("same immutable option slice should reuse parsedNamingOptions")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if getParsedNamingOptions(opts) != first {
			t.Fatal("expected cached parsedNamingOptions")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 B / 0 allocs on warm naming-convention option lookup, got %v", allocs)
	}
}

func BenchmarkNamingConventionOptionsReuse(b *testing.B) {
	opts := []any{
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase"},
			"filter": map[string]any{
				"regex": "^[a-zA-Z0-9]+$",
				"match": true,
			},
			"custom": map[string]any{
				"regex": "^(?!deprecated).*$",
				"match": true,
			},
		},
	}
	_ = getParsedNamingOptions(opts)

	b.Run("one", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if getParsedNamingOptions(opts) == nil {
				b.Fatal("nil options")
			}
		}
	})

	b.Run("parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if getParsedNamingOptions(opts) == nil {
					b.Fatal("nil options")
				}
			}
		})
	})
}
