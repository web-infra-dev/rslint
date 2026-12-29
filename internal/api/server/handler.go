package server

import (
	"context"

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
}

func (h *Handler) HandlePluginTypeServices(ctx context.Context, msg *ipc.Message) (any, error) {
	return plugin.HandleTypeServices(ctx, msg)
}

func (h *Handler) HandleSyncPluginTypeServices(ctx context.Context, reqs []ipc.SyncRequest, reply ipc.SyncReplyFunc) {
	plugin.HandleSyncTypeServices(ctx, reqs, reply)
}

// HandleLint handles lint requests in IPC mode
func (h *Handler) HandleLint(req api.LintRequest) (*api.LintResponse, error) {
	return h.handleLint(context.Background(), req, nil, nil)
}

// HandleLintWithContext enables reverse pluginLint requests when Handler is
// hosted by the bidirectional API service. HandleLint remains available for
// direct callers that do not need community plugin execution.
func (h *Handler) HandleLintWithContext(ctx context.Context, req api.LintRequest, requester api.Requester) (*api.LintResponse, error) {
	var dispatch linter.EslintPluginDispatcher
	if requester != nil {
		dispatch = plugin.NewDispatcher(requester)
	}
	return h.handleLint(ctx, req, dispatch, requester)
}
