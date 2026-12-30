package utils

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func TestVisitReferenceChildrenPrunesNonReferencesAndPreservesReferences(t *testing.T) {
	t.Parallel()

	code := `
import { importedKey as importedLocal } from "mod";
/** @param {JSDocParamType} jsdocParam */
function demo(param: Ns.SubType.LeafType) {
	;
	debugger;
	loop: while (cond) {
		if (stop) break loop;
		continue loop;
	}
	const obj = {
		plainKey: initVal,
		[compKey]: compVal,
		shorthand,
		nested: recv.propName.deepProp,
	};
	({ destructShort = defaultVal } = src);
	const el = <Comp attrName={attrVal} bareAttr="lit">text</Comp>;
	return [obj, el, param];
}
`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath("/ref_children.tsx"),
		PathKey:  tspath.PathKey("/ref_children.tsx"),
	}, code, core.ScriptKindTSX)

	var visited []string
	var walk func(*ast.Node) bool
	walk = func(n *ast.Node) bool {
		if n == nil {
			t.Fatal("VisitReferenceChildren passed nil child to callback")
		}
		if n.Kind == ast.KindIdentifier {
			visited = append(visited, n.AsIdentifier().Text)
			return false
		}
		return VisitReferenceChildren(n, walk)
	}
	walk(sf.AsNode())

	// Every reference-position identifier in the file must be visited.
	wantPresent := []string{
		"Ns", "cond", "stop", "initVal", "compKey", "compVal",
		"shorthand", "recv", "destructShort", "defaultVal", "src",
		"Comp", "attrVal", "obj", "el", "param",
	}
	for _, name := range wantPresent {
		if !slices.Contains(visited, name) {
			t.Errorf("missing expected reference identifier %q in visited=%v", name, visited)
		}
	}

	// Non-reference subtrees pruned by VisitReferenceChildren must NOT be visited.
	wantPruned := []string{
		"importedKey", "importedLocal",
		"JSDocParamType", "jsdocParam",
		"SubType", "LeafType",
		"plainKey", "propName", "deepProp",
		"attrName", "bareAttr",
	}
	for _, name := range wantPruned {
		if slices.Contains(visited, name) {
			t.Errorf("pruned non-reference identifier %q should not be visited; visited=%v", name, visited)
		}
	}

	// Label in break/continue must be pruned (only the label declaration on LabeledStatement remains).
	loopCount := 0
	for _, name := range visited {
		if name == "loop" {
			loopCount++
		}
	}
	if loopCount != 1 {
		t.Errorf("label 'loop' visited %d times, want 1 (only declaration, not break/continue)", loopCount)
	}

	// Every reference identifier discovered by a full walk must also be visited by VisitReferenceChildren.
	var fullRefs []string
	VisitDescendants(sf.AsNode(), func(n *ast.Node) bool {
		if n.Kind == ast.KindJSDoc || n.Flags&ast.NodeFlagsJSDoc != 0 {
			return false
		}
		if n.Kind == ast.KindIdentifier && !IsNonReferenceIdentifier(n) {
			fullRefs = append(fullRefs, n.AsIdentifier().Text)
		}
		return true
	})
	var prunedRefs []string
	var collectPrunedRefs func(*ast.Node) bool
	collectPrunedRefs = func(n *ast.Node) bool {
		if n.Kind == ast.KindIdentifier {
			if !IsNonReferenceIdentifier(n) {
				prunedRefs = append(prunedRefs, n.AsIdentifier().Text)
			}
			return false
		}
		return VisitReferenceChildren(n, collectPrunedRefs)
	}
	collectPrunedRefs(sf.AsNode())
	if !slices.Equal(prunedRefs, fullRefs) {
		t.Fatalf("pruned reference identifiers = %v, want %v", prunedRefs, fullRefs)
	}
}

func TestVisitReferenceChildrenJSDocCastAndTSJSDocType(t *testing.T) {
	t.Parallel()

	jsFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath("/cast.js"),
		PathKey:  tspath.PathKey("/cast.js"),
	}, `const x = /** @type {CastType} */ (runtimeVal);`, core.ScriptKindJS)

	var jsVisited []string
	var walkJS func(*ast.Node) bool
	walkJS = func(n *ast.Node) bool {
		if n.Kind == ast.KindIdentifier {
			jsVisited = append(jsVisited, n.AsIdentifier().Text)
			return false
		}
		return VisitReferenceChildren(n, walkJS)
	}
	walkJS(jsFile.AsNode())
	if !slices.Contains(jsVisited, "runtimeVal") {
		t.Fatalf("expected runtimeVal in JS JSDoc cast, got %v", jsVisited)
	}
	if slices.Contains(jsVisited, "CastType") {
		t.Fatalf("expected JSDoc CastType to be pruned in JS cast, got %v", jsVisited)
	}

	// Source-authored TS JSDoc-style nullable type (`?Foo`) is not inside a
	// JSDoc comment (NodeFlagsJSDoc == 0) and must keep visiting `Foo`.
	tsFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath("/nullable.ts"),
		PathKey:  tspath.PathKey("/nullable.ts"),
	}, `type Alias = ?SourceNullableType;`, core.ScriptKindTS)

	var tsVisited []string
	var walkTS func(*ast.Node) bool
	walkTS = func(n *ast.Node) bool {
		if n.Kind == ast.KindIdentifier {
			tsVisited = append(tsVisited, n.AsIdentifier().Text)
			return false
		}
		return VisitReferenceChildren(n, walkTS)
	}
	walkTS(tsFile.AsNode())
	if !slices.Contains(tsVisited, "SourceNullableType") {
		t.Fatalf("expected SourceNullableType in TS ?T syntax, got %v", tsVisited)
	}
}

func TestVisitReferenceChildrenEarlyStopAndNilSafety(t *testing.T) {
	t.Parallel()

	if VisitReferenceChildren(nil, func(*ast.Node) bool {
		t.Fatal("visit called for nil node")
		return false
	}) {
		t.Fatal("VisitReferenceChildren(nil) = true, want false")
	}

	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath("/stop.ts"),
		PathKey:  tspath.PathKey("/stop.ts"),
	}, `const o = { [stopHere]: neverVisited, other: alsoSkipped };`, core.ScriptKindTS)

	var seen []string
	var walk func(*ast.Node) bool
	walk = func(n *ast.Node) bool {
		if n.Kind == ast.KindIdentifier {
			text := n.AsIdentifier().Text
			seen = append(seen, text)
			return text == "stopHere"
		}
		return VisitReferenceChildren(n, walk)
	}
	if !walk(sf.AsNode()) {
		t.Fatal("expected walk to return true on early stop")
	}
	if slices.Contains(seen, "neverVisited") || slices.Contains(seen, "alsoSkipped") {
		t.Fatalf("walk did not stop early at stopHere: seen=%v", seen)
	}
}
