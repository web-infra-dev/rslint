package config

import (
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
)

func baseRuleCatalog() *ruleruntime.Catalog {
	return ruleruntime.NewCatalog(
		rule.Rule{Name: "array-callback-return", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "constructor-super", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "eqeqeq", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "for-direction", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "getter-return", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "no-alert", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "no-console", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "no-debugger", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "no-empty", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "no-unused-vars", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "no-var", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/ban-ts-comment", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/no-dynamic-delete", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/no-empty-function", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/no-empty-interface", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/no-explicit-any", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/no-floating-promises", RequiresTypeInfo: true, Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/no-namespace", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/no-require-imports", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/no-unused-vars", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/prefer-includes", RequiresTypeInfo: true, Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "@typescript-eslint/require-await", RequiresTypeInfo: true, Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "import/no-self-import", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "import/no-unresolved", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "react/jsx-uses-react", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "react/no-unsafe", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "react/react-in-jsx-scope", Schema: rule.EmptyArraySchema},
		rule.Rule{Name: "react/self-closing-comp", Schema: rule.EmptyArraySchema},
	)
}
