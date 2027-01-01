//go:build js

package main

import (
	"fmt"
	"os"
)

func runCLI(_ []string, _ bool) int {
	fmt.Fprintln(os.Stderr, "--cli is not supported on js/wasm")
	return 2
}
