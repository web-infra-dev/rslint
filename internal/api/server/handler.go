package server

import (
	"context"

	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	api "github.com/web-infra-dev/rslint/internal/api"
	"github.com/web-infra-dev/rslint/internal/api/plugin"
	"github.com/web-infra-dev/rslint/internal/ipc"
	"github.com/web-infra-dev/rslint/internal/linter"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
)

// Handler implements rslint's concrete API requests.
type Handler struct {
	// onGenerationBinding is an optional test hook invoked with len(binding.Programs)
	// each time handleLint projects a loaded binding into a linter.Generation.
	onGenerationBinding func(programCount int)
	// onGenerationPrograms is an optional test hook invoked with binding.Programs
	// each time handleLint projects a loaded binding into a linter.Generation.
	onGenerationPrograms func(programs []*lintprogram.Program)
	// beforeReconcileInitial is an optional test hook invoked in provider.initial
	// after building initial Programs and immediately before per-program target
	// reconciliation.
	beforeReconcileInitial func()
	// beforeReconcileLoad is an optional test hook invoked in provider.loads
	// after each planned unit's Load completes and immediately before
	// per-program target reconciliation.
	beforeReconcileLoad func()
	// onReconcileRebuild is an optional test hook invoked whenever
	// reconcileBinding rebuilds a Program locally to resolve target mismatches.
	onReconcileRebuild func()
	// onReconcileProgram is an optional test hook invoked with the original and
	// locally reconciled Programs whenever reconcileBinding replaces a Program.
	onReconcileProgram func(before, after *lintprogram.Program)
	// wrapSourceFS is an optional test hook that wraps the request's source VFS
	// immediately before constructing loader.Session.
	wrapSourceFS func(vfs.FS) vfs.FS
}

func (h *Handler) HandlePluginTypeServices(ctx context.Context, msg *ipc.Message) (any, error) {
	return plugin.HandleTypeServices(ctx, msg)
}

func (h *Handler) HandleSyncPluginTypeServices(ctx context.Context, reqs []ipc.SyncRequest, reply ipc.SyncReplyFunc) {
	plugin.HandleSyncTypeServices(ctx, reqs, reply)
}

// HandleLint handles direct lint requests without a reverse-RPC transport.
func (h *Handler) HandleLint(req api.LintRequest) (*api.LintResponse, error) {
	return h.handleLint(context.Background(), req, nil, nil)
}

// HandleLintWithContext handles IPC lint requests with request context and
// optional reverse-RPC transport for community ESLint plugins and config loading.
func (h *Handler) HandleLintWithContext(ctx context.Context, req api.LintRequest, requester api.Requester) (*api.LintResponse, error) {
	var dispatch linter.EslintPluginDispatcher
	if requester != nil {
		dispatch = plugin.NewDispatcher(requester)
	}
	return h.handleLint(ctx, req, dispatch, requester)
}
