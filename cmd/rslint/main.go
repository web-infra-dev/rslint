package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"time"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)
	os.Exit(runMain())
}

const signalEnv = "RSLINT_STOP"

func runMain() int {
	configureContainerMemoryLimit()
	waitForDebugSignal(10000 * time.Millisecond)
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "--lsp":
			// run in LSP mode for Language Server
			return runLSP(args[1:])
		case "--api":
			// run in API mode for JavaScript API
			return runAPI()
		case "--cli":
			// explicit IPC CLI mode from the Node.js wrapper so user args like
			// --lsp or --api cannot accidentally switch transport modes.
			return runCLI(args[1:], true)
		}
	}
	// Default: unified IPC CLI mode — the Node parent (cli.ts → engine.ts)
	// drives stdin/stdout as a length-prefixed-JSON IPC frame stream; the Go
	// child runs the init handshake + lint pipeline and forwards output /
	// acks shutdown. On js/wasm, explicit --cli returns exit code 2 while
	// direct invocation runs the native fallback (ipc_cli_js.go).
	return runCLI(args, false)
}

func runDirectWasmCLI(args []string, explicitCLI bool, stderr io.Writer) int {
	if explicitCLI {
		fmt.Fprintln(stderr, "--cli is not supported on js/wasm")
		return 2
	}
	parsed, help, fatal := parseLintFlags(args)
	if fatal != 0 {
		return fatal
	}
	if help {
		fmt.Fprint(stderr, usage)
		return 0
	}
	// js/wasm has no Node IPC host, so no eslint-plugin dispatch (nil).
	return handleLintCommand(parsed, context.Background(), nil)
}
