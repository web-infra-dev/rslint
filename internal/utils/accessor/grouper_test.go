package accessor

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func parseClassMembers(t *testing.T, code string) (*ast.SourceFile, []*ast.Node) {
	t.Helper()
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath("/class.ts"),
		PathKey:  tspath.PathKey("/class.ts"),
	}, code, core.ScriptKindTS)
	if sf.Statements == nil || len(sf.Statements.Nodes) == 0 {
		t.Fatal("expected class declaration statement")
	}
	return sf, sf.Statements.Nodes[0].Members()
}

func TestGrouperLinearAndStaticSeparation(t *testing.T) {
	t.Parallel()

	sf, members := parseClassMembers(t, `
class C {
	get a() { return 1; }
	static get a() { return 2; }
	set a(v) {}
	get #p() { return 3; }
	set #p(v) {}
	static set a(v) {}
}
`)

	type counts struct {
		label   string
		getters int
		setters int
	}
	var grouper Grouper[counts]
	for _, m := range members {
		if m.Kind != ast.KindGetAccessor && m.Kind != ast.KindSetAccessor {
			continue
		}
		isStatic := ast.IsStatic(m)
		g := grouper.Group(sf, MakeKey(m), isStatic)
		if g.label == "" {
			if isStatic {
				g.label = "static:" + m.Name().Text()
			} else {
				g.label = m.Name().Text()
			}
		}
		if m.Kind == ast.KindGetAccessor {
			g.getters++
		} else {
			g.setters++
		}
	}

	if grouper.staticIndex != nil {
		t.Fatal("expected < 4 groups to stay in linear mode without allocating staticIndex")
	}
	if grouper.Len() != 3 {
		t.Fatalf("Len() = %d, want 3", grouper.Len())
	}

	var labels []string
	grouper.ForEach(func(c *counts) {
		labels = append(labels, c.label)
		if c.getters != 1 || c.setters != 1 {
			t.Errorf("group %q = (%d getters, %d setters), want (1, 1)", c.label, c.getters, c.setters)
		}
	})
	wantOrder := []string{"a", "static:a", "#p"}
	if !slices.Equal(labels, wantOrder) {
		t.Fatalf("group order = %v, want %v", labels, wantOrder)
	}
}

func TestGrouperMapPromotionAndDynamicKeys(t *testing.T) {
	t.Parallel()

	sf, members := parseClassMembers(t, `
class C {
	get a() { return 1; }
	get [x + y]() { return 2; }
	get b() { return 3; }
	get c() { return 4; }
	get d() { return 5; }
	set a(v) {}
	set [(x + y)](v) {}
	get [x - y]() { return 6; }
	set d(v) {}
	get #priv() { return 7; }
	set #priv(v) {}
}
`)

	type bucket struct {
		getters int
		setters int
	}
	var grouper Grouper[bucket]
	for _, m := range members {
		if m.Kind != ast.KindGetAccessor && m.Kind != ast.KindSetAccessor {
			continue
		}
		b := grouper.Group(sf, MakeKey(m), ast.IsStatic(m))
		if m.Kind == ast.KindGetAccessor {
			b.getters++
		} else {
			b.setters++
		}
	}

	if grouper.staticIndex == nil {
		t.Fatal("expected >= 4 groups to promote static keys to map index")
	}
	// Groups in first-seen order: a, [x+y], b, c, d, [x-y], #priv
	want := []bucket{
		{getters: 1, setters: 1}, // a
		{getters: 1, setters: 1}, // [x + y] matched [(x + y)]
		{getters: 1, setters: 0}, // b
		{getters: 1, setters: 0}, // c
		{getters: 1, setters: 1}, // d
		{getters: 1, setters: 0}, // [x - y]
		{getters: 1, setters: 1}, // #priv
	}
	var got []bucket
	grouper.ForEach(func(b *bucket) {
		got = append(got, *b)
	})
	if !slices.Equal(got, want) {
		t.Fatalf("groups = %+v, want %+v", got, want)
	}
}

func TestGrouperEmpty(t *testing.T) {
	t.Parallel()

	var grouper Grouper[int]
	if grouper.Len() != 0 {
		t.Fatalf("Len() = %d, want 0", grouper.Len())
	}
	grouper.ForEach(func(*int) {
		t.Fatal("ForEach invoked callback on empty grouper")
	})
}
