package typeservice

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/api/encoder"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func buildBinaryHeader(session string, gen uint32, skip bool, op byte) []byte {
	var b []byte
	b = binary.LittleEndian.AppendUint16(b, uint16(len(session)))
	b = append(b, session...)
	b = binary.LittleEndian.AppendUint32(b, gen)
	var flags byte
	if skip {
		flags |= binaryFlagSkipRecords
	}
	b = append(b, flags, op)
	return b
}

func appendBinaryNodeRef(b []byte, fileIdx uint32, file string, index uint32, tok *SyntaxToken) []byte {
	b = binary.LittleEndian.AppendUint32(b, fileIdx)
	if fileIdx == BinaryInlineFileSentinel {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(file)))
		b = append(b, file...)
	}
	b = binary.LittleEndian.AppendUint32(b, index)
	if tok == nil {
		b = append(b, 0)
	} else {
		b = append(b, 1)
		b = binary.LittleEndian.AppendUint32(b, uint32(int32(tok.Kind)))
		b = binary.LittleEndian.AppendUint32(b, uint32(int32(tok.Pos)))
		b = binary.LittleEndian.AppendUint32(b, uint32(int32(tok.End)))
	}
	return b
}

func TestDecodeBinaryQueryShapesAndEdgeCases(t *testing.T) {
	// 1. NodeRequest with fileIdx + SyntaxToken + skipRecords
	tok := &SyntaxToken{Kind: ast.KindIdentifier, Pos: 10, End: 15}
	p1 := buildBinaryHeader("session-abc", 7, true, 20) // type
	p1 = appendBinaryNodeRef(p1, 3, "", 42, tok)
	d1, err := DecodeBinaryQuery(p1)
	if err != nil {
		t.Fatalf("decode node request: %v", err)
	}
	if d1.Session != "session-abc" || d1.Generation != 7 || !d1.Query.SkipRecords || d1.FileIdx != 3 {
		t.Fatalf("unexpected header: %+v", d1)
	}
	nr, ok := d1.Query.Request.(*NodeRequest)
	if !ok || nr.Op != "type" || nr.Node.Index != 42 || nr.Node.Token == nil || *nr.Node.Token != *tok {
		t.Fatalf("unexpected NodeRequest: %#v", d1.Query.Request)
	}

	// 2. PropertyRequest with UTF-16 lone surrogate name
	p2 := buildBinaryHeader("s", 1, false, 100) // property
	p2 = binary.LittleEndian.AppendUint32(p2, 99)
	units := []uint16{'a', 0xD800, 'b'} // lone high surrogate
	p2 = binary.LittleEndian.AppendUint32(p2, binaryNameUTF16Flag|uint32(len(units)))
	for _, u := range units {
		p2 = binary.LittleEndian.AppendUint16(p2, u)
	}
	d2, err := DecodeBinaryQuery(p2)
	if err != nil {
		t.Fatalf("decode utf16 property: %v", err)
	}
	pr, ok := d2.Query.Request.(*PropertyRequest)
	if !ok || pr.Op != "property" || pr.ID != 99 {
		t.Fatalf("unexpected PropertyRequest: %#v", d2.Query.Request)
	}
	// Verify lossless match against JSON Name unmarshaling.
	var jsonName Name
	rawUnits, err := json.Marshal(units)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawUnits, &jsonName); err != nil {
		t.Fatal(err)
	}
	if pr.Name != jsonName {
		t.Fatalf("lone surrogate mismatch: got %q want %q", pr.Name, jsonName)
	}

	// 3. PrintRequest distinguishing flags=nil vs flags=0
	p3 := buildBinaryHeader("s", 2, false, 120) // typeString
	p3 = binary.LittleEndian.AppendUint32(p3, 55)
	p3 = append(p3, 0) // presence=0 (no node, no flags)
	p3 = binary.LittleEndian.AppendUint32(p3, 0)
	d3, err := DecodeBinaryQuery(p3)
	if err != nil {
		t.Fatalf("decode print nil flags: %v", err)
	}
	pr3 := d3.Query.Request.(*PrintRequest)
	if pr3.Flags != nil || pr3.Node != nil {
		t.Fatalf("expected nil flags and nil node, got %+v", pr3)
	}

	p4 := buildBinaryHeader("s", 2, false, 120)
	p4 = binary.LittleEndian.AppendUint32(p4, 55)
	p4 = append(p4, 2) // presence=2 (flags present = 0)
	p4 = binary.LittleEndian.AppendUint32(p4, 0)
	p4 = binary.LittleEndian.AppendUint32(p4, 0) // explicit flags=0
	d4, err := DecodeBinaryQuery(p4)
	if err != nil {
		t.Fatalf("decode print zero flags: %v", err)
	}
	pr4 := d4.Query.Request.(*PrintRequest)
	if pr4.Flags == nil || *pr4.Flags != 0 {
		t.Fatalf("expected explicit flags=0, got %+v", pr4.Flags)
	}

	// 4. Signed negative int32 (symbolsInScope meaning = -1)
	p5 := buildBinaryHeader("s", 3, false, 113)
	p5 = appendBinaryNodeRef(p5, BinaryInlineFileSentinel, "/a.ts", 7, nil)
	negOne := int32(-1)
	p5 = binary.LittleEndian.AppendUint32(p5, uint32(negOne))
	d5, err := DecodeBinaryQuery(p5)
	if err != nil {
		t.Fatalf("decode symbolsInScope: %v", err)
	}
	sr := d5.Query.Request.(*ScopeSymbolsRequest)
	if sr.Meaning != -1 || sr.Node.File != "/a.ts" || d5.FileIdx != BinaryInlineFileSentinel {
		t.Fatalf("unexpected ScopeSymbolsRequest: %+v fileIdx=%d", sr, d5.FileIdx)
	}

	// 5. OP_RAW_JSON accepts resolveName and rejects ProgramRequest / suggestionDiagnostics
	rawGood := buildBinaryHeader("s", 4, false, binaryOpRawJSON)
	rawGood = append(rawGood, `{"generation":4,"op":"resolveName","args":{"name":[120],"kind":-1,"excludeGlobals":false}}`...)
	d6, err := DecodeBinaryQuery(rawGood)
	if err != nil {
		t.Fatalf("decode raw json resolveName: %v", err)
	}
	rn := d6.Query.Request.(*ResolveNameRequest)
	if rn.Name != "x" || rn.Kind != -1 {
		t.Fatalf("unexpected ResolveNameRequest: %+v", rn)
	}

	rawProg := buildBinaryHeader("s", 4, false, binaryOpRawJSON)
	rawProg = append(rawProg, `{"generation":4,"op":"rootFileNames","args":{}}`...)
	if _, err := DecodeBinaryQuery(rawProg); err == nil {
		t.Fatal("expected ProgramRequest to be rejected on binary RPC")
	}

	rawSuggestion := buildBinaryHeader("s", 4, false, binaryOpRawJSON)
	rawSuggestion = append(rawSuggestion, `{"generation":4,"op":"suggestionDiagnostics","args":{"node":{"file":"/a.ts","index":1}}}`...)
	if _, err := DecodeBinaryQuery(rawSuggestion); err == nil {
		t.Fatal("expected suggestionDiagnostics to be rejected on binary RPC")
	}

	rawSkipMismatch := buildBinaryHeader("s", 4, true, binaryOpRawJSON)
	rawSkipMismatch = append(rawSkipMismatch, `{"generation":4,"op":"resolveName","args":{"name":[120],"kind":-1,"excludeGlobals":false}}`...)
	if _, err := DecodeBinaryQuery(rawSkipMismatch); err == nil {
		t.Fatal("expected skipRecords mismatch on OP_RAW_JSON to be rejected")
	}

	// Out-of-range int16 SyntaxToken.Kind must be rejected.
	badTok := buildBinaryHeader("s", 1, false, 20)
	badTok = binary.LittleEndian.AppendUint32(badTok, 0)
	badTok = binary.LittleEndian.AppendUint32(badTok, 1)
	badTok = append(badTok, 1)                               // hasToken=1
	badTok = binary.LittleEndian.AppendUint32(badTok, 70000) // > math.MaxInt16
	badTok = binary.LittleEndian.AppendUint32(badTok, 0)
	badTok = binary.LittleEndian.AppendUint32(badTok, 1)
	if _, err := DecodeBinaryQuery(badTok); err == nil {
		t.Fatal("expected out-of-range SyntaxToken.Kind to be rejected")
	}

	// 6. Trailing bytes and truncated payloads must fail
	if _, err := DecodeBinaryQuery(append(p1, 0x00)); err == nil {
		t.Fatal("expected trailing byte error")
	}
	for cut := range p1 {
		if _, err := DecodeBinaryQuery(p1[:cut]); err == nil {
			t.Fatalf("expected truncated payload at %d to fail", cut)
		}
	}

	// 7. TypeRequest opcodes 62 (isNullable) and 63 (nonOptional) in binary and JSON.
	for _, tc := range []struct {
		opcode byte
		op     Operation
	}{
		{62, "isNullable"},
		{63, "nonOptional"},
	} {
		payload := buildBinaryHeader("s", 3, false, tc.opcode)
		payload = binary.LittleEndian.AppendUint32(payload, 123)
		decoded, err := DecodeBinaryQuery(payload)
		if err != nil {
			t.Fatalf("decode %s: %v", tc.op, err)
		}
		tr, ok := decoded.Query.Request.(*TypeRequest)
		if !ok || tr.Op != tc.op || tr.ID != 123 {
			t.Fatalf("unexpected decoded TypeRequest for %s: %#v", tc.op, decoded.Query.Request)
		}
		var jsonQuery Query
		if err := json.Unmarshal([]byte(`{"generation":3,"op":"`+string(tc.op)+`","args":{"id":123}}`), &jsonQuery); err != nil {
			t.Fatalf("unmarshal json %s: %v", tc.op, err)
		}
		jtr, ok := jsonQuery.Request.(*TypeRequest)
		if !ok || jtr.Op != tc.op || jtr.ID != 123 {
			t.Fatalf("unexpected JSON TypeRequest for %s: %#v", tc.op, jsonQuery.Request)
		}
	}
}

func findIdentifierIndex(t *testing.T, sf *ast.SourceFile, name string) uint32 {
	t.Helper()
	table := encoder.GetNodeIndexTable(sf)
	for i, n := range table.Nodes {
		if n != nil && ast.IsIdentifier(n) && n.Text() == name {
			return uint32(i)
		}
	}
	t.Fatalf("identifier %q not found in %s", name, sf.FileName())
	return 0
}

func TestSessionQuerySlotsIsolationAndSentMaskDedupe(t *testing.T) {
	p, _, root := buildTestProgram(t, map[string]string{
		"a.ts": "export const x: number = 1; export const y: number = 2;\n",
	}, []string{"a.ts"})
	sf := p.GetSourceFile(tspath.ResolvePath(root, "a.ts"))
	session, err := New(context.Background(), p, []*ast.SourceFile{sf})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	fileIdx := BinaryInlineFileSentinel
	for i, src := range desc.Sources {
		if src.FileName == sf.FileName().AsString() {
			fileIdx = uint32(i)
			break
		}
	}
	if fileIdx == BinaryInlineFileSentinel {
		t.Fatal("expected /src/a.ts in Descriptor.Sources")
	}

	// Find identifier `x` node index via session's own query helper.
	xIdx := findIdentifierIndex(t, sf, "x")
	yIdx := findIdentifierIndex(t, sf, "y")

	// Mix a valid query (slot 0), an invalid type handle (slot 1), and a valid query (slot 2).
	// Slot 1's error MUST NOT fail slots 0 or 2.
	results := session.QuerySlots(context.Background(), []SlotQuery{
		{
			Slot:        0,
			WorkerEpoch: 1,
			FileIdx:     fileIdx,
			Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{Index: xIdx}}},
		},
		{
			Slot:        1,
			WorkerEpoch: 1,
			FileIdx:     BinaryInlineFileSentinel,
			Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &TypeRequest{Op: "properties", ID: 999999}},
		},
		{
			Slot:        2,
			WorkerEpoch: 1,
			FileIdx:     fileIdx,
			Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{Index: yIdx}}},
		},
	})
	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}
	if results[0].Err != nil || len(results[0].Packet) == 0 {
		t.Fatalf("slot 0 failed unexpectedly: %v", results[0].Err)
	}
	if results[1].Err == nil || !strings.Contains(results[1].Err.Error(), "invalid type handle") {
		t.Fatalf("expected slot 1 invalid type handle error, got %v", results[1].Err)
	}
	if results[2].Err != nil || len(results[2].Packet) == 0 {
		t.Fatalf("slot 2 failed unexpectedly: %v", results[2].Err)
	}

	// First call on slot 0 should bundle supplemental typeRecord (RTB1).
	if string(results[0].Packet[:4]) != "RTB1" {
		t.Fatalf("expected first call on slot 0 to carry RTB1 bundle, got %q", results[0].Packet[:4])
	}
	// Second call for same `number` type on slot 0 at same epoch should suppress
	// already-delivered supplemental record and return bare RTS6 handle packet (12B).
	second := session.QuerySlots(context.Background(), []SlotQuery{
		{
			Slot:        0,
			WorkerEpoch: 1,
			FileIdx:     fileIdx,
			Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{Index: yIdx}}},
		},
	})
	if second[0].Err != nil {
		t.Fatalf("second slot 0 query failed: %v", second[0].Err)
	}
	if string(second[0].Packet[:4]) != "RTS6" {
		t.Fatalf("expected second call on slot 0 to suppress duplicate supplemental record (RTS6), got %q", second[0].Packet[:4])
	}

	// Worker respawn (WorkerEpoch = 2) on slot 0 MUST reset sentMask bit 0 and resend RTB1.
	respawned := session.QuerySlots(context.Background(), []SlotQuery{
		{
			Slot:        0,
			WorkerEpoch: 2,
			FileIdx:     fileIdx,
			Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{Index: xIdx}}},
		},
	})
	if respawned[0].Err != nil {
		t.Fatalf("respawned slot 0 query failed: %v", respawned[0].Err)
	}
	if string(respawned[0].Packet[:4]) != "RTB1" {
		t.Fatalf("expected respawned worker epoch to receive fresh RTB1 bundle, got %q", respawned[0].Packet[:4])
	}
}

func TestBinaryRequestRejectsInvalidBooleanFlagAndSlotPanicIsolation(t *testing.T) {
	// WithChecker byte > 1 must be rejected cleanly.
	b := buildBinaryHeader("s", 1, false, 95)
	b = binary.LittleEndian.AppendUint32(b, 42)
	b = append(b, 2)
	if _, err := DecodeBinaryQuery(b); err == nil {
		t.Fatal("expected error for invalid boolean flag > 1 on symbolDocumentation")
	}

	p, _, root := buildTestProgram(t, map[string]string{
		"a.ts": "export const x: number = 1;\nexport const y: string = 'ok';\n",
	}, []string{"a.ts"})
	sf := p.GetSourceFile(tspath.ResolvePath(root, "a.ts"))
	session, err := New(t.Context(), p, []*ast.SourceFile{sf})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	xIdx := findIdentifierIndex(t, sf, "x")
	yIdx := findIdentifierIndex(t, sf, "y")

	// A panic in slot 1 outside checkMu (IsCancelled callback) must fail ONLY slot 1,
	// leave sibling slots 0 and 2 intact, and NOT poison the session.
	results := session.QuerySlots(t.Context(), []SlotQuery{
		{
			Slot:        0,
			WorkerEpoch: 1,
			FileIdx:     BinaryInlineFileSentinel,
			Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{File: sf.FileName().AsString(), Index: xIdx}}},
		},
		{
			Slot:        1,
			WorkerEpoch: 1,
			FileIdx:     BinaryInlineFileSentinel,
			IsCancelled: func() bool { panic("slot-local callback panic") },
			Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{File: sf.FileName().AsString(), Index: yIdx}}},
		},
		{
			Slot:        2,
			WorkerEpoch: 1,
			FileIdx:     BinaryInlineFileSentinel,
			Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{File: sf.FileName().AsString(), Index: yIdx}}},
		},
	})
	if results[0].Err != nil || len(results[0].Packet) == 0 {
		t.Fatalf("slot 0 should succeed despite slot 1 panic: %v", results[0].Err)
	}
	if results[1].Err == nil || !strings.Contains(results[1].Err.Error(), "slot-local callback panic") {
		t.Fatalf("expected slot 1 panic error, got %v", results[1].Err)
	}
	if results[2].Err != nil || len(results[2].Packet) == 0 {
		t.Fatalf("slot 2 should succeed despite slot 1 panic: %v", results[2].Err)
	}
	if session.poisoned.Load() {
		t.Fatal("non-checkMu slot panic must not poison session")
	}

	// Post-check runSlotPhase panic (IsCancelled panicking on 3rd call, after checkSlots)
	// must also isolate to slot 1 without failing sibling slots or poisoning the session.
	calls := 0
	postResults := session.QuerySlots(t.Context(), []SlotQuery{
		{
			Slot:        0,
			WorkerEpoch: 2,
			FileIdx:     BinaryInlineFileSentinel,
			Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{File: sf.FileName().AsString(), Index: xIdx}}},
		},
		{
			Slot:        1,
			WorkerEpoch: 2,
			FileIdx:     BinaryInlineFileSentinel,
			IsCancelled: func() bool {
				calls++
				if calls == 3 {
					panic("post-check slot callback panic")
				}
				return false
			},
			Query: Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{File: sf.FileName().AsString(), Index: yIdx}}},
		},
	})
	if postResults[0].Err != nil || len(postResults[0].Packet) == 0 {
		t.Fatalf("slot 0 failed after post-check slot 1 panic: %v", postResults[0].Err)
	}
	if postResults[1].Err == nil || !strings.Contains(postResults[1].Err.Error(), "post-check slot callback panic") {
		t.Fatalf("expected post-check slot 1 panic error, got %v", postResults[1].Err)
	}
	if session.poisoned.Load() {
		t.Fatal("post-check slot panic must not poison session")
	}
	// Follow-up live query must still succeed.
	if _, err := session.Query(t.Context(), Query{
		Scope:   Scope{Generation: desc.Generation},
		Request: &CheckerRequest{Op: "stringType"},
	}); err != nil {
		t.Fatalf("follow-up query failed after isolated slot panics: %v", err)
	}
}

func TestBinaryOpTableDispatchAndLargeBatchSlots(t *testing.T) {
	// Verify unused gap opcodes fail cleanly and all table groups decode.
	for _, invalidOp := range []byte{0, 17, 19, 34, 39, 64, 85, 89, 116, 119, 124, 254} {
		payload := buildBinaryHeader("s", 1, false, invalidOp)
		if _, err := DecodeBinaryQuery(payload); err == nil {
			t.Fatalf("expected invalid opcode %d to be rejected", invalidOp)
		}
	}

	// Verify long UTF-16 property name (> 16 code units) exercises heap fallback cleanly.
	longUnits := make([]uint16, 24)
	for i := range longUnits {
		longUnits[i] = uint16('a' + i%26)
	}
	longUnits[0] = 0x4E2D // '中'
	longPayload := buildBinaryHeader("s", 1, false, 100)
	longPayload = binary.LittleEndian.AppendUint32(longPayload, 7)
	longPayload = binary.LittleEndian.AppendUint32(longPayload, binaryNameUTF16Flag|uint32(len(longUnits)))
	for _, u := range longUnits {
		longPayload = binary.LittleEndian.AppendUint16(longPayload, u)
	}
	decoded, err := DecodeBinaryQuery(longPayload)
	if err != nil {
		t.Fatalf("decode long utf16 property: %v", err)
	}
	pr, ok := decoded.Query.Request.(*PropertyRequest)
	if !ok || !strings.HasPrefix(string(pr.Name), "中") {
		t.Fatalf("unexpected decoded long utf16 property: %#v", decoded.Query.Request)
	}

	// Verify > 16 slots batch (spill past stack buffers), > 4 supplemental
	// records (spill past inline seen array), and concurrent sentMu RLock/Lock.
	p, _, root := buildTestProgram(t, map[string]string{
		"a.ts": "export interface Obj { a: number; b: string; c: boolean; d: bigint; e: symbol; f: null; }\nexport const obj: Obj = null!;\n",
	}, []string{"a.ts"})
	sf := p.GetSourceFile(tspath.ResolvePath(root, "a.ts"))
	session, err := New(t.Context(), p, []*ast.SourceFile{sf})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	objIdx := findIdentifierIndex(t, sf, "obj")

	// Resolve obj type handle first.
	typeRes := session.QuerySlots(t.Context(), []SlotQuery{{
		Slot:        0,
		WorkerEpoch: 1,
		FileIdx:     BinaryInlineFileSentinel,
		Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{File: sf.FileName().AsString(), Index: objIdx}}},
	}})
	if typeRes[0].Err != nil {
		t.Fatalf("resolve obj type: %v", typeRes[0].Err)
	}
	// First 12 bytes after RTB1 header (12 + count*16) hold the Handle packet.
	baseLen := binary.LittleEndian.Uint32(typeRes[0].Packet[4:8])
	recCount := binary.LittleEndian.Uint32(typeRes[0].Packet[8:12])
	baseOff := 12 + recCount*16
	if baseLen != 12 {
		t.Fatalf("expected 12-byte base Handle packet, got %d", baseLen)
	}
	objTypeID := binary.LittleEndian.Uint32(typeRes[0].Packet[baseOff+8 : baseOff+12])

	// Query `properties` (6 property symbols -> spills inline 4-entry seen array into map).
	propRes := session.QuerySlots(t.Context(), []SlotQuery{{
		Slot:        1,
		WorkerEpoch: 1,
		FileIdx:     BinaryInlineFileSentinel,
		Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &TypeRequest{Op: "properties", ID: objTypeID}},
	}})
	if propRes[0].Err != nil || string(propRes[0].Packet[:4]) != "RTB1" {
		t.Fatalf("properties query failed: err=%v hdr=%q", propRes[0].Err, propRes[0].Packet[:min(4, len(propRes[0].Packet))])
	}
	if propRecCount := binary.LittleEndian.Uint32(propRes[0].Packet[8:12]); propRecCount != 6 {
		t.Fatalf("expected 6 supplemental symbol records, got %d", propRecCount)
	}

	// Execute a 20-query batch (exceeding 16-slot stack cap) concurrently across goroutines.
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			batch := make([]SlotQuery, 20)
			for i := range batch {
				batch[i] = SlotQuery{
					Slot:        (worker*5 + i) % 16,
					WorkerEpoch: 1,
					FileIdx:     BinaryInlineFileSentinel,
					Query:       Query{Scope: Scope{Generation: desc.Generation}, Request: &NodeRequest{Op: "type", Node: NodeRef{File: sf.FileName().AsString(), Index: objIdx}}},
				}
			}
			res := session.QuerySlots(t.Context(), batch)
			if len(res) != len(batch) {
				t.Errorf("len(res) = %d, want %d", len(res), len(batch))
				return
			}
			for i, r := range res {
				if r.Err != nil || len(r.Packet) == 0 {
					t.Errorf("batch[%d] failed: err=%v len=%d", i, r.Err, len(r.Packet))
				}
			}
		}(g)
	}
	wg.Wait()
}
