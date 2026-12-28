// cspell:ignore allowfullscreen webkitallowfullscreen mozallowfullscreen webkitdirectory popovertarget popovertargetaction
package no_unknown_property

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUnknownPropertyHotPathEdgeCases(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnknownPropertyRule, []rule_tester.ValidTestCase{
		// Case-insensitive DOM properties normalized via domPropertiesIgnoreCaseMap.
		{Code: `<meta CHARSET="utf-8" />;`, Tsx: true},
		{Code: `<meta charSet="utf-8" />;`, Tsx: true},
		{Code: `<iframe allowfullscreen />;`, Tsx: true},
		{Code: `<iframe webkitallowfullscreen mozallowfullscreen />;`, Tsx: true},
		{Code: `<input webkitdirectory />;`, Tsx: true},
		{Code: `<button popovertarget="p" popovertargetaction="toggle" />;`, Tsx: true},
		// Valid data-* attributes with mixed case when requireDataLowercase is false.
		{Code: `<div DATA-Foo="1" data-bar="2" />;`, Tsx: true},
		// React version bands via cached ReactSettings.
		{Code: `<iframe allowTransparency />;`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"version": "16.0.0"}}},
		{Code: `<div onPointerDown={f} />;`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"version": "16.4.0"}}},
		{Code: `<link precedence="default" />;`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"version": "19.0.0"}}},
	}, []rule_tester.InvalidTestCase{
		// `rendering-intent` must still map to `renderingIntent` (svgDomAttributeNames wins over canonical).
		{
			Code:   `<svg rendering-intent="auto" />;`,
			Tsx:    true,
			Output: []string{`<svg renderingIntent="auto" />;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unknownPropWithStandardName"}},
		},
		// data-xml* and data-*:colon are rejected by isValidDataAttribute.
		{
			Code:   `<div data-xml="1" />;`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unknownProp"}},
		},
		{
			Code:   `<div DATA-XMLFoo="1" />;`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unknownProp"}},
		},
		{
			Code:   `<div data-a:b="1" />;`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unknownProp"}},
		},
		{
			Code:    `<MyComp data-Foo="1" />;`,
			Tsx:     true,
			Options: map[string]interface{}{"requireDataLowercase": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "dataLowercaseRequired"}},
		},
		// React 18 must reject React 19's `precedence`.
		{
			Code:     `<link precedence="default" />;`,
			Tsx:      true,
			Settings: map[string]interface{}{"react": map[string]interface{}{"version": "18.2.0"}},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unknownProp"}},
		},
	})
}
