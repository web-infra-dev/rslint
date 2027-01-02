//go:build js

package main

import "os"

// runCLI rejects explicit IPC --cli mode on js/wasm and falls back to direct
// native flag parsing and lint execution for direct invocations (e.g. --help).
func runCLI(args []string, explicitCLI bool) int {
	return runDirectWasmCLI(args, explicitCLI, os.Stderr)
}
