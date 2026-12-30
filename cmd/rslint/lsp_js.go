//go:build js

package main

import (
	"fmt"
	"os"
)

func runLSP(_ []string) int {
	fmt.Fprintln(os.Stderr, "--lsp is not supported on js/wasm")
	return 2
}
