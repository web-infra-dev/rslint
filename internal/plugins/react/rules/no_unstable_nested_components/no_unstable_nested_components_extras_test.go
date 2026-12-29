package no_unstable_nested_components

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// Configured patterns preserve minimatch negation and expansion semantics.
func TestNoUnstableNestedComponentsRuleMinimatchPatterns(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnstableNestedComponentsRule, []rule_tester.ValidTestCase{
		{
			Code:    `function ParentComponent() { return <Component renderBody={() => <div />} />; }`,
			Tsx:     true,
			Options: map[string]interface{}{"propNamePattern": "render!(Header|Footer)"},
		},
		{
			Code:    `function ParentComponent() { return <Component render2={() => <div />} />; }`,
			Tsx:     true,
			Options: map[string]interface{}{"propNamePattern": "render{1..3}"},
		},
	}, []rule_tester.InvalidTestCase{
		{
			Code:    `function ParentComponent() { return <Component renderHeader={() => <div />} />; }`,
			Tsx:     true,
			Options: map[string]interface{}{"propNamePattern": "render!(Header|Footer)"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "", Message: errorMessageComponentAsProps}},
		},
	})
}

func TestNoUnstableNestedComponentsReactUtilRegressions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnstableNestedComponentsRule, []rule_tester.ValidTestCase{
		// Shadowed parameter must not fall through to outer JSX variable.
		{
			Code: `
const view = <div />;
function ParentComponent() {
  function Helper(view: number) { return view; }
  return <div>{Helper(1)}</div>;
}
`,
			Tsx: true,
		},
		// Shadowed uninitialized let must not fall through to outer JSX variable.
		{
			Code: `
const view = <div />;
function ParentComponent() {
  function Helper() { let view: any; return view; }
  return <div>{Helper()}</div>;
}
`,
			Tsx: true,
		},
		// Lowercase assignment to parenthesized outer function returning arrow.
		{
			Code: `
function ParentComponent() {
  let foo: any;
  foo = (function() { return () => <div />; });
  return <div>{foo}</div>;
}
`,
			Tsx: true,
		},
		// Lowercase object shorthand method returning arrow.
		{
			Code: `
function ParentComponent() {
  const obj = { foo() { return () => <div />; } };
  return <div>{obj.foo}</div>;
}
`,
			Tsx: true,
		},
		// Computed lowercase property with parameter is not a component (allowed with allowAsProps).
		{
			Code: `
function ParentComponent(bar: string) {
  const obj = { [bar]: (x: any) => <div /> };
  return <div>{obj[bar]}</div>;
}
`,
			Tsx:     true,
			Options: map[string]interface{}{"allowAsProps": true},
		},
		// File-level @jsx pragma ignores React.Component when overridden.
		{
			Code: `
/** @jsx Preact.h */
class Parent extends React.Component {
  render() {
    function Nested() { return <div />; }
    return <Nested />;
  }
}
`,
			Tsx: true,
		},
		// Multiline generic shorthand method starts at '<T', so eslint-disable-next-line suppresses it.
		{
			Code: `function ParentComponent() {
  const obj = {
    // eslint-disable-next-line
    Child<T extends (string | number)>
      (props: T) { return <div />; }
  };
  return <obj.Child />;
}`,
			Tsx: true,
		},
	}, []rule_tester.InvalidTestCase{
		// Generic object-literal shorthand method: report starts at '<T' (ESTree FunctionExpression start).
		{
			Code: `function ParentComponent() {
  const obj = {
    Child<T extends (string | number)>(props: T) { return <div />; }
  };
  return <obj.Child />;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "", Message: errorMessageComponentAsProps, Line: 3, Column: 10},
			},
		},
		// Multiline generic object-literal shorthand method reports at '<T' on line 3.
		{
			Code: `function ParentComponent() {
  const obj = {
    Child<T extends (string | number)>
      (props: T) { return <div />; }
  };
  return <obj.Child />;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "", Message: errorMessageComponentAsProps, Line: 3, Column: 10},
			},
		},
		// Switch-case local JSX variable is detected.
		{
			Code: `function ParentComponent(a: number) {
  function Nested() {
    switch (a) {
      case 1:
        const v = <div />;
        return v;
    }
  }
  return <Nested />;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "", Message: errorMessage, Line: 2, Column: 3},
			},
		},
		// File-level @jsx pragma matches Preact.Component.
		{
			Code: `/** @jsx Preact.h */
class ParentComponent extends Preact.Component {
  render() {
    function Nested() { return <div />; }
    return <Nested />;
  }
}`,
			Tsx:      true,
			Settings: map[string]interface{}{"react": map[string]interface{}{"pragma": "Other"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "", Message: errorMessage, Line: 4, Column: 5},
			},
		},
	})
}

func TestNoUnstableNestedComponentsMultilineGenericNamedDisableDirective(t *testing.T) {
	t.Parallel()

	code := `function Parent() {
  const obj = {
    // eslint-disable-next-line react/no-unstable-nested-components
    Child<T extends (string | number)>
      (props: T) { return <div />; }
  };
  return <obj.Child />;
}
`
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "react.tsx")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	sf := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sf == nil {
		t.Fatalf("source file not found for %s", filePath)
	}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(prog)},
		TargetsByProgram: [][]string{{sf.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     NoUnstableNestedComponentsRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoUnstableNestedComponentsRule.Run(ctx, nil)
				},
			}}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	var diags []rule.RuleDiagnostic
	_, err = linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) { diags = append(diags, d) },
		},
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics when suppressed by rule-named eslint-disable-next-line, got %d: %+v", len(diags), diags)
	}
}

func TestNoUnstableNestedComponentsOptionCache(t *testing.T) {
	t.Parallel()
	// Default options must reuse the package-level singleton without recompiling "render*".
	if got := getOptions(rule.RuleContext{}, nil); got.propNamePattern != defaultPropNamePattern {
		t.Fatal("expected default options to reuse defaultPropNamePattern singleton")
	}
	cache := new(rule.OptionCache)
	opts := []any{map[string]any{"propNamePattern": "render!(Header)"}}
	ctx1 := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: cache})
	ctx2 := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: cache})
	first := getOptions(ctx1, opts)
	second := getOptions(ctx2, opts)
	if !first.propNamePattern.Cached() || first.propNamePattern != second.propNamePattern {
		t.Fatal("expected CachedByOptions to reuse compiled propNamePattern matcher")
	}
}
