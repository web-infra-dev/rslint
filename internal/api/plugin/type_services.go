package plugin

import (
	"context"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/ipc"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/typeservice"
)

type typeServiceProjectionAttachment struct {
	TreeAttachment    int `json:"treeAttachment"`
	OriginsAttachment int `json:"originsAttachment"`
}

type typeServiceSourceAttachment struct {
	FileName        string            `json:"fileName"`
	Path            string            `json:"path,omitempty"`
	LanguageVersion core.ScriptTarget `json:"languageVersion,omitempty,omitzero"`
	TreeAttachment  *int              `json:"treeAttachment,omitempty"`
}

type typeServiceWireResponse struct {
	Descriptor        *typeservice.Descriptor          `json:"descriptor,omitempty"`
	Projection        *typeServiceProjectionAttachment `json:"projection,omitempty"`
	Packets           [][]byte                         `json:"packets,omitempty"`
	PacketAttachments []int                            `json:"packetAttachments,omitempty"`
	Source            *typeServiceSourceAttachment     `json:"source,omitempty"`
}

// Small binary packets stay inline to avoid claiming 8 MiB shared-memory slots,
// triggering per-packet N-API copies, and emitting separate transportRelease
// control frames on checker query batches.
const minSharedTypeServiceBytes = 64 << 10

// HandleTypeServices answers nested semantic reads through the same native
// connection that dispatched plugin work. Binary facts and syntax use generic
// response attachments; the transport owns publication and acknowledgement.
func HandleTypeServices(ctx context.Context, msg *ipc.Message) (any, error) {
	var request linter.EslintPluginTypeRequest
	if err := msg.Decode(&request); err != nil {
		return nil, fmt.Errorf("decode typeService request: %w", err)
	}
	result, err := linter.QueryEslintPluginTypes(ctx, request)
	if err != nil {
		if status := linter.PluginTypeFailure(err); status != nil {
			return status, nil
		}
		return nil, err
	}
	return encodeTypeServiceWireResponse(result), nil
}

// HandleSyncTypeServices serves binary shared-memory RPC type-service queries
// directly from worker threads without JSON framing or main-thread hopping.
func HandleSyncTypeServices(ctx context.Context, reqs []ipc.SyncRequest, reply ipc.SyncReplyFunc) {
	var stackBuf [ipc.RpcSlotCount]linter.EslintPluginSyncRequest
	converted := stackBuf[:0]
	if len(reqs) > len(stackBuf) {
		converted = make([]linter.EslintPluginSyncRequest, 0, len(reqs))
	}
	for _, r := range reqs {
		converted = append(converted, linter.EslintPluginSyncRequest{
			Slot:        r.Slot,
			ReqSeq:      r.ReqSeq,
			WorkerEpoch: r.WorkerEpoch,
			Payload:     r.Payload,
			IsCancelled: r.IsCancelled,
		})
	}
	linter.QueryEslintPluginTypesBatch(ctx, converted, linter.EslintPluginSyncReply(reply))
}

func encodeTypeServiceWireResponse(result *linter.EslintPluginTypeResult) any {
	var attachments []ipc.Attachment
	wire := typeServiceWireResponse{Descriptor: result.Descriptor}
	if projection := result.Projection; projection != nil {
		treeIdx := len(attachments)
		attachments = append(attachments, ipc.Bytes(projection.Tree))
		originsIdx := len(attachments)
		attachments = append(attachments, ipc.Bytes(projection.EncodeBinaryOrigins()))
		wire.Projection = &typeServiceProjectionAttachment{
			TreeAttachment:    treeIdx,
			OriginsAttachment: originsIdx,
		}
	}
	if len(result.Packets) > 0 {
		totalPacketBytes := 0
		for _, packet := range result.Packets {
			totalPacketBytes += len(packet)
		}
		if totalPacketBytes >= minSharedTypeServiceBytes {
			for _, packet := range result.Packets {
				wire.PacketAttachments = append(wire.PacketAttachments, len(attachments))
				attachments = append(attachments, ipc.Bytes(packet))
			}
		} else {
			wire.Packets = result.Packets
		}
	}
	if result.Source != nil {
		wire.Source = &typeServiceSourceAttachment{
			FileName:        result.Source.FileName,
			Path:            result.Source.Path,
			LanguageVersion: result.Source.LanguageVersion,
		}
		if len(result.Source.Tree) > 0 {
			index := len(attachments)
			wire.Source.TreeAttachment = &index
			attachments = append(attachments, ipc.Bytes(result.Source.Tree))
		}
	}
	if len(attachments) == 0 {
		return wire
	}
	return ipc.ResponseWithAttachments(wire, attachments...)
}
