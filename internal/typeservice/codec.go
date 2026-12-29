// Package typeservice exposes caller-owned checker sessions without selecting
// projects or executing rules.
package typeservice

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/api/encoder"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func prepareGeneratedSyntax(tree []byte, nodes []*ast.Node, parseNodes []*ast.Node, enclosing *ast.SourceFile) {
	records := tree[binary.LittleEndian.Uint32(tree[encoder.HeaderOffsetNodes:]):]
	posMaps := make(map[*ast.SourceFile]*ast.PositionMap)
	for index := 1; index < len(nodes); index++ {
		offset := index * encoder.NodeSize
		if offset+encoder.NodeSize > len(records) {
			break
		}
		var file *ast.SourceFile
		if index < len(parseNodes) && parseNodes[index] != nil {
			file = ast.GetSourceFileOfNode(parseNodes[index])
		}
		if file == nil && nodes[index] != nil {
			file = ast.GetSourceFileOfNode(nodes[index])
		}
		if file == nil {
			file = enclosing
		}
		if file == nil {
			continue
		}
		positions, ok := posMaps[file]
		if !ok {
			positions = file.GetPositionMap()
			posMaps[file] = positions
		}
		if positions.IsAsciiOnly() {
			continue
		}
		for _, field := range [...]int{encoder.NodeOffsetPos, encoder.NodeOffsetEnd} {
			data := records[offset+field:]
			pos := int32(binary.LittleEndian.Uint32(data))
			if pos < 0 {
				continue
			}
			binary.LittleEndian.PutUint32(data, uint32(positions.UTF8ToUTF16(int(pos))))
		}
	}
}

const (
	packetHandle uint32 = iota + 1
	packetBoolean
	packetText
	packetHandles
	packetType
	packetSymbol
	packetSignature
	packetNodes
	packetIndexInfos
	packetTypePredicate
	packetNamedSymbols
	packetDisplayParts
	packetJSDocTags
	packetTypeNode
	packetDiagnostics
	packetLiteral
	packetStrings
	packetTypeDetails
	packetOptionalNamedSymbols
	packetOptionalIndexInfos
)

const (
	recordTagType      uint8 = 1
	recordTagSymbol    uint8 = 2
	recordTagSignature uint8 = 3

	// packetNonCacheableBit marks an RTS6 packet whose underlying checker fact
	// may mutate later in the same Session (e.g. transient merged symbols or
	// context-sensitive signatures). Downstream JS caches must not retain it.
	packetNonCacheableBit uint32 = 1 << 31
)

func recordTag(op Operation) uint8 {
	switch op {
	case "typeRecord":
		return recordTagType
	case "symbolRecord":
		return recordTagSymbol
	case "signatureRecord":
		return recordTagSignature
	default:
		return 0
	}
}

func markPacketNonCacheable(packet []byte) {
	if len(packet) >= 8 && string(packet[:4]) == "RTS6" {
		kind := binary.LittleEndian.Uint32(packet[4:8])
		binary.LittleEndian.PutUint32(packet[4:8], kind|packetNonCacheableBit)
	}
}

// EncodePacket has a finite record layout: header/kind, fixed fields, then
// offset-addressed lists and an interned UTF-16 string pool. No arbitrary map,
// recursive value graph, reflection, or Go pointer enters a packet.
func EncodePacket(result Result) ([]byte, error) {
	var kind, words uint32
	switch result.(type) {
	case Handle:
		kind, words = packetHandle, 1
	case Boolean:
		kind, words = packetBoolean, 1
	case Text:
		kind, words = packetText, 1
	case Handles:
		kind, words = packetHandles, 1
	case *TypeFact:
		kind, words = packetType, 13
	case *SymbolFact:
		kind, words = packetSymbol, 7
	case *SignatureFact:
		kind, words = packetSignature, 5
	case NodeFacts:
		kind, words = packetNodes, 1
	case IndexInfos:
		kind, words = packetIndexInfos, 1
	case *TypePredicateFact:
		kind, words = packetTypePredicate, 4
	case NamedSymbols:
		kind, words = packetNamedSymbols, 1
	case DisplayParts:
		kind, words = packetDisplayParts, 1
	case JSDocTags:
		kind, words = packetJSDocTags, 1
	case *EncodedTypeNode:
		kind, words = packetTypeNode, 3
	case SuggestionDiagnostics:
		kind, words = packetDiagnostics, 1
	case Literal:
		kind, words = packetLiteral, 3
	case Strings:
		kind, words = packetStrings, 1
	case *TypeDetails:
		kind, words = packetTypeDetails, 15
	case OptionalNamedSymbols:
		kind, words = packetOptionalNamedSymbols, 1
	case OptionalIndexInfos:
		kind, words = packetOptionalIndexInfos, 1
	default:
		return nil, errors.New("unsupported semantic fact")
	}
	var textASCIIPrefix, textUnitCount int
	headerBytes := int(8 + words*4)
	initialCap := headerBytes
	switch fact := result.(type) {
	case Text:
		textASCIIPrefix, textUnitCount = utf16TextLayout(string(fact))
		initialCap += 4 + textUnitCount*2
	case Handles:
		initialCap += 4 + len(fact)*4
	case *TypeFact:
		initialCap += estimateTypeFactBytes(fact)
	case *SymbolFact:
		initialCap += estimateSymbolFactBytes(fact)
	case *SignatureFact:
		initialCap += estimateSignatureFactBytes(fact)
	case NamedSymbols:
		initialCap += estimateNamedSymbolsBytes(fact)
	case OptionalNamedSymbols:
		if fact.Present {
			initialCap += estimateNamedSymbolsBytes(fact.Symbols)
		}
	case *EncodedTypeNode:
		initialCap += len(fact.tree)
	}
	w := packetWriter{data: make([]byte, headerBytes, initialCap)}
	copy(w.data, "RTS6")
	w.put(4, kind)
	switch fact := result.(type) {
	case Handle:
		w.put(8, uint32(fact))
	case Boolean:
		if fact {
			w.put(8, 1)
		}
	case Text:
		w.put(8, w.textPrecomputed(string(fact), textASCIIPrefix, textUnitCount))
	case Handles:
		if fact == nil {
			fact = Handles{}
		}
		w.put(8, w.ids(fact))
	case Strings:
		ids := make([]uint32, len(fact))
		for i, value := range fact {
			ids[i] = w.text(value)
		}
		w.put(8, w.ids(ids))
	case Literal:
		w.put(8, fact.Kind)
		switch fact.Kind {
		case 1:
			w.put(12, w.text(fact.Text))
		case 2:
			binary.LittleEndian.PutUint64(w.data[12:], math.Float64bits(fact.Number))
		}
	case *TypeDetails:
		w.put(8, w.ids(fact.outer))
		w.put(12, w.ids(fact.local))
		w.put(16, w.ids(fact.elements))
		w.put(20, fact.minPlusOne)
		w.put(24, fact.fixedPlusOne)
		w.put(28, w.nodeList(fact.labelRefs))
		if fact.texts != nil {
			ids := make([]uint32, len(fact.texts))
			for i, v := range fact.texts {
				ids[i] = w.text(v)
			}
			w.put(32, w.ids(ids))
		}
		w.put(36, w.node(fact.rootRef))
		w.put(40, fact.rootCheck)
		w.put(44, fact.rootExtends)
		w.put(48, fact.rootAlias)
		if fact.distributive {
			w.put(52, 1)
		}
		w.put(56, w.ids(fact.infer))
		w.put(60, w.ids(fact.rootOuter))
		w.put(64, w.ids(fact.rootArguments))
	case *TypeFact:
		var flagBuf [8]uint32
		flags := flagBuf[:0]
		if len(fact.Flags) > len(flagBuf) {
			flags = make([]uint32, 0, len(fact.Flags))
		}
		for _, flag := range fact.Flags {
			flags = append(flags, w.text(flag))
		}
		w.put(8, w.ids(flags))
		w.put(12, fact.Symbol)
		w.put(16, fact.AliasSymbol)
		if fact.IntrinsicName != "" {
			w.put(20, w.text(fact.IntrinsicName))
		}
		w.put(24, fact.Literal.Kind)
		switch fact.Literal.Kind {
		case 1:
			w.put(28, w.text(fact.Literal.Text))
		case 2:
			offset := uint32(len(w.data))
			w.data = binary.LittleEndian.AppendUint64(w.data, math.Float64bits(fact.Literal.Number))
			w.put(28, offset)
		case 3:
			offset := w.alloc(8)
			if fact.Literal.Negative {
				w.put(offset, 1)
			}
			w.put(offset+4, w.text(fact.Literal.Text))
			w.put(28, offset)
		}
		w.put(32, w.ids(fact.TypeOperands))
		if fact.EscapedName != "" {
			w.put(36, w.text(fact.EscapedName))
		}
		if fact.ObjectFlags != nil {
			objFlags := flagBuf[:0]
			if len(fact.ObjectFlags) > len(flagBuf) {
				objFlags = make([]uint32, 0, len(fact.ObjectFlags))
			}
			for _, flag := range fact.ObjectFlags {
				objFlags = append(objFlags, w.text(flag))
			}
			w.put(40, w.ids(objFlags))
		}
		w.put(44, fact.Target)
		w.put(48, w.ids(fact.AliasTypeArguments))
		w.put(52, w.ids(fact.TypeParameters))
		if fact.Tuple != nil {
			offset := w.alloc(8)
			w.put(offset, fact.Tuple.CombinedFlags)
			if fact.Tuple.Readonly {
				w.put(offset+4, 1)
			}
			w.put(56, offset)
		}
	case *SymbolFact:
		w.put(8, w.text(fact.Name))
		w.put(12, w.text(fact.EscapedName))
		w.put(16, fact.Flags)
		if fact.Declarations != nil {
			offset := w.alloc(4 + len(fact.Declarations)*8)
			w.put(offset, uint32(len(fact.Declarations)))
			for i, node := range fact.Declarations {
				at := offset + 4 + uint32(i)*8
				w.put(at, w.text(node.File))
				w.put(at+4, node.Index)
			}
			w.put(20, offset)
		}
		w.put(24, w.node(fact.ValueDeclaration))
		if fact.Flags&uint32(ast.SymbolFlagsTransient) != 0 {
			w.put(28, fact.CheckFlags+1)
		}
		w.put(32, fact.Parent)
	case *EncodedTypeNode:
		w.put(8, uint32(len(fact.tree)))
		w.data = append(w.data, fact.tree...)
		w.put(12, w.nodeList(fact.origins))
		w.put(16, w.ids(fact.emitFlags))
	case SuggestionDiagnostics:
		w.put(8, w.diagnostics(fact))
	case NodeFacts:
		offset := w.alloc(4 + len(fact)*28)
		w.put(offset, uint32(len(fact)))
		for i, node := range fact {
			at := offset + 4 + uint32(i)*28
			w.put(at, w.node(&node.Node))
			w.put(at+4, w.text(node.Kind))
			w.put(at+8, node.Flags)
			w.put(at+12, w.node(node.Parent))
			w.put(at+16, w.node(node.Name))
			if node.Text != nil {
				w.put(at+20, w.text(*node.Text))
			}
			w.put(at+24, node.ModuleKeyword)
		}
		w.put(8, offset)
	case *SignatureFact:
		params := fact.Parameters
		if params == nil {
			params = Handles{}
		}
		w.put(8, w.ids(params))
		w.put(12, w.node(fact.Declaration))
		w.put(16, w.ids(fact.TypeParameters))
		w.put(20, fact.ThisParameter)
		w.put(24, uint32(fact.MinArgumentCount))
	case IndexInfos:
		w.put(8, w.indexInfos(fact))
	case OptionalIndexInfos:
		if fact.Present {
			w.put(8, w.indexInfos(fact.Infos))
		}
	case *TypePredicateFact:
		if fact != nil {
			w.put(8, fact.Kind+1)
			if fact.ParameterName != nil {
				w.put(12, w.text(*fact.ParameterName))
				w.put(16, uint32(fact.ParameterIndex))
			}
			w.put(20, fact.Type)
		}
	case NamedSymbols:
		w.put(8, w.namedSymbols(fact))
	case OptionalNamedSymbols:
		if fact.Present {
			w.put(8, w.namedSymbols(fact.Symbols))
		}
	case DisplayParts:
		w.put(8, w.displayParts(fact))
	case JSDocTags:
		offset := w.alloc(4 + len(fact)*8)
		w.put(offset, uint32(len(fact)))
		for i, tag := range fact {
			at := offset + 4 + uint32(i)*8
			w.put(at, w.text(tag.Name))
			w.put(at+4, w.displayParts(tag.Text))
		}
		w.put(8, offset)
	}
	if uint64(len(w.data)) > math.MaxUint32 {
		return nil, errors.New("semantic fact exceeds packet limit")
	}
	return w.data, nil
}

type packetWriter struct {
	data    []byte
	strings map[string]uint32
}

func (w *packetWriter) alloc(n int) uint32 {
	oldLen := len(w.data)
	w.data = slices.Grow(w.data, n)
	newLen := oldLen + n
	clear(w.data[oldLen:newLen])
	w.data = w.data[:newLen]
	return uint32(oldLen)
}

func (w *packetWriter) namedSymbols(symbols NamedSymbols) uint32 {
	offset := w.alloc(4 + len(symbols)*8)
	w.put(offset, uint32(len(symbols)))
	for i, symbol := range symbols {
		at := offset + 4 + uint32(i)*8
		w.put(at, symbol.ID)
		w.put(at+4, w.text(symbol.Name))
	}
	return offset
}

func (w *packetWriter) indexInfos(infos IndexInfos) uint32 {
	offset := w.alloc(4 + len(infos)*20)
	w.put(offset, uint32(len(infos)))
	for i, info := range infos {
		at := offset + 4 + uint32(i)*20
		w.put(at, info.ID)
		w.put(at+4, info.KeyType)
		w.put(at+8, info.Type)
		if info.IsReadonly {
			w.put(at+12, 1)
		}
		w.put(at+16, w.node(info.Declaration))
	}
	return offset
}

func (w *packetWriter) diagnostics(facts SuggestionDiagnostics) uint32 {
	if len(facts) == 0 {
		return 0
	}
	at := w.alloc(4 + 44*len(facts))
	w.put(at, uint32(len(facts)))
	for i, d := range facts {
		pos := at + 4 + uint32(i)*44
		if d.File != "" {
			w.put(pos, w.text(d.File))
		}
		w.put(pos+4, d.Start)
		w.put(pos+8, d.Length)
		w.put(pos+12, d.Category)
		w.put(pos+16, d.Code)
		w.put(pos+20, w.text(d.Message))
		if d.Source != "" {
			w.put(pos+24, w.text(d.Source))
		}
		var flags uint32
		if d.Deprecated {
			flags |= 1
		}
		if d.Unnecessary {
			flags |= 2
		}
		w.put(pos+28, flags)
		w.put(pos+32, w.diagnostics(d.Chain))
		w.put(pos+36, w.diagnostics(d.Related))
		if d.FilePath != "" {
			w.put(pos+40, w.text(d.FilePath))
		}
	}
	return at
}

func (w *packetWriter) put(at, value uint32) { binary.LittleEndian.PutUint32(w.data[at:], value) }

func utf16TextLayout(s string) (asciiPrefix, unitCount int) {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return i, i + ecmascript.StringCodeUnitCount(s[i:])
		}
	}
	return len(s), len(s)
}

func utf16EncodedSize(s string) int {
	_, unitCount := utf16TextLayout(s)
	return 4 + unitCount*2
}

func estimateTypeFactBytes(fact *TypeFact) int {
	n := 4 + len(fact.Flags)*4
	for _, flag := range fact.Flags {
		n += 4 + len(flag)*2
	}
	if fact.IntrinsicName != "" {
		n += utf16EncodedSize(fact.IntrinsicName)
	}
	switch fact.Literal.Kind {
	case 1:
		n += utf16EncodedSize(fact.Literal.Text)
	case 2:
		n += 8
	case 3:
		n += 8 + 4 + len(fact.Literal.Text)*2
	}
	if fact.TypeOperands != nil {
		n += 4 + len(fact.TypeOperands)*4
	}
	if fact.EscapedName != "" {
		n += utf16EncodedSize(fact.EscapedName)
	}
	if fact.ObjectFlags != nil {
		n += 4 + len(fact.ObjectFlags)*4
		for _, flag := range fact.ObjectFlags {
			n += 4 + len(flag)*2
		}
	}
	if fact.AliasTypeArguments != nil {
		n += 4 + len(fact.AliasTypeArguments)*4
	}
	if fact.TypeParameters != nil {
		n += 4 + len(fact.TypeParameters)*4
	}
	if fact.Tuple != nil {
		n += 8
	}
	return n
}

func estimateSymbolFactBytes(fact *SymbolFact) int {
	n := utf16EncodedSize(fact.Name)
	if fact.EscapedName != fact.Name {
		n += utf16EncodedSize(fact.EscapedName)
	}
	var firstDeclFile string
	if fact.Declarations != nil {
		n += 4 + len(fact.Declarations)*8
		if len(fact.Declarations) > 0 {
			firstDeclFile = fact.Declarations[0].File
			if firstDeclFile != fact.Name && firstDeclFile != fact.EscapedName {
				n += utf16EncodedSize(firstDeclFile)
			}
		}
	}
	if fact.ValueDeclaration != nil {
		n += 8
		vf := fact.ValueDeclaration.File
		if vf != firstDeclFile && vf != fact.Name && vf != fact.EscapedName {
			n += utf16EncodedSize(vf)
		}
	}
	return n
}

func estimateSignatureFactBytes(fact *SignatureFact) int {
	n := 4 + len(fact.Parameters)*4
	if fact.Declaration != nil {
		n += 8 + utf16EncodedSize(fact.Declaration.File)
	}
	if fact.TypeParameters != nil {
		n += 4 + len(fact.TypeParameters)*4
	}
	return n
}

func estimateNamedSymbolsBytes(symbols NamedSymbols) int {
	n := 4 + len(symbols)*8
	var seenInline [8]string
	seenLen := 0
	var seen map[string]struct{}
	for _, sym := range symbols {
		if seen != nil {
			if _, ok := seen[sym.Name]; ok {
				continue
			}
			seen[sym.Name] = struct{}{}
		} else {
			dup := false
			for i := range seenLen {
				if seenInline[i] == sym.Name {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			if seenLen < len(seenInline) {
				seenInline[seenLen] = sym.Name
				seenLen++
			} else {
				seen = make(map[string]struct{}, len(symbols))
				for _, name := range seenInline {
					seen[name] = struct{}{}
				}
				seen[sym.Name] = struct{}{}
			}
		}
		n += utf16EncodedSize(sym.Name)
	}
	return n
}

func (w *packetWriter) text(text string) uint32 {
	if w.strings != nil {
		if offset, ok := w.strings[text]; ok {
			return offset
		}
	}
	asciiPrefix, unitCount := utf16TextLayout(text)
	offset := w.textPrecomputed(text, asciiPrefix, unitCount)
	if w.strings == nil {
		w.strings = make(map[string]uint32, 4)
	}
	w.strings[text] = offset
	return offset
}

// textPrecomputed appends a UTF-16LE string using a layout already measured by
// utf16TextLayout. It does not update w.strings; callers encoding multi-string
// packets go through text.
func (w *packetWriter) textPrecomputed(text string, asciiPrefix, unitCount int) uint32 {
	offset := uint32(len(w.data))
	w.data = slices.Grow(w.data, 4+unitCount*2)
	start := len(w.data)
	w.data = w.data[:start+4+unitCount*2]
	dst := w.data[start : start+4+unitCount*2]
	binary.LittleEndian.PutUint32(dst, uint32(unitCount))
	out := dst[4:]
	if asciiPrefix > 0 {
		asciiOut := out[:asciiPrefix*2]
		asciiText := text[:asciiPrefix]
		for i := range asciiPrefix {
			asciiOut[i*2+1] = 0
			asciiOut[i*2] = asciiText[i]
		}
	}
	if asciiPrefix < len(text) {
		pos := asciiPrefix * 2
		for i := asciiPrefix; i < len(text); {
			if text[i] < utf8.RuneSelf {
				out[pos+1] = 0
				out[pos] = text[i]
				pos += 2
				i++
				continue
			}
			r, size := ecmascript.DecodeStringRune(text[i:])
			if r > 0xFFFF {
				high, low := utf16.EncodeRune(r)
				binary.LittleEndian.PutUint16(out[pos:], uint16(high))
				binary.LittleEndian.PutUint16(out[pos+2:], uint16(low))
				pos += 4
			} else {
				binary.LittleEndian.PutUint16(out[pos:], uint16(r))
				pos += 2
			}
			i += size
		}
	}
	return offset
}

func (w *packetWriter) ids(ids []uint32) uint32 {
	if ids == nil {
		return 0
	}
	offset := uint32(len(w.data))
	w.data = slices.Grow(w.data, 4+len(ids)*4)
	w.data = binary.LittleEndian.AppendUint32(w.data, uint32(len(ids)))
	for _, id := range ids {
		w.data = binary.LittleEndian.AppendUint32(w.data, id)
	}
	return offset
}

func (w *packetWriter) displayParts(parts DisplayParts) uint32 {
	if parts == nil {
		return 0
	}
	offset := w.alloc(4 + len(parts)*12)
	w.put(offset, uint32(len(parts)))
	for i, part := range parts {
		at := offset + 4 + uint32(i)*12
		w.put(at, w.text(part.Text))
		w.put(at+4, w.text(part.Kind))
		if target := part.Target; target != nil {
			span := w.alloc(12)
			w.put(span, w.text(target.File))
			w.put(span+4, target.Start)
			w.put(span+8, target.Length)
			w.put(at+8, span)
		}
	}
	return offset
}

func (w *packetWriter) nodeList(nodes []*NodeRef) uint32 {
	if nodes == nil {
		return 0
	}
	ids := make([]uint32, len(nodes))
	for i, n := range nodes {
		ids[i] = w.node(n)
	}
	return w.ids(ids)
}

func (w *packetWriter) node(node *NodeRef) uint32 {
	if node == nil {
		return 0
	}
	offset := w.alloc(8)
	w.put(offset, w.text(node.File))
	w.put(offset+4, node.Index)
	return offset
}

// EncodeReply keeps direct immutable object records beside the scalar answer.
// Packet slices use independent offset origins and can be retained or evicted
// separately by the worker. No recursive graph or shared native pointer exists.
func EncodeReply(result Result, records []Record) ([]byte, error) {
	packet, err := EncodePacket(result)
	if err != nil || len(records) == 0 {
		return packet, err
	}
	if uint64(len(packet)) > math.MaxUint32 || uint64(len(records)) > math.MaxUint32 {
		return nil, errors.New("semantic reply exceeds packet limit")
	}
	headerLen := 12 + uint64(len(records))*16
	totalSize := headerLen + uint64(len(packet))
	if headerLen > math.MaxUint32 || totalSize > math.MaxUint32 {
		return nil, errors.New("semantic reply exceeds packet limit")
	}
	for i := range records {
		pktLen := uint64(len(records[i].packet))
		if pktLen > math.MaxUint32 || totalSize+pktLen > math.MaxUint32 {
			return nil, errors.New("semantic reply exceeds packet limit")
		}
		totalSize += pktLen
	}
	data := make([]byte, int(headerLen), int(totalSize))
	copy(data, "RTB1")
	binary.LittleEndian.PutUint32(data[4:], uint32(len(packet)))
	binary.LittleEndian.PutUint32(data[8:], uint32(len(records)))
	data = append(data, packet...)
	for i, record := range records {
		encoded := record.packet
		if encoded == nil {
			var err error
			encoded, err = EncodePacket(record.Fact)
			if err != nil {
				return nil, err
			}
		}
		if uint64(len(encoded)) > math.MaxUint32 || uint64(len(data))+uint64(len(encoded)) > math.MaxUint32 {
			return nil, errors.New("semantic reply exceeds packet limit")
		}
		at := 12 + i*16
		tag := recordTag(record.Op)
		if tag == 0 {
			return nil, errors.New("invalid supplemental fact")
		}
		binary.LittleEndian.PutUint32(data[at:], uint32(tag))
		binary.LittleEndian.PutUint32(data[at+4:], record.ID)
		binary.LittleEndian.PutUint32(data[at+8:], uint32(len(data)))
		binary.LittleEndian.PutUint32(data[at+12:], uint32(len(encoded)))
		data = append(data, encoded...)
	}
	return data, nil
}
