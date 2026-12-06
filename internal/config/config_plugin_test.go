package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestBundledPluginDeclarations_MatchesSharedFixture compares Go's bundled
// plugin namespaces and aliases against internal/config/testdata/bundled_plugins.json,
// which packages/rslint/tests/define-config.test.ts also asserts against so
// Go and JS cannot silently drift.
func TestBundledPluginDeclarations_MatchesSharedFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "bundled_plugins.json"))
	if err != nil {
		t.Fatalf("read bundled_plugins.json: %v", err)
	}
	var fixture struct {
		Namespaces []string `json:"namespaces"`
		Aliases    []string `json:"aliases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("unmarshal bundled_plugins.json: %v", err)
	}
	if len(fixture.Namespaces) == 0 || len(fixture.Aliases) == 0 {
		t.Fatalf("bundled_plugins.json must contain non-empty namespaces and aliases: %+v", fixture)
	}

	gotNamespaces := BundledPluginNamespaces()
	slices.Sort(gotNamespaces)
	wantNamespaces := slices.Clone(fixture.Namespaces)
	slices.Sort(wantNamespaces)
	if !slices.Equal(gotNamespaces, wantNamespaces) {
		t.Errorf("bundled plugin namespaces drifted:\n got  = %v\n want = %v\nUpdate internal/config/testdata/bundled_plugins.json and packages/rslint/src/config/define-config.ts.", gotNamespaces, wantNamespaces)
	}

	var gotAliases []string
	for _, plugin := range bundledPluginDeclarations {
		for _, declarationName := range plugin.declarationNames {
			if declarationName != plugin.ruleNamespace {
				gotAliases = append(gotAliases, declarationName)
			}
		}
	}
	slices.Sort(gotAliases)
	wantAliases := slices.Clone(fixture.Aliases)
	slices.Sort(wantAliases)
	if !slices.Equal(gotAliases, wantAliases) {
		t.Errorf("bundled plugin declaration aliases drifted:\n got  = %v\n want = %v\nUpdate internal/config/testdata/bundled_plugins.json and packages/rslint/src/config/define-config.ts.", gotAliases, wantAliases)
	}
}

func TestNormalizePluginName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		// Known plugins: declaration name → rule prefix
		{"@typescript-eslint", "@typescript-eslint"},
		{"eslint-plugin-import", "import"},
		{"import", "import"},
		{"react", "react"},
		{"node", "node"},
		{"eslint-plugin-node", "node"},
		// Unknown plugins: returned as-is
		{"n", "n"},
		{"eslint-plugin-n", "eslint-plugin-n"},
		{"eslint-plugin-react", "eslint-plugin-react"},
		{"custom-plugin", "custom-plugin"},
	}

	for _, tt := range tests {
		result := NormalizePluginName(tt.input)
		if result != tt.expected {
			t.Errorf("NormalizePluginName(%q) = %q, expected %q", tt.input, result, tt.expected)
		}
	}
}

func TestBundledPluginDeclarationNamesAreIndexed(t *testing.T) {
	for _, plugin := range bundledPluginDeclarations {
		for _, declarationName := range plugin.declarationNames {
			indexed, ok := bundledPluginByDeclarationName[declarationName]
			if !ok {
				t.Errorf("declaration name %q is not indexed", declarationName)
				continue
			}
			if indexed.ruleNamespace != plugin.ruleNamespace {
				t.Errorf("declaration name %q resolved to namespace %q, want %q", declarationName, indexed.ruleNamespace, plugin.ruleNamespace)
			}
		}
	}
}

func TestGetConfigForFile_MergesPlugins(t *testing.T) {
	config := RslintConfig{
		{
			Plugins: []string{"@typescript-eslint"},
			Rules:   Rules{"@typescript-eslint/no-explicit-any": "error"},
		},
		{
			Plugins: []string{"react"},
			Rules:   Rules{"react/jsx-uses-react": "error"},
		},
	}

	merged := config.GetConfigForFile("src/app.tsx", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	// Both plugins should be merged
	if _, ok := merged.Plugins["@typescript-eslint"]; !ok {
		t.Error("Expected @typescript-eslint in merged plugins")
	}
	if _, ok := merged.Plugins["react"]; !ok {
		t.Error("Expected react in merged plugins")
	}
}

func TestGetConfigForFile_NormalizesEslintPluginPrefix(t *testing.T) {
	config := RslintConfig{
		{
			Plugins: []string{"eslint-plugin-import"},
			Rules:   Rules{"import/no-unresolved": "error"},
		},
	}

	merged := config.GetConfigForFile("src/app.ts", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	// "eslint-plugin-import" should be normalized to "import"
	if _, ok := merged.Plugins["import"]; !ok {
		t.Error("Expected 'import' in merged plugins (normalized from 'eslint-plugin-import')")
	}
}

func TestGetConfigForFile_PluginsOnlyFromMatchingEntries(t *testing.T) {
	config := RslintConfig{
		{
			Files:   []string{"**/*.ts"},
			Plugins: []string{"@typescript-eslint"},
			Rules:   Rules{"@typescript-eslint/no-explicit-any": "error"},
		},
		{
			Files:   []string{"**/*.jsx"},
			Plugins: []string{"react"},
			Rules:   Rules{"react/jsx-uses-react": "error"},
		},
	}

	// .ts file should only have @typescript-eslint plugin
	merged := config.GetConfigForFile("src/app.ts", "")
	if merged == nil {
		t.Fatal("Expected non-nil config for .ts file")
		return
	}
	if _, ok := merged.Plugins["@typescript-eslint"]; !ok {
		t.Error("Expected @typescript-eslint plugin for .ts file")
	}
	if _, ok := merged.Plugins["react"]; ok {
		t.Error("Expected no react plugin for .ts file")
	}

	// .jsx file should only have react plugin
	merged = config.GetConfigForFile("src/app.jsx", "")
	if merged == nil {
		t.Fatal("Expected non-nil config for .jsx file")
		return
	}
	if _, ok := merged.Plugins["react"]; !ok {
		t.Error("Expected react plugin for .jsx file")
	}
	if _, ok := merged.Plugins["@typescript-eslint"]; ok {
		t.Error("Expected no @typescript-eslint plugin for .jsx file")
	}
}

func TestGetConfigForFile_MultiplePluginsInSameEntry(t *testing.T) {

	config := RslintConfig{
		{
			Plugins: []string{"@typescript-eslint", "react"},
			Rules: Rules{
				"@typescript-eslint/no-explicit-any": "error",
				"react/jsx-uses-react":               "error",
			},
		},
	}

	merged := config.GetConfigForFile("src/app.tsx", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	if _, ok := merged.Plugins["@typescript-eslint"]; !ok {
		t.Error("Expected @typescript-eslint in merged plugins")
	}
	if _, ok := merged.Plugins["react"]; !ok {
		t.Error("Expected react in merged plugins")
	}
	if len(merged.Plugins) != 2 {
		t.Errorf("Expected exactly 2 plugins, got %d", len(merged.Plugins))
	}
}

func TestGetConfigForFile_DuplicatePluginInSameEntry(t *testing.T) {
	config := RslintConfig{
		{
			Plugins: []string{"@typescript-eslint", "@typescript-eslint"},
			Rules:   Rules{"@typescript-eslint/no-explicit-any": "error"},
		},
	}

	merged := config.GetConfigForFile("src/app.ts", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	if _, ok := merged.Plugins["@typescript-eslint"]; !ok {
		t.Error("Expected @typescript-eslint in merged plugins")
	}
	// Duplicates should be deduplicated
	if len(merged.Plugins) != 1 {
		t.Errorf("Expected exactly 1 plugin after deduplication, got %d", len(merged.Plugins))
	}
}

func TestGetConfigForFile_SamePluginDifferentNamesAcrossEntries(t *testing.T) {
	config := RslintConfig{
		{
			Plugins: []string{"eslint-plugin-import"},
			Rules:   Rules{"import/no-self-import": "error"},
		},
		{
			// Same plugin but written without the eslint-plugin- prefix
			Plugins: []string{"import"},
		},
	}

	merged := config.GetConfigForFile("src/app.ts", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	// Both normalize to "import", so should be deduplicated to 1
	if _, ok := merged.Plugins["import"]; !ok {
		t.Error("Expected 'import' in merged plugins")
	}
	if len(merged.Plugins) != 1 {
		t.Errorf("Expected 1 plugin after normalization, got %d", len(merged.Plugins))
	}
}

func TestGetConfigForFile_PluginsEntry_WithAndWithoutPlugins(t *testing.T) {
	config := RslintConfig{
		{
			Plugins: []string{"@typescript-eslint"},
			Rules:   Rules{"@typescript-eslint/no-explicit-any": "error"},
		},
		{
			// No plugins field at all
			Rules: Rules{"no-debugger": "error"},
		},
	}

	merged := config.GetConfigForFile("src/app.ts", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	// Plugins from entry1 should be present
	if _, ok := merged.Plugins["@typescript-eslint"]; !ok {
		t.Error("Expected @typescript-eslint from entry1")
	}
	if len(merged.Plugins) != 1 {
		t.Errorf("Expected exactly 1 plugin, got %d", len(merged.Plugins))
	}
}

func TestGetConfigForFile_SamePluginAcrossEntries(t *testing.T) {
	config := RslintConfig{
		{
			Plugins: []string{"@typescript-eslint"},
			Rules:   Rules{"@typescript-eslint/no-explicit-any": "error"},
		},
		{
			Plugins: []string{"@typescript-eslint"},
			Rules:   Rules{"@typescript-eslint/ban-ts-comment": "error"},
		},
	}

	merged := config.GetConfigForFile("src/app.ts", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	if _, ok := merged.Plugins["@typescript-eslint"]; !ok {
		t.Error("Expected @typescript-eslint in merged plugins")
	}
	if len(merged.Plugins) != 1 {
		t.Errorf("Expected 1 plugin after cross-entry deduplication, got %d", len(merged.Plugins))
	}
	// Both rules should be present
	if _, ok := merged.Rules["@typescript-eslint/no-explicit-any"]; !ok {
		t.Error("Expected no-explicit-any from entry1")
	}
	if _, ok := merged.Rules["@typescript-eslint/ban-ts-comment"]; !ok {
		t.Error("Expected ban-ts-comment from entry2")
	}
}

func TestGetConfigForFile_OverlappingPluginsAcrossEntries(t *testing.T) {
	config := RslintConfig{
		{
			Plugins: []string{"@typescript-eslint", "react"},
			Rules:   Rules{"@typescript-eslint/no-explicit-any": "error"},
		},
		{
			Plugins: []string{"react", "import"},
			Rules:   Rules{"import/no-self-import": "error"},
		},
	}

	merged := config.GetConfigForFile("src/app.tsx", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	// Union: @typescript-eslint + react + import
	if _, ok := merged.Plugins["@typescript-eslint"]; !ok {
		t.Error("Expected @typescript-eslint")
	}
	if _, ok := merged.Plugins["react"]; !ok {
		t.Error("Expected react")
	}
	if _, ok := merged.Plugins["import"]; !ok {
		t.Error("Expected import")
	}
	if len(merged.Plugins) != 3 {
		t.Errorf("Expected 3 plugins (union with overlap), got %d", len(merged.Plugins))
	}
}

func TestGetConfigForFile_AllEntriesNoPlugins(t *testing.T) {
	config := RslintConfig{
		{
			Rules: Rules{"no-debugger": "error"},
		},
		{
			Rules: Rules{"no-console": "warn"},
		},
	}

	merged := config.GetConfigForFile("src/app.ts", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	if len(merged.Plugins) != 0 {
		t.Errorf("Expected 0 plugins when none declared, got %d", len(merged.Plugins))
	}
}

func TestGetConfigForFile_EmptyPluginsArray(t *testing.T) {
	config := RslintConfig{
		{
			Plugins: []string{"@typescript-eslint"},
			Rules:   Rules{"@typescript-eslint/no-explicit-any": "error"},
		},
		{
			Plugins: []string{}, // explicitly empty
			Rules:   Rules{"no-debugger": "error"},
		},
	}

	merged := config.GetConfigForFile("src/app.ts", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	// Only entry1's plugin should be present; empty array contributes nothing
	if _, ok := merged.Plugins["@typescript-eslint"]; !ok {
		t.Error("Expected @typescript-eslint from entry1")
	}
	if len(merged.Plugins) != 1 {
		t.Errorf("Expected 1 plugin, got %d", len(merged.Plugins))
	}
}

func TestGetConfigForFile_ThreeEntries_MixedPlugins(t *testing.T) {
	config := RslintConfig{
		{
			Plugins: []string{"@typescript-eslint"},
			Rules:   Rules{"@typescript-eslint/no-explicit-any": "error"},
		},
		{
			// No plugins
			Rules: Rules{"no-debugger": "error"},
		},
		{
			Plugins: []string{"react"},
			Rules:   Rules{"react/jsx-uses-react": "error"},
		},
	}

	merged := config.GetConfigForFile("src/app.tsx", "")
	if merged == nil {
		t.Fatal("Expected non-nil config")
		return
	}

	// Union of entry1 + entry3 plugins; entry2 contributes none
	if _, ok := merged.Plugins["@typescript-eslint"]; !ok {
		t.Error("Expected @typescript-eslint from entry1")
	}
	if _, ok := merged.Plugins["react"]; !ok {
		t.Error("Expected react from entry3")
	}
	if len(merged.Plugins) != 2 {
		t.Errorf("Expected 2 plugins, got %d", len(merged.Plugins))
	}

	// All 3 rules should be merged
	if len(merged.Rules) != 3 {
		t.Errorf("Expected 3 rules, got %d", len(merged.Rules))
	}
}
