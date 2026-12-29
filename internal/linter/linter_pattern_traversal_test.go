package linter

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func runPatternTraversalTest(t *testing.T, source string, listeners rule.RuleListeners) {
	t.Helper()
	runPatternTraversalTestForFile(t, "input.ts", "{}", source, listeners)
}

func runPatternTraversalTestForFile(t *testing.T, fileName, compilerOptions, source string, listeners rule.RuleListeners) {
	t.Helper()

	program, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{fileName: source}, compilerOptions)
	programs := wrapTestPrograms(program)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		SingleThreaded:   true,
		TargetsByProgram: [][]string{{paths[fileName]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     "pattern-traversal",
				Severity: rule.SeverityWarning,
				Run: func(rule.RuleContext) rule.RuleListeners {
					return listeners
				},
			}}
		},
	})
	_, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
	})
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
}

func TestPatternTraversalVisitsComputedAssignmentKeyAsExpression(t *testing.T) {
	var events []string
	recordIdentifier := func(suffix string) func(*ast.Node) {
		return func(node *ast.Node) {
			events = append(events, "identifier:"+node.AsIdentifier().Text+suffix)
		}
	}

	runPatternTraversalTest(t, `({ [key()]: target } = source);`, rule.RuleListeners{
		ast.KindComputedPropertyName: func(*ast.Node) {
			events = append(events, "computed:enter")
		},
		rule.ListenerOnAllowPattern(ast.KindComputedPropertyName): func(*ast.Node) {
			events = append(events, "computed:pattern-enter")
		},
		rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindComputedPropertyName)): func(*ast.Node) {
			events = append(events, "computed:pattern-exit")
		},
		rule.ListenerOnExit(ast.KindComputedPropertyName): func(*ast.Node) {
			events = append(events, "computed:exit")
		},
		ast.KindCallExpression: func(*ast.Node) {
			events = append(events, "call:enter")
		},
		rule.ListenerOnAllowPattern(ast.KindCallExpression): func(*ast.Node) {
			events = append(events, "call:pattern-enter")
		},
		rule.ListenerOnExit(ast.KindCallExpression): func(*ast.Node) {
			events = append(events, "call:exit")
		},
		ast.KindIdentifier: recordIdentifier(":enter"),
		rule.ListenerOnAllowPattern(ast.KindIdentifier):                      recordIdentifier(":pattern-enter"),
		rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindIdentifier)): recordIdentifier(":pattern-exit"),
		rule.ListenerOnExit(ast.KindIdentifier):                              recordIdentifier(":exit"),
	})

	want := []string{
		"computed:enter",
		"call:enter",
		"identifier:key:enter",
		"identifier:key:exit",
		"call:exit",
		"computed:exit",
		"identifier:target:enter",
		"identifier:target:pattern-enter",
		"identifier:target:pattern-exit",
		"identifier:target:exit",
		"identifier:source:enter",
		"identifier:source:exit",
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("listener events = %#v, want %#v", events, want)
	}
}

func TestPatternTraversalVisitsPlainAssignmentKeyAsExpression(t *testing.T) {
	var events []string
	recordIdentifier := func(suffix string) func(*ast.Node) {
		return func(node *ast.Node) {
			events = append(events, "identifier:"+node.AsIdentifier().Text+suffix)
		}
	}

	runPatternTraversalTest(t, `({ key: target } = source);`, rule.RuleListeners{
		ast.KindIdentifier: recordIdentifier(":enter"),
		rule.ListenerOnAllowPattern(ast.KindIdentifier):                      recordIdentifier(":pattern-enter"),
		rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindIdentifier)): recordIdentifier(":pattern-exit"),
		rule.ListenerOnExit(ast.KindIdentifier):                              recordIdentifier(":exit"),
	})

	want := []string{
		"identifier:key:enter",
		"identifier:key:exit",
		"identifier:target:enter",
		"identifier:target:pattern-enter",
		"identifier:target:pattern-exit",
		"identifier:target:exit",
		"identifier:source:enter",
		"identifier:source:exit",
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("listener events = %#v, want %#v", events, want)
	}
}

func TestPatternTraversalVisitsLiteralAssignmentKeys(t *testing.T) {
	strings := 0
	numbers := 0

	runPatternTraversalTest(t, `({ "stringKey": first, 2: second } = source);`, rule.RuleListeners{
		ast.KindStringLiteral:  func(*ast.Node) { strings++ },
		ast.KindNumericLiteral: func(*ast.Node) { numbers++ },
	})

	if strings != 1 || numbers != 1 {
		t.Fatalf("literal key visits = (%d string, %d numeric), want (1, 1)", strings, numbers)
	}
}

func TestPatternTraversalVisitsNestedComputedAssignmentKeysOnce(t *testing.T) {
	ordinary := make(map[string]int)
	patterns := make(map[string]int)
	computed := 0
	computedPatterns := 0

	runPatternTraversalTest(t, `({
  [outerKey]: { [innerKey]: nestedTarget },
  [consume((({ [recursiveKey]: recursiveTarget } = recursiveSource)))]: target,
} = source);`, rule.RuleListeners{
		ast.KindComputedPropertyName: func(*ast.Node) {
			computed++
		},
		rule.ListenerOnAllowPattern(ast.KindComputedPropertyName): func(*ast.Node) {
			computedPatterns++
		},
		ast.KindIdentifier: func(node *ast.Node) {
			ordinary[node.AsIdentifier().Text]++
		},
		rule.ListenerOnAllowPattern(ast.KindIdentifier): func(node *ast.Node) {
			patterns[node.AsIdentifier().Text]++
		},
	})

	wantOrdinary := map[string]int{
		"outerKey":        1,
		"innerKey":        1,
		"nestedTarget":    1,
		"consume":         1,
		"recursiveKey":    1,
		"recursiveTarget": 1,
		"recursiveSource": 1,
		"target":          1,
		"source":          1,
	}
	wantPatterns := map[string]int{
		"nestedTarget":    1,
		"recursiveTarget": 1,
		"target":          1,
	}
	if computed != 4 || computedPatterns != 0 {
		t.Errorf("computed-key visits = (%d ordinary, %d pattern), want (4, 0)", computed, computedPatterns)
	}
	if !reflect.DeepEqual(ordinary, wantOrdinary) {
		t.Errorf("ordinary identifier visits = %#v, want %#v", ordinary, wantOrdinary)
	}
	if !reflect.DeepEqual(patterns, wantPatterns) {
		t.Errorf("pattern identifier visits = %#v, want %#v", patterns, wantPatterns)
	}
}

func TestPatternTraversalKeepsObjectExpressionsInsideComputedKeysOutOfPatternContext(t *testing.T) {
	allowPattern := 0
	notAllowPattern := 0

	runPatternTraversalTest(t, `({ [({ [valueKey]: value })]: target } = source);`, rule.RuleListeners{
		rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
			allowPattern++
		},
		rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
			notAllowPattern++
		},
	})

	if allowPattern != 1 || notAllowPattern != 1 {
		t.Fatalf("object contexts = (%d pattern, %d expression), want (1, 1)", allowPattern, notAllowPattern)
	}
}

func TestPatternTraversalComputedKeyRouteMatrix(t *testing.T) {
	keys := map[string]struct{}{
		"directKey": {},
		"arrayKey":  {},
		"forOfKey":  {},
		"forInKey":  {},
		"arrowKey":  {},
		"classKey":  {},
	}
	ordinary := make(map[string]int, len(keys))
	patterns := make(map[string]int, len(keys))
	record := func(counts map[string]int) func(*ast.Node) {
		return func(node *ast.Node) {
			name := node.AsIdentifier().Text
			if _, tracked := keys[name]; tracked {
				counts[name]++
			}
		}
	}

	runPatternTraversalTest(t, `
({ [directKey]: directTarget } = source);
([{ [arrayKey]: arrayTarget }] = source);
for ({ [forOfKey]: forOfTarget } of source) {}
for ({ [forInKey]: forInTarget } in source) {}
({ [(() => arrowKey)()]: arrowTarget } = source);
({ [class { [classKey]() {} }]: classTarget } = source);
`, rule.RuleListeners{
		ast.KindIdentifier: record(ordinary),
		rule.ListenerOnAllowPattern(ast.KindIdentifier): record(patterns),
	})

	for name := range keys {
		if ordinary[name] != 1 || patterns[name] != 0 {
			t.Errorf("%s visits = (%d ordinary, %d pattern), want (1, 0)", name, ordinary[name], patterns[name])
		}
	}
}

func TestPatternTraversalForInAndForOfInitializers(t *testing.T) {
	ordinary := make(map[string]int)
	patterns := make(map[string]int)
	arrayAllow, arrayNotAllow := 0, 0
	objectAllow, objectNotAllow := 0, 0
	varDeclListAllow := 0

	runPatternTraversalTest(t, `
for ([...arrTarget] of arrSource) {}
for ({ ...objTarget } of objSource) {}
for ([inTarget] in inSource) {}
for ({ inKey } in inObj) {}
for (({ parenTarget }) of parenSource) {}
for ({ [forOfKey]: forOfTarget } of keyedSource) {}
for ({ [forInKey]: forInTarget } in keyedObj) {}
for (const { bindingProp } of bindingSource) {}
for (let [bindingElem] of bindingSource2) {}
for (var legacyVar = {} in legacySource) {}
for (const item of [rhsExpr]) {}
`, rule.RuleListeners{
		ast.KindIdentifier: func(node *ast.Node) {
			ordinary[node.AsIdentifier().Text]++
		},
		rule.ListenerOnAllowPattern(ast.KindIdentifier): func(node *ast.Node) {
			patterns[node.AsIdentifier().Text]++
		},
		rule.ListenerOnAllowPattern(ast.KindArrayLiteralExpression): func(*ast.Node) {
			arrayAllow++
		},
		rule.ListenerOnNotAllowPattern(ast.KindArrayLiteralExpression): func(*ast.Node) {
			arrayNotAllow++
		},
		rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
			objectAllow++
		},
		rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
			objectNotAllow++
		},
		rule.ListenerOnAllowPattern(ast.KindVariableDeclarationList): func(*ast.Node) {
			varDeclListAllow++
		},
	})

	// 2 pattern arrays ([...arrTarget], [inTarget]) and 1 expression array ([rhsExpr]).
	if arrayAllow != 2 || arrayNotAllow != 1 {
		t.Errorf("array literal contexts = (%d allow, %d not-allow), want (2, 1)", arrayAllow, arrayNotAllow)
	}
	// 5 pattern objects ({...objTarget}, {inKey}, {parenTarget}, {[forOfKey]:...}, {[forInKey]:...})
	// and 1 expression object (`var legacyVar = {}`).
	if objectAllow != 5 || objectNotAllow != 1 {
		t.Errorf("object literal contexts = (%d allow, %d not-allow), want (5, 1)", objectAllow, objectNotAllow)
	}
	if varDeclListAllow != 0 {
		t.Errorf("VariableDeclarationList allow-pattern visits = %d, want 0", varDeclListAllow)
	}

	wantPatterns := map[string]int{
		"arrTarget":   1,
		"objTarget":   1,
		"inTarget":    1,
		"inKey":       1,
		"parenTarget": 1,
		"forOfTarget": 1,
		"forInTarget": 1,
	}
	if !reflect.DeepEqual(patterns, wantPatterns) {
		t.Errorf("pattern identifier visits = %#v, want %#v", patterns, wantPatterns)
	}
	for _, exprIdent := range []string{
		"arrSource", "objSource", "inSource", "inObj", "parenSource",
		"forOfKey", "keyedSource", "forInKey", "keyedObj",
		"bindingProp", "bindingSource", "bindingElem", "bindingSource2",
		"legacyVar", "legacySource", "item", "rhsExpr",
	} {
		if ordinary[exprIdent] != 1 || patterns[exprIdent] != 0 {
			t.Errorf("%s visits = (%d ordinary, %d pattern), want (1, 0)", exprIdent, ordinary[exprIdent], patterns[exprIdent])
		}
	}
}

func TestPatternTraversalForAwaitEventOrder(t *testing.T) {
	var events []string
	record := func(label string) func(*ast.Node) {
		return func(*ast.Node) {
			events = append(events, label)
		}
	}
	recordIdent := func(suffix string) func(*ast.Node) {
		return func(node *ast.Node) {
			if name := node.AsIdentifier().Text; name == "target" || name == "source" {
				events = append(events, "ident:"+name+suffix)
			}
		}
	}

	runPatternTraversalTest(t, `async function f() { for await ([...target] of source) {} }`, rule.RuleListeners{
		ast.KindAwaitKeyword:                                                             record("await:enter"),
		rule.ListenerOnAllowPattern(ast.KindAwaitKeyword):                                record("await:pattern-enter"),
		rule.ListenerOnExit(ast.KindAwaitKeyword):                                        record("await:exit"),
		ast.KindArrayLiteralExpression:                                                   record("array:enter"),
		rule.ListenerOnAllowPattern(ast.KindArrayLiteralExpression):                      record("array:pattern-enter"),
		rule.ListenerOnNotAllowPattern(ast.KindArrayLiteralExpression):                   record("array:not-pattern-enter"),
		rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindArrayLiteralExpression)): record("array:pattern-exit"),
		rule.ListenerOnExit(ast.KindArrayLiteralExpression):                              record("array:exit"),
		ast.KindSpreadElement:                                                            record("spread:enter"),
		rule.ListenerOnAllowPattern(ast.KindSpreadElement):                               record("spread:pattern-enter"),
		rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindSpreadElement)):          record("spread:pattern-exit"),
		rule.ListenerOnExit(ast.KindSpreadElement):                                       record("spread:exit"),
		ast.KindIdentifier:                                                               recordIdent(":enter"),
		rule.ListenerOnAllowPattern(ast.KindIdentifier):                                  recordIdent(":pattern-enter"),
		rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindIdentifier)):             recordIdent(":pattern-exit"),
		rule.ListenerOnExit(ast.KindIdentifier):                                          recordIdent(":exit"),
	})

	want := []string{
		"await:enter",
		"await:exit",
		"array:enter",
		"array:pattern-enter",
		"spread:enter",
		"spread:pattern-enter",
		"ident:target:enter",
		"ident:target:pattern-enter",
		"ident:target:pattern-exit",
		"ident:target:exit",
		"spread:pattern-exit",
		"spread:exit",
		"array:pattern-exit",
		"array:exit",
		"ident:source:enter",
		"ident:source:exit",
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("listener events = %#v, want %#v", events, want)
	}
}

func TestPatternTraversalDefaultAssignmentExpressions(t *testing.T) {
	t.Run("exact event order for destructuring default", func(t *testing.T) {
		var events []string
		record := func(label string) func(*ast.Node) {
			return func(*ast.Node) {
				events = append(events, label)
			}
		}
		recordIdent := func(suffix string) func(*ast.Node) {
			return func(node *ast.Node) {
				events = append(events, "ident:"+node.AsIdentifier().Text+suffix)
			}
		}

		runPatternTraversalTest(t, `[{ a } = { fallback: 1 }] = source;`, rule.RuleListeners{
			ast.KindArrayLiteralExpression:                                                       record("array:enter"),
			rule.ListenerOnAllowPattern(ast.KindArrayLiteralExpression):                          record("array:pattern-enter"),
			rule.ListenerOnNotAllowPattern(ast.KindArrayLiteralExpression):                       record("array:not-pattern-enter"),
			rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindArrayLiteralExpression)):     record("array:pattern-exit"),
			rule.ListenerOnExit(ast.KindArrayLiteralExpression):                                  record("array:exit"),
			ast.KindBinaryExpression:                                                             record("bin:enter"),
			rule.ListenerOnAllowPattern(ast.KindBinaryExpression):                                record("bin:pattern-enter"),
			rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindBinaryExpression)):           record("bin:pattern-exit"),
			rule.ListenerOnExit(ast.KindBinaryExpression):                                        record("bin:exit"),
			ast.KindObjectLiteralExpression:                                                      record("obj:enter"),
			rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression):                         record("obj:pattern-enter"),
			rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression):                      record("obj:not-pattern-enter"),
			rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression)):    record("obj:pattern-exit"),
			rule.ListenerOnExit(rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression)): record("obj:not-pattern-exit"),
			rule.ListenerOnExit(ast.KindObjectLiteralExpression):                                 record("obj:exit"),
			ast.KindEqualsToken: record("eq:enter"),
			rule.ListenerOnAllowPattern(ast.KindEqualsToken):                     record("eq:pattern-enter"),
			rule.ListenerOnExit(ast.KindEqualsToken):                             record("eq:exit"),
			ast.KindIdentifier:                                                   recordIdent(":enter"),
			rule.ListenerOnAllowPattern(ast.KindIdentifier):                      recordIdent(":pattern-enter"),
			rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindIdentifier)): recordIdent(":pattern-exit"),
			rule.ListenerOnExit(ast.KindIdentifier):                              recordIdent(":exit"),
		})

		want := []string{
			"bin:enter",
			"array:enter",
			"array:pattern-enter",
			"bin:enter",
			"bin:pattern-enter",
			"obj:enter",
			"obj:pattern-enter",
			"ident:a:enter",
			"ident:a:pattern-enter",
			"ident:a:pattern-exit",
			"ident:a:exit",
			"obj:pattern-exit",
			"obj:exit",
			"eq:enter",
			"eq:exit",
			"obj:enter",
			"obj:not-pattern-enter",
			"ident:fallback:enter",
			"ident:fallback:exit",
			"obj:not-pattern-exit",
			"obj:exit",
			"bin:pattern-exit",
			"bin:exit",
			"array:pattern-exit",
			"array:exit",
			"eq:enter",
			"eq:exit",
			"ident:source:enter",
			"ident:source:exit",
			"bin:exit",
		}
		if !reflect.DeepEqual(events, want) {
			t.Fatalf("listener events = %#v, want %#v", events, want)
		}
	})

	t.Run("nested defaults, loops, and compound assignments", func(t *testing.T) {
		patterns := make(map[string]int)
		objAllow, objNotAllow := 0, 0

		runPatternTraversalTest(t, `
({ outer: { inner } = { fallback: 1 } } = source1);
for ([{ loopTarget } = { loopFallback: 1 }] of loopSource) {}
[{ nestedA } = ({ nestedB } = nestedSource)] = source2;
compoundTarget += 1;
({ compoundObj } += { compoundRhs: 1 });
`, rule.RuleListeners{
			rule.ListenerOnAllowPattern(ast.KindIdentifier): func(node *ast.Node) {
				patterns[node.AsIdentifier().Text]++
			},
			rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
				objAllow++
			},
			rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
				objNotAllow++
			},
		})

		// Pattern objects: {outer:...}, {inner}, {loopTarget}, {nestedA}, {nestedB} => 5.
		// Expression objects: {fallback:1}, {loopFallback:1}, {compoundObj}, {compoundRhs:1} => 4.
		if objAllow != 5 || objNotAllow != 4 {
			t.Errorf("object contexts = (%d allow, %d not-allow), want (5, 4)", objAllow, objNotAllow)
		}
		wantPatterns := map[string]int{
			"inner":      1,
			"loopTarget": 1,
			"nestedA":    1,
			"nestedB":    1,
		}
		if !reflect.DeepEqual(patterns, wantPatterns) {
			t.Errorf("pattern identifier visits = %#v, want %#v", patterns, wantPatterns)
		}
	})
}

func TestPatternTraversalShorthandPropertyAssignment(t *testing.T) {
	var events []string
	record := func(label string) func(*ast.Node) {
		return func(*ast.Node) {
			events = append(events, label)
		}
	}
	recordIdent := func(suffix string) func(*ast.Node) {
		return func(node *ast.Node) {
			events = append(events, "ident:"+node.AsIdentifier().Text+suffix)
		}
	}

	runPatternTraversalTest(t, `({ a, b = { fallback: 1 } } = source);`, rule.RuleListeners{
		ast.KindShorthandPropertyAssignment:                                                   record("short:enter"),
		rule.ListenerOnAllowPattern(ast.KindShorthandPropertyAssignment):                      record("short:pattern-enter"),
		rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindShorthandPropertyAssignment)): record("short:pattern-exit"),
		rule.ListenerOnExit(ast.KindShorthandPropertyAssignment):                              record("short:exit"),
		ast.KindEqualsToken: record("eq:enter"),
		rule.ListenerOnAllowPattern(ast.KindEqualsToken):                                     record("eq:pattern-enter"),
		rule.ListenerOnExit(ast.KindEqualsToken):                                             record("eq:exit"),
		rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression):                         record("obj:pattern-enter"),
		rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression):                      record("obj:not-pattern-enter"),
		rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression)):    record("obj:pattern-exit"),
		rule.ListenerOnExit(rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression)): record("obj:not-pattern-exit"),
		ast.KindIdentifier: recordIdent(":enter"),
		rule.ListenerOnAllowPattern(ast.KindIdentifier):                      recordIdent(":pattern-enter"),
		rule.ListenerOnExit(rule.ListenerOnAllowPattern(ast.KindIdentifier)): recordIdent(":pattern-exit"),
		rule.ListenerOnExit(ast.KindIdentifier):                              recordIdent(":exit"),
	})

	want := []string{
		"obj:pattern-enter",
		"short:enter",
		"short:pattern-enter",
		"ident:a:enter",
		"ident:a:pattern-enter",
		"ident:a:pattern-exit",
		"ident:a:exit",
		"short:pattern-exit",
		"short:exit",
		"short:enter",
		"short:pattern-enter",
		"ident:b:enter",
		"ident:b:pattern-enter",
		"ident:b:pattern-exit",
		"ident:b:exit",
		"eq:enter",
		"eq:exit",
		"obj:not-pattern-enter",
		"ident:fallback:enter",
		"ident:fallback:exit",
		"obj:not-pattern-exit",
		"short:pattern-exit",
		"short:exit",
		"obj:pattern-exit",
		"eq:enter",
		"eq:exit",
		"ident:source:enter",
		"ident:source:exit",
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("listener events = %#v, want %#v", events, want)
	}
}

func TestPatternTraversalPropertyRecoveryTokens(t *testing.T) {
	var events []string
	record := func(label string) func(*ast.Node) {
		return func(*ast.Node) {
			events = append(events, label)
		}
	}
	recordIdent := func(suffix string) func(*ast.Node) {
		return func(node *ast.Node) {
			switch name := node.AsIdentifier().Text; name {
			case "a", "key", "target":
				events = append(events, "ident:"+name+suffix)
			}
		}
	}

	runPatternTraversalTest(t, `
({ a! } = obj);
for ({ a? } of [obj]) {}
({ readonly a } = obj);
({ readonly key!: target } = obj);
`, rule.RuleListeners{
		ast.KindExclamationToken:                              record("excl:enter"),
		rule.ListenerOnAllowPattern(ast.KindExclamationToken): record("excl:pattern-enter"),
		ast.KindQuestionToken:                                 record("quest:enter"),
		rule.ListenerOnAllowPattern(ast.KindQuestionToken):    record("quest:pattern-enter"),
		ast.KindReadonlyKeyword:                               record("readonly:enter"),
		rule.ListenerOnAllowPattern(ast.KindReadonlyKeyword):  record("readonly:pattern-enter"),
		ast.KindIdentifier:                                    recordIdent(":enter"),
		rule.ListenerOnAllowPattern(ast.KindIdentifier):       recordIdent(":pattern-enter"),
	})

	want := []string{
		"ident:a:enter",
		"ident:a:pattern-enter",
		"excl:enter",
		"ident:a:enter",
		"ident:a:pattern-enter",
		"quest:enter",
		"readonly:enter",
		"ident:a:enter",
		"ident:a:pattern-enter",
		"readonly:enter",
		"ident:key:enter",
		"excl:enter",
		"ident:target:enter",
		"ident:target:pattern-enter",
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("listener events = %#v, want %#v", events, want)
	}
}

func TestPatternTraversalWrappedTargetsAndAssertions(t *testing.T) {
	t.Run("type order and pattern propagation across wrappers", func(t *testing.T) {
		var order []string
		patterns := make(map[string]int)
		objAllow, objNotAllow := 0, 0

		runPatternTraversalTest(t, `
(({ parenA }) = src1);
({ nonNullA }! = src2);
[{ asTarget } as AsType] = src3;
[{ satTarget } satisfies SatType] = src4;
[<AssertionType>{ taTarget }] = src5;
({ k: (({ deepTarget } as DeepType)!) } = src6);
`, rule.RuleListeners{
			ast.KindIdentifier: func(node *ast.Node) {
				switch text := node.AsIdentifier().Text; text {
				case "asTarget", "AsType", "satTarget", "SatType", "AssertionType", "taTarget", "deepTarget", "DeepType":
					order = append(order, text)
				}
			},
			rule.ListenerOnAllowPattern(ast.KindIdentifier): func(node *ast.Node) {
				patterns[node.AsIdentifier().Text]++
			},
			rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
				objAllow++
			},
			rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
				objNotAllow++
			},
		})

		// AsExpression & SatisfiesExpression visit Expression before Type;
		// TypeAssertionExpression visits Type before Expression.
		wantOrder := []string{
			"asTarget", "AsType",
			"satTarget", "SatType",
			"AssertionType", "taTarget",
			"deepTarget", "DeepType",
		}
		if !reflect.DeepEqual(order, wantOrder) {
			t.Errorf("identifier visit order = %#v, want %#v", order, wantOrder)
		}
		if objAllow != 7 || objNotAllow != 0 {
			t.Errorf("object contexts = (%d allow, %d not-allow), want (7, 0)", objAllow, objNotAllow)
		}
		wantPatterns := map[string]int{
			"parenA":     1,
			"nonNullA":   1,
			"asTarget":   1,
			"satTarget":  1,
			"taTarget":   1,
			"deepTarget": 1,
		}
		if !reflect.DeepEqual(patterns, wantPatterns) {
			t.Errorf("pattern identifier visits = %#v, want %#v", patterns, wantPatterns)
		}
	})

	t.Run("assertion- and non-null-wrapped targets with defaults", func(t *testing.T) {
		var order []string
		patterns := make(map[string]int)
		objAllow, objNotAllow := 0, 0

		runPatternTraversalTest(t, `
[({ a } as AsDefaultType) = { asFallback: 1 }] = src1;
[({ b } satisfies SatDefaultType) = { satFallback: 1 }] = src2;
[(<TaDefaultType>{ c }) = { taFallback: 1 }] = src3;
[{ d }! = { nonNullFallback: 1 }] = src4;
`, rule.RuleListeners{
			ast.KindIdentifier: func(node *ast.Node) {
				switch text := node.AsIdentifier().Text; text {
				case "a", "AsDefaultType", "b", "SatDefaultType", "TaDefaultType", "c", "d":
					order = append(order, text)
				}
			},
			rule.ListenerOnAllowPattern(ast.KindIdentifier): func(node *ast.Node) {
				patterns[node.AsIdentifier().Text]++
			},
			rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
				objAllow++
			},
			rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
				objNotAllow++
			},
		})

		wantOrder := []string{"a", "AsDefaultType", "b", "SatDefaultType", "TaDefaultType", "c", "d"}
		if !reflect.DeepEqual(order, wantOrder) {
			t.Errorf("identifier visit order = %#v, want %#v", order, wantOrder)
		}
		if objAllow != 4 || objNotAllow != 4 {
			t.Errorf("object contexts = (%d allow, %d not-allow), want (4, 4)", objAllow, objNotAllow)
		}
		wantPatterns := map[string]int{
			"a": 1,
			"b": 1,
			"c": 1,
			"d": 1,
		}
		if !reflect.DeepEqual(patterns, wantPatterns) {
			t.Errorf("pattern identifier visits = %#v, want %#v", patterns, wantPatterns)
		}
	})

	t.Run("wrapped member targets drop back to childVisitor", func(t *testing.T) {
		patterns := make(map[string]int)
		objAllow, objNotAllow := 0, 0

		runPatternTraversalTest(t, `
for ((obj[{ loopKey: 1 }]) of loopSrc) {}
({ a: obj[({ propKey: 1 })] } = propSrc);
((obj[{ assignKey: 1 }])! = assignSrc);
`, rule.RuleListeners{
			rule.ListenerOnAllowPattern(ast.KindIdentifier): func(node *ast.Node) {
				patterns[node.AsIdentifier().Text]++
			},
			rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
				objAllow++
			},
			rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
				objNotAllow++
			},
		})

		// Only the outer `{ a: ... }` is an assignment pattern; the three
		// object literals inside index expressions are ordinary expressions.
		if objAllow != 1 || objNotAllow != 3 {
			t.Errorf("object contexts = (%d allow, %d not-allow), want (1, 3)", objAllow, objNotAllow)
		}
		if len(patterns) != 0 {
			t.Errorf("pattern identifier visits = %#v, want empty", patterns)
		}
	})

	t.Run("JSDoc type casts stay pruned in JS pattern contexts", func(t *testing.T) {
		patterns := make(map[string]int)
		objAllow, objNotAllow := 0, 0
		asSeen, satSeen := 0, 0

		runPatternTraversalTestForFile(t, "input.js", `{"allowJs":true}`, `
for (/** @type {any} */ ({ jsdocTarget }) of source) {}
({ defaultTarget = /** @type {any} */ ({}) } = source);
`, rule.RuleListeners{
			ast.KindAsExpression:        func(*ast.Node) { asSeen++ },
			ast.KindSatisfiesExpression: func(*ast.Node) { satSeen++ },
			rule.ListenerOnAllowPattern(ast.KindIdentifier): func(node *ast.Node) {
				patterns[node.AsIdentifier().Text]++
			},
			rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
				objAllow++
			},
			rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression): func(*ast.Node) {
				objNotAllow++
			},
		})

		if asSeen != 0 || satSeen != 0 {
			t.Errorf("JSDoc cast wrappers leaked: as=%d, satisfies=%d", asSeen, satSeen)
		}
		if objAllow != 2 || objNotAllow != 1 {
			t.Errorf("object contexts = (%d allow, %d not-allow), want (2, 1)", objAllow, objNotAllow)
		}
		wantPatterns := map[string]int{
			"jsdocTarget":   1,
			"defaultTarget": 1,
		}
		if !reflect.DeepEqual(patterns, wantPatterns) {
			t.Errorf("pattern identifier visits = %#v, want %#v", patterns, wantPatterns)
		}
	})
}

func TestPatternTraversalMalformedSyntaxDoesNotPanic(t *testing.T) {
	tmpDir := t.TempDir()
	rawPath := filepath.Join(tmpDir, "malformed.ts")
	source := `
for ([...] of xs) {}
for ({ a: } of xs) {}
for ( of xs) {}
[{ a: } = ] = x;
({ a = } = x);
({ ... } = x);
`
	if err := os.WriteFile(rawPath, []byte(source), 0o600); err != nil {
		t.Fatalf("write malformed fixture: %v", err)
	}
	filePath := tspath.NormalizePath(rawPath)
	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(tmpDir, fs)
	program, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
		Target: core.ScriptTargetESNext,
		Module: core.ModuleKindESNext,
	}, []string{filePath}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}

	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         wrapTestPrograms(program),
		SingleThreaded:   true,
		TargetsByProgram: [][]string{{filePath}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     "pattern-traversal",
				Severity: rule.SeverityWarning,
				Run: func(rule.RuleContext) rule.RuleListeners {
					return rule.RuleListeners{
						rule.ListenerOnAllowPattern(ast.KindArrayLiteralExpression):      func(*ast.Node) {},
						rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression):     func(*ast.Node) {},
						rule.ListenerOnAllowPattern(ast.KindPropertyAssignment):          func(*ast.Node) {},
						rule.ListenerOnAllowPattern(ast.KindShorthandPropertyAssignment): func(*ast.Node) {},
					}
				},
			}}
		},
	})
	if _, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
	}); err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
}

func TestPatternTraversalNotAllowPatternSpreads(t *testing.T) {
	source := `
const arr = [...exprArr, [...nestedArr]];
const obj = { ...exprObj, nested: { ...nestedObj } };
fn(...callArg);
fn(...callLhs).prop = 1;
([...restArr] = arr);
({ ...restObj } = obj);
({ ...wrappedNonNull }! = obj);
[({ ...wrappedAs } as any)] = [obj];
[([...wrappedSatisfies] satisfies any[])] = [arr];
[(<any[]>[...wrappedAssertion])] = [arr];
for ([...forOfRest] of [...forOfIterable]) {}
for ({ ...forInRest } in { ...forInTarget }) {}
[[...defaultRest] = [...defaultRhs]] = [arr];
({ a = { ...shorthandDefault }, [[...computedKey][0]]: { ...nestedPatternRest } } = obj);
`

	var spreadElemEnter, spreadElemExit []string
	var spreadAssignEnter, spreadAssignExit []string

	exprName := func(node *ast.Node) string {
		expr := ast.SkipParentheses(node.Expression())
		if expr != nil && expr.Kind == ast.KindIdentifier {
			return expr.AsIdentifier().Text
		}
		return "<other>"
	}

	runPatternTraversalTest(t, source, rule.RuleListeners{
		rule.ListenerOnNotAllowPattern(ast.KindSpreadElement): func(node *ast.Node) {
			spreadElemEnter = append(spreadElemEnter, exprName(node))
		},
		rule.ListenerOnExit(rule.ListenerOnNotAllowPattern(ast.KindSpreadElement)): func(node *ast.Node) {
			spreadElemExit = append(spreadElemExit, exprName(node))
		},
		rule.ListenerOnNotAllowPattern(ast.KindSpreadAssignment): func(node *ast.Node) {
			spreadAssignEnter = append(spreadAssignEnter, exprName(node))
		},
		rule.ListenerOnExit(rule.ListenerOnNotAllowPattern(ast.KindSpreadAssignment)): func(node *ast.Node) {
			spreadAssignExit = append(spreadAssignExit, exprName(node))
		},
	})

	wantElem := []string{
		"exprArr",
		"nestedArr",
		"callArg",
		"callLhs",
		"forOfIterable",
		"defaultRhs",
		"computedKey",
	}
	wantAssign := []string{
		"exprObj",
		"nestedObj",
		"forInTarget",
		"shorthandDefault",
	}
	if !reflect.DeepEqual(spreadElemEnter, wantElem) {
		t.Errorf("not-allow-pattern SpreadElement enter = %#v, want %#v", spreadElemEnter, wantElem)
	}
	if !reflect.DeepEqual(spreadElemExit, wantElem) {
		t.Errorf("not-allow-pattern SpreadElement exit = %#v, want %#v", spreadElemExit, wantElem)
	}
	if !reflect.DeepEqual(spreadAssignEnter, wantAssign) {
		t.Errorf("not-allow-pattern SpreadAssignment enter = %#v, want %#v", spreadAssignEnter, wantAssign)
	}
	if !reflect.DeepEqual(spreadAssignExit, wantAssign) {
		t.Errorf("not-allow-pattern SpreadAssignment exit = %#v, want %#v", spreadAssignExit, wantAssign)
	}
}

func TestSimpleVisitorASTWalkerJSTSAndExitParity(t *testing.T) {
	t.Run("TS enter-only and exit", func(t *testing.T) {
		source := `/** @type {number} */ const v = (x as number);`
		var enterOnly []string
		var eofExited bool
		runPatternTraversalTestForFile(t, "input.ts", "{}", source, rule.RuleListeners{
			ast.KindParenthesizedExpression: func(*ast.Node) { enterOnly = append(enterOnly, "paren") },
			ast.KindAsExpression:            func(*ast.Node) { enterOnly = append(enterOnly, "as") },
			ast.KindIdentifier:              func(n *ast.Node) { enterOnly = append(enterOnly, "id:"+n.AsIdentifier().Text) },
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				eofExited = true
			},
		})
		wantEnter := []string{"id:v", "paren", "as", "id:x"}
		if !reflect.DeepEqual(enterOnly, wantEnter) {
			t.Fatalf("TS enter-only events = %#v, want %#v", enterOnly, wantEnter)
		}
		if !eofExited {
			t.Fatal("TS enter-only did not dispatch EndOfFile exit listener")
		}

		var withExit []string
		runPatternTraversalTestForFile(t, "input.ts", "{}", source, rule.RuleListeners{
			ast.KindParenthesizedExpression:                     func(*ast.Node) { withExit = append(withExit, "paren:enter") },
			rule.ListenerOnExit(ast.KindParenthesizedExpression): func(*ast.Node) { withExit = append(withExit, "paren:exit") },
			ast.KindAsExpression:                                func(*ast.Node) { withExit = append(withExit, "as:enter") },
			rule.ListenerOnExit(ast.KindAsExpression):            func(*ast.Node) { withExit = append(withExit, "as:exit") },
			ast.KindIdentifier:                                  func(n *ast.Node) { withExit = append(withExit, "id:"+n.AsIdentifier().Text+":enter") },
			rule.ListenerOnExit(ast.KindIdentifier):              func(n *ast.Node) { withExit = append(withExit, "id:"+n.AsIdentifier().Text+":exit") },
		})
		wantExit := []string{
			"id:v:enter", "id:v:exit",
			"paren:enter", "as:enter", "id:x:enter", "id:x:exit", "as:exit", "paren:exit",
		}
		if !reflect.DeepEqual(withExit, wantExit) {
			t.Fatalf("TS with-exit events = %#v, want %#v", withExit, wantExit)
		}
	})

	t.Run("JS enter-only and exit unwraps JSDoc type casts", func(t *testing.T) {
		source := `const v = /** @type {number} */ (x);`
		var enterOnly []string
		runPatternTraversalTestForFile(t, "input.js", `{"allowJs":true,"checkJs":true}`, source, rule.RuleListeners{
			ast.KindParenthesizedExpression: func(*ast.Node) { enterOnly = append(enterOnly, "paren") },
			ast.KindIdentifier:              func(n *ast.Node) { enterOnly = append(enterOnly, "id:"+n.AsIdentifier().Text) },
		})
		wantEnter := []string{"id:v", "id:x"}
		if !reflect.DeepEqual(enterOnly, wantEnter) {
			t.Fatalf("JS enter-only events = %#v, want %#v", enterOnly, wantEnter)
		}

		var withExit []string
		runPatternTraversalTestForFile(t, "input.js", `{"allowJs":true,"checkJs":true}`, source, rule.RuleListeners{
			ast.KindParenthesizedExpression:                     func(*ast.Node) { withExit = append(withExit, "paren:enter") },
			rule.ListenerOnExit(ast.KindParenthesizedExpression): func(*ast.Node) { withExit = append(withExit, "paren:exit") },
			ast.KindIdentifier:                                  func(n *ast.Node) { withExit = append(withExit, "id:"+n.AsIdentifier().Text+":enter") },
			rule.ListenerOnExit(ast.KindIdentifier):              func(n *ast.Node) { withExit = append(withExit, "id:"+n.AsIdentifier().Text+":exit") },
		})
		wantExit := []string{"id:v:enter", "id:v:exit", "id:x:enter", "id:x:exit"}
		if !reflect.DeepEqual(withExit, wantExit) {
			t.Fatalf("JS with-exit events = %#v, want %#v", withExit, wantExit)
		}
	})
}

func TestMergeObservationUnitsPreallocationAndSinglePartTransfer(t *testing.T) {
	t.Run("single non-empty part among multiple parts transfers without copying", func(t *testing.T) {
		diags := []rule.RuleDiagnostic{
			{RuleName: "r1", FilePath: "/repo/a.ts"},
			{RuleName: "r2", FilePath: "/repo/b.ts"},
		}
		parts := []observationUnitExecution{
			{native: nativeObservationUnit{lint: &LintResult{LintedFileCount: 1}}},
			{native: nativeObservationUnit{diagnostics: diags, lint: &LintResult{LintedFileCount: 2}}},
			{native: nativeObservationUnit{lint: &LintResult{LintedFileCount: 3}}},
		}
		merged, err := mergeObservationUnits(parts, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(merged.observation.Native.Diagnostics) != 2 {
			t.Fatalf("diagnostics len = %d, want 2", len(merged.observation.Native.Diagnostics))
		}
		if &merged.observation.Native.Diagnostics[0] != &diags[0] {
			t.Fatal("single non-empty diagnostics slice was unnecessarily copied")
		}
		if merged.observation.Native.Lint.LintedFileCount != 6 {
			t.Fatalf("LintedFileCount = %d, want 6", merged.observation.Native.Lint.LintedFileCount)
		}
	})

	t.Run("multiple non-empty parts preserve syntax-before-native order", func(t *testing.T) {
		parts := []observationUnitExecution{
			{
				native: nativeObservationUnit{
					syntacticDiagnostics: []rule.RuleDiagnostic{{RuleName: "syn-1"}},
					diagnostics:          []rule.RuleDiagnostic{{RuleName: "nat-1"}},
					files:                []LintedFile{{Path: "/repo/a.ts"}},
					lint:                 &LintResult{LintedFileCount: 1, ExecutedRules: map[string]struct{}{"r1": {}}},
				},
			},
			{
				native: nativeObservationUnit{
					syntacticDiagnostics: []rule.RuleDiagnostic{{RuleName: "syn-2"}},
					diagnostics:          []rule.RuleDiagnostic{{RuleName: "nat-2"}, {RuleName: "nat-3"}},
					files:                []LintedFile{{Path: "/repo/b.ts"}},
					lint:                 &LintResult{LintedFileCount: 1, ExecutedRules: map[string]struct{}{"r2": {}}},
				},
			},
		}
		merged, err := mergeObservationUnits(parts, 1)
		if err != nil {
			t.Fatal(err)
		}
		var gotNames []string
		for _, d := range merged.observation.Native.Diagnostics {
			gotNames = append(gotNames, d.RuleName)
		}
		wantNames := []string{"syn-1", "syn-2", "nat-1", "nat-2", "nat-3"}
		if !reflect.DeepEqual(gotNames, wantNames) {
			t.Fatalf("merged diagnostics = %v, want %v", gotNames, wantNames)
		}
		if len(merged.observation.Native.Files) != 2 {
			t.Fatalf("merged files = %d, want 2", len(merged.observation.Native.Files))
		}
	})
}

func TestCompleteAndTakeCompleteDiagnostics(t *testing.T) {
	t.Run("progressive returns false without mutating", func(t *testing.T) {
		obs := ObservationResult{
			Native:     NativeObservation{Diagnostics: []rule.RuleDiagnostic{{RuleName: "n1"}}},
			pluginKind: pluginObservationProgressive,
		}
		if got, ok := obs.CompleteDiagnostics(); ok || got != nil {
			t.Fatalf("CompleteDiagnostics = (%v, %v), want (nil, false)", got, ok)
		}
		if got, ok := obs.TakeCompleteDiagnostics(); ok || got != nil {
			t.Fatalf("TakeCompleteDiagnostics = (%v, %v), want (nil, false)", got, ok)
		}
		if len(obs.Native.Diagnostics) != 1 {
			t.Fatal("TakeCompleteDiagnostics mutated progressive observation")
		}
	})

	t.Run("empty returns nil slice", func(t *testing.T) {
		obs := ObservationResult{pluginKind: pluginObservationJoined}
		if got, ok := obs.CompleteDiagnostics(); !ok || got != nil {
			t.Fatalf("CompleteDiagnostics = (%v, %v), want (nil, true)", got, ok)
		}
		if got, ok := obs.TakeCompleteDiagnostics(); !ok || got != nil {
			t.Fatalf("TakeCompleteDiagnostics = (%v, %v), want (nil, true)", got, ok)
		}
	})

	t.Run("native-only transfers without cloning", func(t *testing.T) {
		native := []rule.RuleDiagnostic{{RuleName: "n1"}, {RuleName: "n2"}}
		obs := ObservationResult{
			Native:     NativeObservation{Diagnostics: native},
			pluginKind: pluginObservationNone,
		}
		cloned, ok := obs.CompleteDiagnostics()
		if !ok || len(cloned) != 2 || &cloned[0] == &native[0] {
			t.Fatal("CompleteDiagnostics must return a fresh slice")
		}
		taken, ok := obs.TakeCompleteDiagnostics()
		if !ok || len(taken) != 2 || &taken[0] != &native[0] {
			t.Fatal("TakeCompleteDiagnostics did not transfer native slice ownership")
		}
		if obs.Native.Diagnostics != nil {
			t.Fatal("TakeCompleteDiagnostics did not clear Native.Diagnostics")
		}
	})

	t.Run("native and plugin combined in order", func(t *testing.T) {
		obs := ObservationResult{
			Native:     NativeObservation{Diagnostics: []rule.RuleDiagnostic{{RuleName: "n1"}}},
			pluginKind: pluginObservationJoined,
			pluginOutcome: EslintPluginDispatchOutcome{
				Diagnostics: []rule.RuleDiagnostic{{RuleName: "p1"}, {RuleName: "p2"}},
			},
		}
		cloned, ok := obs.CompleteDiagnostics()
		if !ok || len(cloned) != 3 || cloned[0].RuleName != "n1" || cloned[1].RuleName != "p1" || cloned[2].RuleName != "p2" {
			t.Fatalf("CompleteDiagnostics = %+v, %v", cloned, ok)
		}
		taken, ok := obs.TakeCompleteDiagnostics()
		if !ok || len(taken) != 3 || taken[0].RuleName != "n1" || taken[1].RuleName != "p1" || taken[2].RuleName != "p2" {
			t.Fatalf("TakeCompleteDiagnostics = %+v, %v", taken, ok)
		}
		if obs.Native.Diagnostics != nil || obs.pluginOutcome.Diagnostics != nil {
			t.Fatal("TakeCompleteDiagnostics did not clear observation diagnostic slices")
		}
	})
}

func TestShardDiagnosticBufferCachesDetachedSource(t *testing.T) {
	prog, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{
		"a.ts": "const a = 1;\n",
		"b.ts": "const b = 2;\n",
	}, "{}")
	wrapped := wrapTestPrograms(prog)[0]
	sfA := wrapped.GetSourceFile(tspath.NormalizePath(paths["a.ts"]))
	sfB := wrapped.GetSourceFile(tspath.NormalizePath(paths["b.ts"]))

	collector := &diagnosticCollector{detachSource: true}
	buf := shardDiagnosticBuffer{collector: collector}
	consumer := buf.consumer(rule.EditDemandNone)

	consumer.Report(rule.RuleDiagnostic{RuleName: "r1", SourceFile: sfA, FilePath: paths["a.ts"]})
	consumer.Report(rule.RuleDiagnostic{RuleName: "r2", SourceFile: sfA, FilePath: paths["a.ts"]})
	consumer.Report(rule.RuleDiagnostic{RuleName: "r3", SourceFile: sfB, FilePath: paths["b.ts"]})
	if buf.detacher.lastSource != sfB {
		t.Fatal("shardDiagnosticBuffer did not update lastSource cache on file switch")
	}
	buf.flush()
	if buf.detacher.lastSource != nil || buf.detacher.lastText != nil {
		t.Fatal("flush did not release cached AST SourceFile reference")
	}

	got := collector.take()
	if len(got) != 3 {
		t.Fatalf("collected diagnostics = %d, want 3", len(got))
	}
	tsA1, okA1 := got[0].SourceFile.(*textSourceFile)
	tsA2, okA2 := got[1].SourceFile.(*textSourceFile)
	tsB, okB := got[2].SourceFile.(*textSourceFile)
	if !okA1 || !okA2 || !okB {
		t.Fatalf("expected all buffered diagnostics to detach to *textSourceFile")
	}
	if tsA1 != tsA2 {
		t.Fatal("consecutive diagnostics from same file did not reuse cached *textSourceFile")
	}
	if tsB == tsA1 || tsB.Text() != sfB.Text() {
		t.Fatal("second file did not detach to its own *textSourceFile")
	}
	// Already-detached *textSourceFile returns itself via fast path.
	if diagnosticTextSource(tsA1) != tsA1 {
		t.Fatal("diagnosticTextSource did not return already-detached *textSourceFile verbatim")
	}
}
