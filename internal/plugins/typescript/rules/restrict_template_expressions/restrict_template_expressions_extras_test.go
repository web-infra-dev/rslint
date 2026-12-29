package restrict_template_expressions

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildDiamondTupleTypes(layers int, leafA, leafB string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "type A0 = %s;\ntype B0 = %s;\n", leafA, leafB)
	for i := 1; i <= layers; i++ {
		fmt.Fprintf(&sb, "type A%d = [A%d, B%d];\n", i, i-1, i-1)
		fmt.Fprintf(&sb, "type B%d = [B%d, A%d];\n", i, i-1, i-1)
	}
	fmt.Fprintf(&sb, "declare const x: A%d;\nconst s = `${x}`;\n", layers)
	return sb.String()
}

func TestRestrictTemplateExpressionsDiamondAndCycles(t *testing.T) {
	allowArrayOpts := map[string]interface{}{"allowArray": true}

	validDiamond := buildDiamondTupleTypes(20, "string", "number")
	invalidDiamond := buildDiamondTupleTypes(20, "string", "{ bad: number }")
	cyclicDiamond := "type Loop = [Loop, Loop];\n" + buildDiamondTupleTypes(20, "Loop", "Loop")

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &RestrictTemplateExpressionsRule, []rule_tester.ValidTestCase{
		// 20-layer diamond tuple type with allowed leaves must finish in linear time.
		{
			Code:    validDiamond,
			Options: allowArrayOpts,
		},
		// Mutually recursive tuple/array type where one cycle member is explicitly allowed.
		{
			Code: `
interface AllowedArr extends Array<AllowedArr | OtherArr> {}
type OtherArr = [AllowedArr, AllowedArr];
declare const x: OtherArr;
const s = ` + "`${x}`;" + `
`,
			Options: map[string]interface{}{
				"allowArray": true,
				"allow":      []interface{}{"AllowedArr"},
			},
		},
		// Mutually recursive array aliases in a union: evaluating Accepted
		// tentatively rejects Other via the cycle, then resolves Accepted via
		// the allowlist and must invalidate Other's stale rejection for the
		// second union member.
		{
			Code: `
type Accepted = Other[];
type Other = Accepted[];
declare const x: Accepted | Other;
const s = ` + "`${x}`;" + `
`,
			Options: map[string]interface{}{
				"allowArray": true,
				"allow":      []interface{}{"Accepted"},
			},
		},
	}, []rule_tester.InvalidTestCase{
		// 20-layer diamond tuple type containing a disallowed leaf reports without exponential blowup.
		{
			Code:    invalidDiamond,
			Options: allowArrayOpts,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "invalidType"},
			},
		},
		// 20-layer diamond pointing into a recursive cycle reports without exponential blowup.
		{
			Code:    cyclicDiamond,
			Options: allowArrayOpts,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "invalidType"},
			},
		},
	})
}

func TestRestrictTemplateExpressionsSimpleUnionZeroAllocs(t *testing.T) {
	const code = `
declare const b: boolean;
declare const sn: string | number;
declare const su: string | undefined;
`
	rawProg, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "file.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("CreateTestProgram: %v", err)
	}
	tc, done := rawProg.GetTypeChecker(context.Background())
	defer done()

	typesByName := make(map[string]*checker.Type, 3)
	for _, stmt := range sf.Statements.Nodes {
		if !ast.IsVariableStatement(stmt) {
			continue
		}
		for _, decl := range stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
			name := decl.AsVariableDeclaration().Name()
			typesByName[name.Text()] = utils.GetConstrainedTypeAtLocation(tc, name)
		}
	}

	typeChecker := templateExpressionTypeChecker{
		typeChecker: tc,
		program:     program.NewFromCompiler(rawProg),
		options:     defaultRestrictTemplateExpressionsOptions,
	}

	for _, tcCase := range []struct {
		name  string
		label string
	}{
		{name: "b", label: "boolean"},
		{name: "sn", label: "string | number"},
		{name: "su", label: "string | undefined"},
	} {
		typ := typesByName[tcCase.name]
		if typ == nil {
			t.Fatalf("missing resolved type for %s (%s)", tcCase.name, tcCase.label)
		}
		if !utils.IsUnionType(typ) {
			t.Fatalf("expected %s (%s) to be a union type", tcCase.name, tcCase.label)
		}
		if !typeChecker.isAllowed(typ) {
			t.Fatalf("expected %s to be allowed", tcCase.label)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if !typeChecker.isAllowed(typ) {
				t.Fatalf("expected %s to be allowed", tcCase.label)
			}
		}); allocs != 0 {
			t.Fatalf("isAllowed(%s) allocated %v allocs/op, want 0", tcCase.label, allocs)
		}
	}
}
