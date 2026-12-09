package lsp

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
)

// TestEditorIntegrationProtocolContract locks down the LSP method names
// consumed by the external editor integration (rstackjs/rstack-editor).
// If any of these methods change, open a matching change or issue in
// rstackjs/rstack-editor in the same PR cycle and link both.
func TestEditorIntegrationProtocolContract(t *testing.T) {
	const editorNote = "rstackjs/rstack-editor depends on this LSP surface; coordinate matching changes/issues in rstackjs/rstack-editor"

	expectedMethods := map[string]lsproto.Method{
		"configRefresh":   methodConfigRefresh,
		"loadConfigs":     methodLoadConfigs,
		"activateConfigs": methodActivateConfigs,
		"commitConfigs":   methodCommitConfigs,
		"abortConfigs":    methodAbortConfigs,
		"pluginLint":      methodPluginLint,
		"typeService":     methodTypeService,
	}

	wantNames := map[string]lsproto.Method{
		"configRefresh":   lsproto.Method("rslint/configRefresh"),
		"loadConfigs":     lsproto.Method("rslint/loadConfigs"),
		"activateConfigs": lsproto.Method("rslint/activateConfigs"),
		"commitConfigs":   lsproto.Method("rslint/commitConfigs"),
		"abortConfigs":    lsproto.Method("rslint/abortConfigs"),
		"pluginLint":      lsproto.Method("rslint/pluginLint"),
		"typeService":     lsproto.Method("rslint/typeService"),
	}

	for key, want := range wantNames {
		if got := expectedMethods[key]; got != want {
			t.Errorf("LSP method %s = %q, want %q (%s)", key, got, want, editorNote)
		}
	}
}
