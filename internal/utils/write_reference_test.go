package utils

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func TestIsWriteReferenceThroughSatisfiesExpression(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/write-reference.ts",
		PathKey:  "/write-reference.ts",
	}, `(callback satisfies (() => void)) = replacement;`, core.ScriptKindTS)

	var callback *ast.Node
	sourceFile.AsNode().ForEachChild(func(node *ast.Node) bool {
		var visit func(*ast.Node) bool
		visit = func(current *ast.Node) bool {
			if current.Kind == ast.KindIdentifier && current.Text() == "callback" {
				callback = current
				return true
			}
			return current.ForEachChild(visit)
		}
		return visit(node)
	})
	if callback == nil {
		t.Fatal("callback identifier not found")
	}
	if !IsWriteReference(callback) {
		t.Fatal("satisfies-wrapped assignment target was not classified as a write")
	}
}

func TestIsInDestructuringAssignmentWithJSDocCasts(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		wantKind ast.Kind
		want     bool
	}{
		{
			name:     "JSDoc type cast wrapping array destructuring target",
			code:     `(/** @type {any} */ ([target]) = [1]);`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     true,
		},
		{
			name:     "nested array destructuring element wrapped in JSDoc cast",
			code:     `[[/** @type {string} */ (target)]] = rows;`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     true,
		},
		{
			name:     "array inside object destructuring property",
			code:     `({ k: [/** @type {string} */ (target)] } = obj);`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     true,
		},
		{
			name:     "JSDoc satisfies cast wrapping nested array inside default value",
			code:     `([x = /** @satisfies {any} */ ([target])] = arr);`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     false,
		},
		{
			name:     "array argument inside call expression within destructuring target (JSDoc cast)",
			code:     `[lookup([/** @type {string} */ (target)]).value] = rows;`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     false,
		},
		{
			name:     "array argument inside call expression within destructuring target",
			code:     `[lookup([target]).value] = rows;`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     false,
		},
		{
			name:     "array inside element access index within destructuring target",
			code:     `[obj[[target]]] = rows;`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     false,
		},
		{
			name:     "object argument inside call expression within destructuring target",
			code:     `[lookup({ a: target, ...rest }).value] = rows;`,
			wantKind: ast.KindObjectLiteralExpression,
			want:     false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/case.js",
				PathKey:  "/case.js",
			}, test.code, core.ScriptKindJS)

			var container *ast.Node
			VisitDescendants(sourceFile.AsNode(), func(node *ast.Node) bool {
				if node.Kind == ast.KindIdentifier && node.Text() == "target" {
					for p := ESTreeParent(node); p != nil; p = p.Parent {
						if p.Kind == test.wantKind {
							container = p
							break
						}
					}
					return false
				}
				return true
			})
			if container == nil || container.Kind != test.wantKind {
				t.Fatalf("expected %v ancestor for target, got %v", test.wantKind, container)
			}
			if got := IsInDestructuringAssignment(container); got != test.want {
				t.Fatalf("IsInDestructuringAssignment() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestReferenceIndexShorthandDestructuringNoDuplicates(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/case.js",
		PathKey:  "/case.js",
	}, `({ target } = obj); ({ target = fallback } = obj); target();`, core.ScriptKindJS)

	index := NewReferenceIndex(sourceFile, nil)
	var seen []*ast.Node
	index.ForEachReferenceByName("target", nil, func(node *ast.Node) bool {
		seen = append(seen, node)
		return false
	})
	if len(seen) != 3 {
		t.Fatalf("ForEachReferenceByName(\"target\") yielded %d nodes, want 3 (no duplicates)", len(seen))
	}
	if seen[0] == seen[1] || seen[1] == seen[2] || seen[0] == seen[2] {
		t.Fatalf("ForEachReferenceByName(\"target\") returned duplicate AST nodes: %v", seen)
	}
	if seen[0].Pos() >= seen[1].Pos() || seen[1].Pos() >= seen[2].Pos() {
		t.Fatalf("ForEachReferenceByName(\"target\") yielded out-of-order nodes")
	}

	// Decorated/modified shorthand property in destructuring assignment must
	// still visit modifier references before the property name without duplicating.
	decoratedFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/decorated.ts",
		PathKey:  "/decorated.ts",
	}, `({ export @target target } = obj);`, core.ScriptKindTS)
	decIndex := NewReferenceIndex(decoratedFile, nil)
	var decSeen []*ast.Node
	decIndex.ForEachReferenceByName("target", nil, func(node *ast.Node) bool {
		decSeen = append(decSeen, node)
		return false
	})
	if len(decSeen) != 2 {
		t.Fatalf("ForEachReferenceByName(\"target\") on decorated shorthand yielded %d nodes, want 2", len(decSeen))
	}
	if decSeen[0] == decSeen[1] || decSeen[0].Pos() >= decSeen[1].Pos() {
		t.Fatalf("ForEachReferenceByName(\"target\") on decorated shorthand was duplicated or out of order: %v", decSeen)
	}
}

func TestIsInAssignmentPattern(t *testing.T) {
	if IsInAssignmentPattern(nil) {
		t.Fatal("IsInAssignmentPattern(nil) = true, want false")
	}

	type expectation struct {
		ident string
		want  bool
	}
	tests := []struct {
		name       string
		fileName   string
		scriptKind core.ScriptKind
		code       string
		checks     []expectation
	}{
		{
			name:       "plain assignment and compound assignment",
			fileName:   "/plain.ts",
			scriptKind: core.ScriptKindTS,
			code: `
lhsTarget = rhsValue;
compoundTarget += compoundRhs;
(a + b) = nonLhsRhs;
`,
			checks: []expectation{
				{"lhsTarget", true},
				{"rhsValue", false},
				{"compoundTarget", false},
				{"compoundRhs", false},
				{"a", false},
				{"b", false},
				{"nonLhsRhs", false},
			},
		},
		{
			name:       "destructured object keys, values, shorthand defaults, and spreads",
			fileName:   "/destructure.ts",
			scriptKind: core.ScriptKindTS,
			code: `
({
  plainKey: plainVal,
  [computedKey]: computedVal,
  shortTarget,
  shortWithDefault = defaultExpr,
  nested: [{ innerTarget } = { fallbackKey: fallbackVal }, ...arrRest],
  ...objRest
} = sourceObj);
const exprObj = { exprKey: exprVal, ...exprSpread };
const exprArr = [...exprArrSpread];
fn(...callSpread);
`,
			checks: []expectation{
				{"plainKey", false},
				{"plainVal", true},
				{"computedKey", false},
				{"computedVal", true},
				{"shortTarget", true},
				{"shortWithDefault", true},
				{"defaultExpr", false},
				{"nested", false},
				{"innerTarget", true},
				{"fallbackKey", false},
				{"fallbackVal", false},
				{"arrRest", true},
				{"objRest", true},
				{"sourceObj", false},
				{"exprKey", false},
				{"exprVal", false},
				{"exprSpread", false},
				{"exprArrSpread", false},
				{"callSpread", false},
			},
		},
		{
			name:       "parenthesized and TypeScript assertion wrappers preserve pattern on expression only",
			fileName:   "/wrappers.ts",
			scriptKind: core.ScriptKindTS,
			code: `
(({ parenTarget }) = src1);
({ nonNullTarget }! = src2);
[{ asTarget } as AsType] = src3;
[{ satTarget } satisfies SatType] = src4;
[<AssertionType>{ taTarget }] = src5;
({ k: (({ deepTarget } as DeepType)!) } = src6);
[({ defTarget } as DefType) = { defFallback: 1 }] = src7;
`,
			checks: []expectation{
				{"parenTarget", true},
				{"nonNullTarget", true},
				{"asTarget", true},
				{"AsType", false},
				{"satTarget", true},
				{"SatType", false},
				{"AssertionType", false},
				{"taTarget", true},
				{"deepTarget", true},
				{"DeepType", false},
				{"defTarget", true},
				{"DefType", false},
				{"defFallback", false},
			},
		},
		{
			name:       "for-in and for-of initializers vs declarations",
			fileName:   "/loops.ts",
			scriptKind: core.ScriptKindTS,
			code: `
for ([...forOfArr] of forOfSrc) {}
for ({ forOfKey: forOfVal, [forOfCompKey]: forOfCompVal } of forOfSrc2) {}
for (forInIdent in forInSrc) {}
for (({ forInParen }) in forInSrc2) {}
for (const { declProp } of declSrc) {}
for (let [declElem] in declSrc2) {}
`,
			checks: []expectation{
				{"forOfArr", true},
				{"forOfSrc", false},
				{"forOfKey", false},
				{"forOfVal", true},
				{"forOfCompKey", false},
				{"forOfCompVal", true},
				{"forInIdent", true},
				{"forInSrc", false},
				{"forInParen", true},
				{"declProp", false},
				{"declSrc", false},
				{"declElem", false},
			},
		},
		{
			name:       "wrapped member expressions drop back out of pattern context",
			fileName:   "/member.ts",
			scriptKind: core.ScriptKindTS,
			code: `
for ((obj[{ loopKey: loopVal }]) of loopSrc) {}
({ a: obj[({ propKey: propVal })] } = propSrc);
((obj[{ assignKey: assignVal }])! = assignSrc);
`,
			checks: []expectation{
				{"obj", false},
				{"loopKey", false},
				{"loopVal", false},
				{"propKey", false},
				{"propVal", false},
				{"assignKey", false},
				{"assignVal", false},
			},
		},
		{
			name:       "JS JSDoc type and satisfies cast wrappers",
			fileName:   "/jsdoc.js",
			scriptKind: core.ScriptKindJS,
			code: `
(/** @type {any} */ ({ jsdocAssign }) = src1);
for (/** @type {any} */ ({ jsdocLoop }) of src2) {}
({ jsdocDefault = /** @satisfies {any} */ ({ jsdocFallback: 1 }) } = src3);
`,
			checks: []expectation{
				{"jsdocAssign", true},
				{"jsdocLoop", true},
				{"jsdocDefault", true},
				{"jsdocFallback", false},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePath(tc.fileName),
				PathKey:  tspath.PathKey(tc.fileName),
			}, tc.code, tc.scriptKind)

			found := make(map[string]*ast.Node, len(tc.checks))
			VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
				if node.Kind == ast.KindIdentifier {
					text := node.AsIdentifier().Text
					if _, exists := found[text]; !exists {
						found[text] = node
					}
				}
				return true
			})

			for _, check := range tc.checks {
				node := found[check.ident]
				if node == nil {
					t.Fatalf("identifier %q not found in AST", check.ident)
				}
				if got := IsInAssignmentPattern(node); got != check.want {
					t.Errorf("IsInAssignmentPattern(%s) = %v, want %v", check.ident, got, check.want)
				}
			}
		})
	}

	// Verify container/property/spread nodes directly as well.
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/containers.ts",
		PathKey:  "/containers.ts",
	}, `
({ a: x, ...restObj } = src1);
const exprObj = { a: x, ...spreadObj };
[y, ...restArr] = src2;
const exprArr = [y, ...spreadArr];
({ [({ keyObj: 1 })]: val } = src3);
for (const x of [loopExprArr]) {}
`, core.ScriptKindTS)

	var (
		objInPattern, objNotPattern       int
		arrInPattern, arrNotPattern       int
		propInPattern, propNotPattern     int
		spreadArrInPat, spreadArrNotPat   int
		spreadObjInPat, spreadObjNotPat   int
		varDeclListInPat                  int
	)
	VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
		inPat := IsInAssignmentPattern(node)
		switch node.Kind {
		case ast.KindObjectLiteralExpression:
			if inPat {
				objInPattern++
			} else {
				objNotPattern++
			}
		case ast.KindArrayLiteralExpression:
			if inPat {
				arrInPattern++
			} else {
				arrNotPattern++
			}
		case ast.KindPropertyAssignment:
			if inPat {
				propInPattern++
			} else {
				propNotPattern++
			}
		case ast.KindSpreadElement:
			if inPat {
				spreadArrInPat++
			} else {
				spreadArrNotPat++
			}
		case ast.KindSpreadAssignment:
			if inPat {
				spreadObjInPat++
			} else {
				spreadObjNotPat++
			}
		case ast.KindVariableDeclarationList:
			if inPat {
				varDeclListInPat++
			}
		}
		return true
	})

	if objInPattern != 2 || objNotPattern != 2 {
		t.Errorf("ObjectLiteralExpression = (%d in, %d out), want (2, 2)", objInPattern, objNotPattern)
	}
	if arrInPattern != 1 || arrNotPattern != 2 {
		t.Errorf("ArrayLiteralExpression = (%d in, %d out), want (1, 2)", arrInPattern, arrNotPattern)
	}
	if propInPattern != 2 || propNotPattern != 2 {
		t.Errorf("PropertyAssignment = (%d in, %d out), want (2, 2)", propInPattern, propNotPattern)
	}
	if spreadArrInPat != 1 || spreadArrNotPat != 1 {
		t.Errorf("SpreadElement = (%d in, %d out), want (1, 1)", spreadArrInPat, spreadArrNotPat)
	}
	if spreadObjInPat != 1 || spreadObjNotPat != 1 {
		t.Errorf("SpreadAssignment = (%d in, %d out), want (1, 1)", spreadObjInPat, spreadObjNotPat)
	}
	if varDeclListInPat != 0 {
		t.Errorf("VariableDeclarationList in pattern = %d, want 0", varDeclListInPat)
	}
}

func TestAssignmentPatternCache(t *testing.T) {
	// Shallow expressions must not allocate a memo map.
	shallow := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/shallow.ts",
		PathKey:  "/shallow.ts",
	}, `
const o = { a: 1 };
const p = { a: a };
({ a } = src);
const arr = [...xs];
`, core.ScriptKindTS)
	var shallowCache AssignmentPatternCache
	VisitDescendants(shallow.AsNode(), func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindObjectLiteralExpression, ast.KindPropertyAssignment, ast.KindSpreadElement:
			got := shallowCache.IsInAssignmentPattern(node)
			want := IsInAssignmentPattern(node)
			if got != want {
				t.Errorf("shallow cache mismatch on %v: got %v, want %v", node.Kind, got, want)
			}
		}
		return true
	})
	if shallowCache.memo != nil {
		t.Fatalf("expected shallow expressions to leave cache memo nil, got %d entries", len(shallowCache.memo))
	}

	// Build deeply nested destructuring targets, ordinary object literals,
	// computed keys, and default values to verify O(N) memoization parity.
	const depth = 200
	var deepDestructure strings.Builder
	deepDestructure.WriteString("for (")
	for range depth {
		deepDestructure.WriteString("{ child: ")
	}
	deepDestructure.WriteString("{ target: target, [computedKey]: computedVal, defProp = { fallback: 1 } }")
	for range depth {
		deepDestructure.WriteString(" }")
	}
	deepDestructure.WriteString(" of entries) {}\n")

	var deepOrdinary strings.Builder
	deepOrdinary.WriteString("const nested = ")
	for range depth {
		deepOrdinary.WriteString("{ x: x, child: ")
	}
	deepOrdinary.WriteString("{ x: x }")
	for range depth {
		deepOrdinary.WriteString(" }")
	}
	deepOrdinary.WriteString(";\n")

	mixed := deepDestructure.String() + deepOrdinary.String() + `
({
  [({ k: { m: 1 } })]: target1,
  a: { b: [{ c } = { d: { e: 1 } }, ...rest] },
  s = { f: { g: 2 } },
} = src);
`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/deep.ts",
		PathKey:  "/deep.ts",
	}, mixed, core.ScriptKindTS)

	var allNodes []*ast.Node
	VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
		allNodes = append(allNodes, node)
		return true
	})

	// Verify exact parity in pre-order (outermost first) and reverse order (innermost first).
	var preCache AssignmentPatternCache
	for _, node := range allNodes {
		if got, want := preCache.IsInAssignmentPattern(node), IsInAssignmentPattern(node); got != want {
			t.Fatalf("pre-order cache mismatch on %v at pos %d: got %v, want %v", node.Kind, node.Pos(), got, want)
		}
	}
	var revCache AssignmentPatternCache
	for i := len(allNodes) - 1; i >= 0; i-- {
		node := allNodes[i]
		if got, want := revCache.IsInAssignmentPattern(node), IsInAssignmentPattern(node); got != want {
			t.Fatalf("reverse-order cache mismatch on %v at pos %d: got %v, want %v", node.Kind, node.Pos(), got, want)
		}
	}
}
