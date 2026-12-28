package restrict_template_expressions

import (
	"fmt"
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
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
