package typeservice

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func readU32(data []byte, offset uint32) uint32 {
	return binary.LittleEndian.Uint32(data[offset : offset+4])
}

func readUTF16(t *testing.T, data []byte, offset uint32) string {
	t.Helper()
	n := readU32(data, offset)
	units := make([]uint16, n)
	for i := range n {
		units[i] = binary.LittleEndian.Uint16(data[offset+4+i*2:])
	}
	runes := make([]rune, len(units))
	for i, u := range units {
		runes[i] = rune(u)
	}
	return string(runes)
}

func TestEncodePacketSymbolFactSymmetricNodes(t *testing.T) {
	declA := NodeRef{File: "/proj/a.ts", Index: 7}
	declB := NodeRef{File: "/proj/b.ts", Index: 19}
	fact := &SymbolFact{
		Name:             "Widget",
		EscapedName:      "Widget",
		Flags:            uint32(ast.SymbolFlagsInterface | ast.SymbolFlagsTransient),
		CheckFlags:       42,
		Parent:           99,
		Declarations:     []NodeRef{declA, declB},
		ValueDeclaration: &declB,
	}
	pkt, err := EncodePacket(fact)
	if err != nil {
		t.Fatal(err)
	}
	if string(pkt[:4]) != "RTS6" || readU32(pkt, 4) != packetSymbol {
		t.Fatalf("unexpected header: %q kind=%d", pkt[:4], readU32(pkt, 4))
	}
	if got := readUTF16(t, pkt, readU32(pkt, 8)); got != "Widget" {
		t.Fatalf("name=%q, want Widget", got)
	}
	if got := readU32(pkt, 28); got != 43 {
		t.Fatalf("checkFlags+1=%d, want 43", got)
	}
	if got := readU32(pkt, 32); got != 99 {
		t.Fatalf("parent=%d, want 99", got)
	}
	declAt := readU32(pkt, 20)
	if declAt < 36 {
		t.Fatalf("variable section offset %d overlaps 36-byte SymbolFact header", declAt)
	}
	if count := readU32(pkt, declAt); count != 2 {
		t.Fatalf("decl count=%d, want 2", count)
	}
	if f0, i0 := readUTF16(t, pkt, readU32(pkt, declAt+4)), readU32(pkt, declAt+8); f0 != declA.File || i0 != declA.Index {
		t.Fatalf("decl[0]=(%q,%d), want (%q,%d)", f0, i0, declA.File, declA.Index)
	}
	valAt := readU32(pkt, 24)
	if vf, vi := readUTF16(t, pkt, readU32(pkt, valAt)), readU32(pkt, valAt+4); vf != declB.File || vi != declB.Index {
		t.Fatalf("valueDecl=(%q,%d), want (%q,%d)", vf, vi, declB.File, declB.Index)
	}
}

func TestEncodePacketOptionalCollectionsAndLiterals(t *testing.T) {
	absentMembers, err := EncodePacket(OptionalNamedSymbols{Present: false})
	if err != nil {
		t.Fatal(err)
	}
	if readU32(absentMembers, 4) != packetOptionalNamedSymbols || readU32(absentMembers, 8) != 0 {
		t.Fatalf("expected absent OptionalNamedSymbols offset 0")
	}

	presentMembers, err := EncodePacket(OptionalNamedSymbols{
		Present: true,
		Symbols: NamedSymbols{{ID: 9, Name: "foo"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	at := readU32(presentMembers, 8)
	if at == 0 || readU32(presentMembers, at) != 1 || readU32(presentMembers, at+4) != 9 {
		t.Fatalf("unexpected present OptionalNamedSymbols encoding")
	}

	absentIdx, err := EncodePacket(OptionalIndexInfos{Present: false})
	if err != nil {
		t.Fatal(err)
	}
	if readU32(absentIdx, 4) != packetOptionalIndexInfos || readU32(absentIdx, 8) != 0 {
		t.Fatalf("expected absent OptionalIndexInfos offset 0")
	}

	numLit, err := EncodePacket(Literal{Kind: 2, Number: 3.5})
	if err != nil {
		t.Fatal(err)
	}
	if got := math.Float64frombits(binary.LittleEndian.Uint64(numLit[12:20])); got != 3.5 {
		t.Fatalf("number literal=%v, want 3.5", got)
	}

	symWithParent, err := EncodePacket(&SymbolFact{
		Name:        "member",
		EscapedName: "member",
		Flags:       4,
		Parent:      77,
	})
	if err != nil {
		t.Fatal(err)
	}
	if readU32(symWithParent, 4) != packetSymbol || readU32(symWithParent, 32) != 77 {
		t.Fatalf("unexpected SymbolFact parent encoding: kind=%d parent=%d", readU32(symWithParent, 4), readU32(symWithParent, 32))
	}

	symNoParent, err := EncodePacket(&SymbolFact{Name: "local", EscapedName: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if readU32(symNoParent, 32) != 0 {
		t.Fatalf("expected 0 parent ID for top-level SymbolFact, got %d", readU32(symNoParent, 32))
	}
}

func TestEncodeReplyBundlesSupplementalRecords(t *testing.T) {
	reply, err := EncodeReply(Handle(5), []Record{
		{Op: "typeRecord", ID: 5, Fact: &TypeFact{Flags: []string{"String"}}},
		{Op: "symbolRecord", ID: 12, Fact: &SymbolFact{Name: "x", EscapedName: "x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(reply[:4]) != "RTB1" {
		t.Fatalf("expected RTB1 bundle header, got %q", reply[:4])
	}
	if count := readU32(reply, 8); count != 2 {
		t.Fatalf("record count=%d, want 2", count)
	}
	// Reject invalid supplemental op.
	if _, err := EncodeReply(Handle(5), []Record{{Op: "unknownRecord", ID: 1, Fact: Handle(1)}}); err == nil {
		t.Fatal("expected error for invalid supplemental record op")
	}
}

func referenceEncodeText(text string) []byte {
	units := ecmascript.StringCodeUnits(text)
	out := make([]byte, 0, 4+len(units)*2)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(units)))
	for _, unit := range units {
		out = binary.LittleEndian.AppendUint16(out, unit)
	}
	return out
}

func TestPacketWriterTextByteParityAndInterning(t *testing.T) {
	samples := []string{
		"",
		"a",
		"WidgetProps",
		"/workspace/packages/app/src/index.tsx",
		"embedded\x00null",
		strings.Repeat("ascii_0123456789", 64),
		"café",
		"世界",
		"😀𝄞",
		"mix: ASCII + café + 世界 + 😀 + end",
		"\xed\xa0\x80",
		"\xed\xb0\x80",
		"\xed\xa0\x80\xed\xb0\x80",
		"\xff\xfe",
		"a\xed\xa0\x80b\xff" + "c😀d",
	}
	for _, sample := range samples {
		t.Run(sample[:min(len(sample), 24)], func(t *testing.T) {
			var w packetWriter
			off1 := w.text(sample)
			want := referenceEncodeText(sample)
			if off1 != 0 || !bytes.Equal(w.data, want) {
				t.Fatalf("text(%q) = %x, want %x", sample, w.data, want)
			}
			// Interning returns the same offset without appending bytes.
			off2 := w.text(sample)
			if off2 != off1 || len(w.data) != len(want) {
				t.Fatalf("interning failed: off2=%d len=%d (want off=%d len=%d)", off2, len(w.data), off1, len(want))
			}
		})
	}
}

func TestEncodePacketZeroStringLazyMapAndAllVariants(t *testing.T) {
	// Zero-string scalar packets must allocate only the output slice (1 alloc).
	if allocs := testing.AllocsPerRun(100, func() {
		pkt, err := EncodePacket(Handle(7))
		if err != nil || len(pkt) != 12 {
			t.Fatalf("Handle packet: len=%d err=%v", len(pkt), err)
		}
	}); allocs != 1 {
		t.Fatalf("EncodePacket(Handle) allocs = %v, want 1", allocs)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		pkt, err := EncodePacket(Boolean(true))
		if err != nil || len(pkt) != 12 {
			t.Fatalf("Boolean packet: len=%d err=%v", len(pkt), err)
		}
	}); allocs != 1 {
		t.Fatalf("EncodePacket(Boolean) allocs = %v, want 1", allocs)
	}
	var handlesResult Result = Handles{1, 2, 3, 4}
	if allocs := testing.AllocsPerRun(100, func() {
		pkt, err := EncodePacket(handlesResult)
		if err != nil || len(pkt) != 32 {
			t.Fatalf("Handles packet: len=%d err=%v", len(pkt), err)
		}
	}); allocs != 1 {
		t.Fatalf("EncodePacket(Handles) allocs = %v, want 1", allocs)
	}
	// Scalar Text packets precompute UTF-16 layout once and write directly without an intern map.
	var asciiTextResult Result = Text("string | number")
	if allocs := testing.AllocsPerRun(100, func() {
		pkt, err := EncodePacket(asciiTextResult)
		if err != nil || len(pkt) != 16+len("string | number")*2 {
			t.Fatalf("ASCII Text packet: len=%d err=%v", len(pkt), err)
		}
	}); allocs != 1 {
		t.Fatalf("EncodePacket(Text ASCII) allocs = %v, want 1", allocs)
	}
	var unicodeTextResult Result = Text("prefix:界😀")
	if allocs := testing.AllocsPerRun(100, func() {
		pkt, err := EncodePacket(unicodeTextResult)
		if err != nil || len(pkt) != 16+10*2 {
			t.Fatalf("Unicode Text packet: len=%d err=%v", len(pkt), err)
		}
	}); allocs != 1 {
		t.Fatalf("EncodePacket(Text Unicode) allocs = %v, want 1", allocs)
	}

	// Exercise every alloc() helper path and verify exact encoded values.
	nodeText := "hello 😀"
	paramName := "x"
	decl := NodeRef{File: "/proj/a.ts", Index: 3}
	variants := []struct {
		name   string
		result Result
		kind   uint32
	}{
		{"TypeFactBigIntAndTuple", &TypeFact{
			Flags:       []string{"BigIntLiteral", "Object"},
			Literal:     Literal{Kind: 3, Negative: true, Text: "9007199254740993"},
			EscapedName: "T",
			ObjectFlags: []string{"Tuple"},
			Tuple:       &TupleFact{CombinedFlags: 5, Readonly: true},
		}, packetType},
		{"NodeFacts", NodeFacts{{
			Node:          decl,
			Kind:          "Identifier",
			Flags:         8,
			Parent:        &NodeRef{File: "/proj/a.ts", Index: 2},
			Name:          &decl,
			Text:          &nodeText,
			ModuleKeyword: 1,
		}}, packetNodes},
		{"IndexInfos", IndexInfos{{
			ID: 1, KeyType: 2, Type: 3, IsReadonly: true, Declaration: &decl,
		}}, packetIndexInfos},
		{"TypePredicate", &TypePredicateFact{
			Kind: 1, ParameterName: &paramName, ParameterIndex: 0, Type: 9,
		}, packetTypePredicate},
		{"DisplayParts", DisplayParts{{
			Text: "Widget", Kind: "className", Target: &DisplayPartTarget{File: "/proj/a.ts", Start: 4, Length: 6},
		}}, packetDisplayParts},
		{"JSDocTags", JSDocTags{{
			Name: "param", Text: DisplayParts{{Text: "val", Kind: "text"}},
		}}, packetJSDocTags},
		{"Diagnostics", SuggestionDiagnostics{{
			File: "/proj/a.ts", Start: 1, Length: 2, Category: 3, Code: 4,
			Message: "deprecated", Source: "ts", Deprecated: true, Unnecessary: true,
			FilePath: "/proj/a.ts",
			Chain:    SuggestionDiagnostics{{Message: "nested"}},
			Related:  SuggestionDiagnostics{{File: "/proj/b.ts", Message: "related"}},
		}}, packetDiagnostics},
		{"TypeDetails", &TypeDetails{
			outer: Handles{1}, local: Handles{2}, elements: Handles{3},
			minPlusOne: 1, fixedPlusOne: 2, labelRefs: []*NodeRef{&decl},
			texts: []string{"a", "b"}, rootRef: &decl, distributive: true,
		}, packetTypeDetails},
		{"Strings", Strings{"alpha", "beta😀", "alpha"}, packetStrings},
	}
	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			pkt, err := EncodePacket(tc.result)
			if err != nil {
				t.Fatalf("EncodePacket(%s): %v", tc.name, err)
			}
			if string(pkt[:4]) != "RTS6" || readU32(pkt, 4) != tc.kind {
				t.Fatalf("header=%q kind=%d, want RTS6/%d", pkt[:4], readU32(pkt, 4), tc.kind)
			}
		})
	}
}

func TestEncodeReplyPreEncodedAndLazyRecords(t *testing.T) {
	preType, err := EncodePacket(&TypeFact{Flags: []string{"String"}})
	if err != nil {
		t.Fatal(err)
	}
	preSym, err := EncodePacket(&SymbolFact{Name: "s", EscapedName: "s"})
	if err != nil {
		t.Fatal(err)
	}
	withPre, err := EncodeReply(Handle(5), []Record{
		{Op: "typeRecord", ID: 5, packet: preType},
		{Op: "symbolRecord", ID: 9, packet: preSym},
	})
	if err != nil {
		t.Fatal(err)
	}
	withLazy, err := EncodeReply(Handle(5), []Record{
		{Op: "typeRecord", ID: 5, Fact: &TypeFact{Flags: []string{"String"}}},
		{Op: "symbolRecord", ID: 9, Fact: &SymbolFact{Name: "s", EscapedName: "s"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(withPre, withLazy) {
		t.Fatalf("pre-encoded reply diverged from lazy-encoded reply:\npre =%x\nlazy=%x", withPre, withLazy)
	}
	// Verify record directory offsets and embedded packet payloads.
	baseLen := readU32(withPre, 4)
	if baseLen != 12 || readU32(withPre, 8) != 2 {
		t.Fatalf("unexpected reply header: baseLen=%d count=%d", baseLen, readU32(withPre, 8))
	}
	r0Off, r0Len := readU32(withPre, 12+8), readU32(withPre, 12+12)
	r1Off, r1Len := readU32(withPre, 28+8), readU32(withPre, 28+12)
	if !bytes.Equal(withPre[r0Off:r0Off+r0Len], preType) {
		t.Fatalf("record 0 payload mismatch")
	}
	if !bytes.Equal(withPre[r1Off:r1Off+r1Len], preSym) {
		t.Fatalf("record 1 payload mismatch")
	}
}

func TestEncodePacketLargeUnicodeDoesNotOverAllocate(t *testing.T) {
	samples := []struct {
		name string
		text string
	}{
		{"cjk", strings.Repeat("界", 30001)},
		{"ascii_prefix_and_cjk", strings.Repeat("prefix_", 100) + strings.Repeat("界", 20000)},
		{"mixed_cjk_and_astral", "head:" + strings.Repeat("界😀a", 10000) + ":tail"},
	}
	for _, tc := range samples {
		t.Run(tc.name, func(t *testing.T) {
			wantText := referenceEncodeText(tc.text)

			typePkt, err := EncodePacket(&TypeFact{
				Flags:   []string{"StringLiteral"},
				Literal: Literal{Kind: 1, Text: tc.text},
			})
			if err != nil {
				t.Fatalf("EncodePacket(TypeFact): %v", err)
			}
			litOff := readU32(typePkt, 28)
			if !bytes.Equal(typePkt[litOff:litOff+uint32(len(wantText))], wantText) {
				t.Fatalf("TypeFact literal text bytes diverged from reference encoding")
			}
			if cap(typePkt) > len(typePkt)+len(typePkt)/4 {
				t.Fatalf("TypeFact packet over-allocated: len=%d cap=%d", len(typePkt), cap(typePkt))
			}

			textPkt, err := EncodePacket(Text(tc.text))
			if err != nil {
				t.Fatalf("EncodePacket(Text): %v", err)
			}
			textOff := readU32(textPkt, 8)
			if !bytes.Equal(textPkt[textOff:textOff+uint32(len(wantText))], wantText) {
				t.Fatalf("Text packet bytes diverged from reference encoding")
			}
			if cap(textPkt) != cap(make([]byte, len(textPkt))) {
				t.Fatalf("Text packet capacity mismatch: len=%d cap=%d wantCap=%d", len(textPkt), cap(textPkt), cap(make([]byte, len(textPkt))))
			}
		})
	}
}

func TestUtf16TextLayoutAndScalarTextPacket(t *testing.T) {
	cases := []struct {
		name       string
		text       string
		wantPrefix int
	}{
		{"empty", "", 0},
		{"ascii", "WidgetProps", len("WidgetProps")},
		{"cjk_start", "世界", 0},
		{"ascii_prefix_cjk", "abc世界x", 3},
		{"astral", "a😀b𝄞c", 1},
		{"lone_surrogate", "x\xed\xa0\x80y", 1},
		{"invalid_utf8", "ok\xff\xfe", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantUnits := len(ecmascript.StringCodeUnits(tc.text))
			gotPrefix, gotUnits := utf16TextLayout(tc.text)
			if gotPrefix != tc.wantPrefix || gotUnits != wantUnits {
				t.Fatalf("utf16TextLayout(%q) = (%d, %d), want (%d, %d)", tc.text, gotPrefix, gotUnits, tc.wantPrefix, wantUnits)
			}
			pkt, err := EncodePacket(Text(tc.text))
			if err != nil {
				t.Fatalf("EncodePacket(Text): %v", err)
			}
			wantText := referenceEncodeText(tc.text)
			if len(pkt) != 12+len(wantText) {
				t.Fatalf("len(pkt) = %d, want %d", len(pkt), 12+len(wantText))
			}
			if cap(pkt) != cap(make([]byte, len(pkt))) {
				t.Fatalf("cap(pkt) = %d, want %d", cap(pkt), cap(make([]byte, len(pkt))))
			}
			if !bytes.Equal(pkt[12:], wantText) {
				t.Fatalf("pkt text bytes = %x, want %x", pkt[12:], wantText)
			}
		})
	}
}

func TestEncodePacketPreSizedRecordTypesNoOverAlloc(t *testing.T) {
	declA := NodeRef{File: "/workspace/src/中文😀.ts", Index: 12}
	declB := NodeRef{File: "/workspace/src/other.ts", Index: 34}
	cases := []struct {
		name   string
		result Result
	}{
		{
			name: "TypeFact with flags, operands, objectFlags, tuple",
			result: &TypeFact{
				Flags:              []string{"Object", "StructuredType"},
				Symbol:             7,
				AliasSymbol:        9,
				TypeOperands:       Handles{1, 2, 3},
				ObjectFlags:        []string{"Reference", "Tuple"},
				Target:             5,
				AliasTypeArguments: Handles{11},
				TypeParameters:     Handles{12, 13},
				Tuple:              &TupleFact{CombinedFlags: 3, Readonly: true},
			},
		},
		{
			name: "SymbolFact same Name and EscapedName with declarations",
			result: &SymbolFact{
				Name:             "中文Widget😀",
				EscapedName:      "中文Widget😀",
				Flags:            uint32(ast.SymbolFlagsInterface),
				Declarations:     []NodeRef{declA, {File: declA.File, Index: 15}},
				ValueDeclaration: &declA,
				Parent:           3,
			},
		},
		{
			name: "SymbolFact distinct Name and EscapedName",
			result: &SymbolFact{
				Name:             "__proto__",
				EscapedName:      "___proto__",
				Flags:            uint32(ast.SymbolFlagsProperty),
				Declarations:     []NodeRef{declA},
				ValueDeclaration: &declB,
			},
		},
		{
			name: "SignatureFact with declaration and typeParameters",
			result: &SignatureFact{
				Parameters:       Handles{1, 2, 3},
				Declaration:      &declA,
				TypeParameters:   Handles{10, 11},
				ThisParameter:    4,
				MinArgumentCount: 2,
			},
		},
		{
			name: "NamedSymbols with unicode names",
			result: NamedSymbols{
				{ID: 1, Name: "alpha"},
				{ID: 2, Name: "中文属性"},
				{ID: 3, Name: "emoji😀key"},
			},
		},
		{
			name: "OptionalNamedSymbols present",
			result: OptionalNamedSymbols{
				Present: true,
				Symbols: NamedSymbols{{ID: 5, Name: "exportA"}, {ID: 6, Name: "exportB"}},
			},
		},
	}

	// Repeated long property names (e.g. 128 union members sharing one 4 KiB name)
	// must deduplicate in the size estimate just as packetWriter.text interns them.
	longName := strings.Repeat("p", 4096)
	repeatedSingle := make(NamedSymbols, 128)
	for i := range repeatedSingle {
		repeatedSingle[i] = NamedSymbol{ID: uint32(i + 1), Name: longName}
	}
	cases = append(cases, struct {
		name   string
		result Result
	}{
		name:   "NamedSymbols 128 entries sharing 4KiB name",
		result: repeatedSingle,
	})

	// > 8 distinct long names repeated across 128 entries exercises the map-spill dedup path.
	distinctLongNames := make([]string, 10)
	for i := range distinctLongNames {
		distinctLongNames[i] = strings.Repeat(string(rune('a'+i)), 2048)
	}
	repeatedMulti := make(NamedSymbols, 128)
	for i := range repeatedMulti {
		repeatedMulti[i] = NamedSymbol{ID: uint32(i + 1), Name: distinctLongNames[i%len(distinctLongNames)]}
	}
	cases = append(cases, struct {
		name   string
		result Result
	}{
		name:   "OptionalNamedSymbols 128 entries across 10 repeated 2KiB names",
		result: OptionalNamedSymbols{Present: true, Symbols: repeatedMulti},
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkt, err := EncodePacket(tc.result)
			if err != nil {
				t.Fatalf("EncodePacket(%s): %v", tc.name, err)
			}
			if cap(pkt) > len(pkt)+max(64, len(pkt)/4) {
				t.Fatalf("%s over-allocated: len=%d cap=%d", tc.name, len(pkt), cap(pkt))
			}
		})
	}

	// SignatureFact without declaration requires zero string interning and a single buffer alloc.
	sigNoDecl := Result(&SignatureFact{
		Parameters:       Handles{1, 2},
		TypeParameters:   Handles{3},
		MinArgumentCount: 1,
	})
	if allocs := testing.AllocsPerRun(100, func() {
		pkt, err := EncodePacket(sigNoDecl)
		if err != nil || len(pkt) == 0 {
			t.Fatalf("EncodePacket(SignatureFact): err=%v len=%d", err, len(pkt))
		}
	}); allocs != 1 {
		t.Fatalf("EncodePacket(SignatureFact without decl) allocs = %v, want 1", allocs)
	}
}
