package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	api "github.com/web-infra-dev/rslint/internal/api"
	"github.com/web-infra-dev/rslint/internal/ipc"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/typeservice"
)

func roundTripIPCResponse(t *testing.T, payload any) *ipc.Message {
	t.Helper()
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	var out bytes.Buffer
	receiptCh := make(chan *ipc.ResponseReceipt, 1)
	ch := ipc.NewChannel(inR, &out)
	ch.SetInboundHandler(func(context.Context, *ipc.Message) (any, error) {
		tracked, receipt := ipc.TrackResponse(payload)
		receiptCh <- receipt
		return tracked, nil
	})
	ch.Start()
	t.Cleanup(func() { _ = ch.Close() })
	req, err := ipc.NewMessage("typeService", 1, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ipc.WriteFrame(inW, req); err != nil {
		t.Fatal(err)
	}
	receipt := <-receiptCh
	<-receipt.Done()
	if err := receipt.Err(); err != nil {
		t.Fatalf("response receipt: %v", err)
	}
	if err := ch.Close(); err != nil {
		t.Fatal(err)
	}
	msg, err := ipc.ReadFrame(bufio.NewReader(bytes.NewReader(out.Bytes())))
	if err != nil {
		t.Fatalf("read response frame: %v", err)
	}
	return msg
}

func TestHandleTypeServicesDecodeAndClosedStatus(t *testing.T) {
	badMsg := &ipc.Message{Kind: "typeService", ID: 1, Data: []byte(`{invalid`)}
	if _, err := HandleTypeServices(context.Background(), badMsg); err == nil || !strings.Contains(err.Error(), "decode typeService request") {
		t.Fatalf("invalid JSON error = %v, want decode error", err)
	}

	reqMsg, err := ipc.NewMessage("typeService", 2, linter.EslintPluginTypeRequest{
		Session:    "nonexistent-session",
		Generation: 1,
		Open:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := HandleTypeServices(context.Background(), reqMsg)
	if err != nil {
		t.Fatalf("closed session returned transport error: %v", err)
	}
	frame := roundTripIPCResponse(t, res)
	var status struct {
		Status string `json:"status"`
	}
	if err := frame.Decode(&status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Status != "closed" {
		t.Fatalf("status = %q, want closed", status.Status)
	}
}

type decodedTypeServiceWireResponse struct {
	Descriptor        *typeservice.Descriptor       `json:"descriptor,omitempty"`
	Projection        *decodedTypeServiceProjection `json:"projection,omitempty"`
	Packets           [][]byte                      `json:"packets,omitempty"`
	PacketAttachments []int                         `json:"packetAttachments,omitempty"`
	Source            *typeServiceSourceAttachment  `json:"source,omitempty"`
}

type decodedTypeServiceProjection struct {
	linter.EslintPluginTypeProjectionMeta
	TreeAttachment    int  `json:"treeAttachment"`
	OriginsAttachment *int `json:"originsAttachment,omitempty"`
}

func TestEncodeTypeServiceWireResponseInlineAndAttachments(t *testing.T) {
	t.Run("small packets stay inline without attachments", func(t *testing.T) {
		small := bytes.Repeat([]byte{0x42}, minSharedTypeServiceBytes-1)
		encoded := encodeTypeServiceWireResponse(&linter.EslintPluginTypeResult{
			Packets: [][]byte{small},
		}, true)
		frame := roundTripIPCResponse(t, encoded)
		if len(frame.Attachments) != 0 {
			t.Fatalf("expected 0 attachments for small inline packet, got %d", len(frame.Attachments))
		}
		var wire decodedTypeServiceWireResponse
		if err := frame.Decode(&wire); err != nil {
			t.Fatalf("decode inline response: %v", err)
		}
		if len(wire.Packets) != 1 || !bytes.Equal(wire.Packets[0], small) || len(wire.PacketAttachments) != 0 {
			t.Fatalf("unexpected inline wire response: packets=%d attachments=%v", len(wire.Packets), wire.PacketAttachments)
		}
	})

	t.Run("reversePluginLint-only peer keeps inline JSON origins without originsAttachment", func(t *testing.T) {
		large := bytes.Repeat([]byte{0x7a}, minSharedTypeServiceBytes)
		projTree := []byte{1, 2, 3, 4}
		srcTree := []byte{5, 6, 7}
		projection := &linter.EslintPluginTypeProjection{Tree: projTree}
		projection.Origins = []uint32{7, 11}
		projection.Reverse = map[uint32]uint32{11: 1}
		encoded := encodeTypeServiceWireResponse(&linter.EslintPluginTypeResult{
			Descriptor: &typeservice.Descriptor{Generation: 3},
			Projection: projection,
			Packets:    [][]byte{large},
			Source:     &linter.EslintPluginTypeSource{FileName: "/a.json", Path: "/a.json", LanguageVersion: core.ScriptTargetES2015, Tree: srcTree},
		}, false)
		frame := roundTripIPCResponse(t, encoded)
		if len(frame.Attachments) != 3 {
			t.Fatalf("attachments = %d, want 3 (tree, packet, source)", len(frame.Attachments))
		}
		var rawWire map[string]any
		if err := json.Unmarshal(frame.Data, &rawWire); err != nil {
			t.Fatalf("unmarshal raw wire response: %v", err)
		}
		projJSON, ok := rawWire["projection"].(map[string]any)
		if !ok {
			t.Fatalf("projection JSON object missing: %+v", rawWire)
		}
		if _, exists := projJSON["originsAttachment"]; exists {
			t.Fatalf("legacy peer projection unexpectedly included originsAttachment: %+v", projJSON)
		}
		var wire decodedTypeServiceWireResponse
		if err := frame.Decode(&wire); err != nil {
			t.Fatalf("decode legacy attachment response: %v", err)
		}
		if wire.Projection == nil || wire.Projection.TreeAttachment != 0 || wire.Projection.OriginsAttachment != nil {
			t.Fatalf("legacy projection = %+v, want treeAttachment=0 and nil originsAttachment", wire.Projection)
		}
		if len(wire.Projection.Origins) != 2 || wire.Projection.Origins[0] != 7 || wire.Projection.Origins[1] != 11 || wire.Projection.Reverse[11] != 1 {
			t.Fatalf("legacy inline origins lost: %+v", wire.Projection.EslintPluginTypeProjectionMeta)
		}
		if len(wire.PacketAttachments) != 1 || wire.PacketAttachments[0] != 1 {
			t.Fatalf("packet attachments = %v, want [1]", wire.PacketAttachments)
		}
		if wire.Source == nil || wire.Source.TreeAttachment == nil || *wire.Source.TreeAttachment != 2 {
			t.Fatalf("source attachment = %+v, want index 2", wire.Source)
		}
	})

	t.Run("binaryTypeOriginsV1 peer receives binary originsAttachment without inline JSON origins", func(t *testing.T) {
		large := bytes.Repeat([]byte{0x7a}, minSharedTypeServiceBytes)
		projTree := []byte{1, 2, 3, 4}
		srcTree := []byte{5, 6, 7}
		projection := &linter.EslintPluginTypeProjection{Tree: projTree}
		projection.Origins = []uint32{7, 11}
		projection.Reverse = map[uint32]uint32{11: 1}
		encoded := encodeTypeServiceWireResponse(&linter.EslintPluginTypeResult{
			Descriptor: &typeservice.Descriptor{Generation: 3},
			Projection: projection,
			Packets:    [][]byte{large},
			Source:     &linter.EslintPluginTypeSource{FileName: "/a.json", Path: "/a.json", LanguageVersion: core.ScriptTargetES2015, Tree: srcTree},
		}, true)
		frame := roundTripIPCResponse(t, encoded)
		if len(frame.Attachments) != 4 {
			t.Fatalf("attachments = %d, want 4", len(frame.Attachments))
		}
		var wire decodedTypeServiceWireResponse
		if err := frame.Decode(&wire); err != nil {
			t.Fatalf("decode attachment response: %v", err)
		}
		var rawWire map[string]any
		if err := json.Unmarshal(frame.Data, &rawWire); err != nil {
			t.Fatalf("unmarshal raw wire response: %v", err)
		}
		projJSON, ok := rawWire["projection"].(map[string]any)
		if !ok {
			t.Fatalf("projection JSON object missing: %+v", rawWire)
		}
		if projJSON["treeAttachment"] != float64(0) || projJSON["originsAttachment"] != float64(1) {
			t.Fatalf("projection attachments JSON = %+v, want treeAttachment=0 originsAttachment=1", projJSON)
		}
		for _, forbidden := range []string{"tree", "origins", "reverse", "firstTokens", "aliases", "sequenceMembers", "chainAliases", "EslintPluginTypeProjectionMeta"} {
			if _, exists := projJSON[forbidden]; exists {
				t.Fatalf("projection JSON unexpectedly included %q: %+v", forbidden, projJSON)
			}
		}
		if wire.Descriptor == nil || wire.Descriptor.Generation != 3 {
			t.Fatalf("descriptor = %+v, want generation 3", wire.Descriptor)
		}
		if wire.Projection == nil || wire.Projection.TreeAttachment != 0 || wire.Projection.OriginsAttachment == nil || *wire.Projection.OriginsAttachment != 1 ||
			frame.Attachments[0].Bytes == nil || !bytes.Equal(*frame.Attachments[0].Bytes, projTree) ||
			frame.Attachments[1].Bytes == nil {
			t.Fatalf("projection attachment mismatch: %+v", wire.Projection)
		}
		originsBytes := *frame.Attachments[1].Bytes
		if len(originsBytes) < 32 || binary.LittleEndian.Uint32(originsBytes[0:4]) != 0x314F5452 {
			t.Fatalf("origins attachment missing RTO1 magic: len=%d", len(originsBytes))
		}
		if len(wire.Packets) != 0 || len(wire.PacketAttachments) != 1 || wire.PacketAttachments[0] != 2 || frame.Attachments[2].Bytes == nil || !bytes.Equal(*frame.Attachments[2].Bytes, large) {
			t.Fatalf("packet attachment mismatch: %+v", wire.PacketAttachments)
		}
		if wire.Source == nil || wire.Source.LanguageVersion != core.ScriptTargetES2015 || wire.Source.TreeAttachment == nil || *wire.Source.TreeAttachment != 3 || frame.Attachments[3].Bytes == nil || !bytes.Equal(*frame.Attachments[3].Bytes, srcTree) {
			t.Fatalf("source attachment mismatch: %+v", wire.Source)
		}
	})

	t.Run("metadata-only source omits tree attachment", func(t *testing.T) {
		encoded := encodeTypeServiceWireResponse(&linter.EslintPluginTypeResult{
			Source: &linter.EslintPluginTypeSource{FileName: "/meta.ts", Path: "/meta.ts"},
		}, true)
		frame := roundTripIPCResponse(t, encoded)
		if len(frame.Attachments) != 0 {
			t.Fatalf("expected 0 attachments for metadata-only source, got %d", len(frame.Attachments))
		}
		var wire decodedTypeServiceWireResponse
		if err := frame.Decode(&wire); err != nil {
			t.Fatalf("decode metadata source: %v", err)
		}
		if wire.Source == nil || wire.Source.FileName != "/meta.ts" || wire.Source.TreeAttachment != nil {
			t.Fatalf("unexpected source reply: %+v", wire.Source)
		}
	})
}

type fakeCapabilityRequester struct {
	capabilities map[string]struct{}
	sentPayload  any
}

func (f *fakeCapabilityRequester) NewRequestOutput(context.Context) (*ipc.RequestOutput, error) {
	return &ipc.RequestOutput{}, nil
}

func (f *fakeCapabilityRequester) SendRequest(_ context.Context, _ ipc.MessageKind, payload any, _ ...ipc.Attachment) (*ipc.Message, error) {
	f.sentPayload = payload
	return ipc.NewMessage(ipc.KindResponse, 1, linter.EslintPluginLintResult{})
}

func (f *fakeCapabilityRequester) PeerSupportsCapability(capability string) bool {
	_, ok := f.capabilities[capability]
	return ok
}

func TestDispatcherCompactBatchCapabilityNegotiation(t *testing.T) {
	sharedLang := map[string]any{"ecmaVersion": 2022, "sourceType": "module"}
	sharedSettings := map[string]any{"react": map[string]any{"version": "19"}}
	sampleReq := linter.EslintPluginLintRequest{
		Files: []linter.EslintPluginLintFile{
			{Path: "a.ts", Frame: []byte{1}, LanguageOptions: sharedLang, Settings: sharedSettings},
			{Path: "b.ts", Frame: []byte{2}, LanguageOptions: sharedLang, Settings: sharedSettings},
		},
	}

	t.Run("reversePluginLint-only peer keeps inline languageOptions and settings", func(t *testing.T) {
		req := &fakeCapabilityRequester{
			capabilities: map[string]struct{}{api.CapabilityReversePluginLint: {}},
		}
		batch, err := NewDispatcher(req).OpenBatch(context.Background())
		if err != nil {
			t.Fatalf("OpenBatch: %v", err)
		}
		defer batch.Release()
		if _, err := batch.Dispatch(context.Background(), sampleReq); err != nil {
			t.Fatalf("Dispatch: %v", err)
		}
		sent, ok := req.sentPayload.(linter.EslintPluginLintRequest)
		if !ok {
			t.Fatalf("sent payload type = %T, want EslintPluginLintRequest", req.sentPayload)
		}
		if len(sent.LanguageOptionsTable) != 0 || len(sent.SettingsTable) != 0 {
			t.Fatalf("legacy peer unexpectedly received compact tables: lang=%d settings=%d", len(sent.LanguageOptionsTable), len(sent.SettingsTable))
		}
		for i, f := range sent.Files {
			if f.LanguageOptions == nil || f.LanguageOptionsIndex != nil || f.Settings == nil || f.SettingsIndex != nil {
				t.Fatalf("legacy peer file %d did not receive full inline maps: %+v", i, f)
			}
		}
	})

	t.Run("compactPluginBatchV1 peer receives deduplicated tables and indices", func(t *testing.T) {
		req := &fakeCapabilityRequester{
			capabilities: map[string]struct{}{
				api.CapabilityReversePluginLint:  {},
				api.CapabilityCompactPluginBatch: {},
			},
		}
		batch, err := NewDispatcher(req).OpenBatch(context.Background())
		if err != nil {
			t.Fatalf("OpenBatch: %v", err)
		}
		defer batch.Release()
		if _, err := batch.Dispatch(context.Background(), sampleReq); err != nil {
			t.Fatalf("Dispatch: %v", err)
		}
		sent, ok := req.sentPayload.(linter.EslintPluginLintRequest)
		if !ok {
			t.Fatalf("sent payload type = %T, want EslintPluginLintRequest", req.sentPayload)
		}
		if len(sent.LanguageOptionsTable) != 1 || len(sent.SettingsTable) != 1 {
			t.Fatalf("compact peer tables: lang=%d settings=%d, want 1 and 1", len(sent.LanguageOptionsTable), len(sent.SettingsTable))
		}
		for i, f := range sent.Files {
			if f.LanguageOptions != nil || f.LanguageOptionsIndex == nil || *f.LanguageOptionsIndex != 0 ||
				f.Settings != nil || f.SettingsIndex == nil || *f.SettingsIndex != 0 {
				t.Fatalf("compact peer file %d not indexed: %+v", i, f)
			}
		}
	})
}
