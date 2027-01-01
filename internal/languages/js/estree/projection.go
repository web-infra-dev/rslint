// Package estree projects an existing Program SourceFile into either a binary
// ESTree wire frame (for JavaScript plugins) or a scoped read-only in-memory
// Tree (for ESTree selector evaluation). It owns no parser, filesystem,
// configuration, checker, transport, or rule execution.
package estree

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

const (
	headerSize                      = 40
	frameFlagHasBOM          uint32 = 1 << 0
	frameFlagStrictPostOrder uint32 = 1 << 1
	tagShift                        = 29
	payloadMask                     = 1<<tagShift - 1
	tagNull                  uint32 = 0
	tagNode                  uint32 = 1
	tagList                  uint32 = 2
	tagString                uint32 = 3
	tagFalse                 uint32 = 4
	tagTrue                  uint32 = 5
	tagNumber                uint32 = 6
	tagUndefined             uint32 = 7
)

const (
	// Frame lengths and offsets are uint32; slice lengths must also fit int.
	maxWireFrameSize = min(math.MaxUint32, math.MaxInt)
	// Bound speculative reservations, not the size of accepted frames.
	maxInitialFrameBytes = 64 << 20
)

type nodeRecord struct {
	typeID                 uint16
	start, end, valueStart uint32
}
type estreeProjector struct {
	ctx              context.Context
	file             *ast.SourceFile
	text             string
	sourceType       string
	isJS             bool
	treeMode         bool
	originsOnly      bool
	needTokens       bool
	offsets          utf16Offsets
	nodes            []nodeRecord
	values, lists    []uint32
	listScratch      []uint32
	links            []nodeLink
	emptyList        uint32
	strings          []string
	stringSrcOffsets []uint32
	stringBytes      int
	stringIDs        map[string]uint32
	numbers          []float64
	tokenCovers      []tokenCover
	triviaStarts     map[int]int
	lastTriviaPos    int
	lastTriviaStart  int
	checkCount       uint32
	frameBytes       uint64
	scan             scanner.Scanner
	origin           *ast.Node
	mapping          *originProjection
}

// Options are syntax metadata already resolved by the linter.
type Options struct {
	SourceType string
	HasBOM     bool
	// TSESTree projects JS/JSX sources using the TypeScript ESTree contract
	// (matching @typescript-eslint/parser when a typed TypeScript Program is
	// attached) instead of Espree's JS/JSX field omission rules.
	TSESTree bool
}

// Keep the first reverse mapping reserved after its frame ID is reclaimed.
const detachedChainReverse = ^uint32(0)

// Sentinel cached in stringSrcOffsets for non-source strings encoded as UTF-16.
const nonSourceStringOffset = ^uint32(0)

// Builder reuses scratch for sequential projections. Build returns
// independently owned bytes and clears every source-backed reference on return.
// A Builder must not be used concurrently. Reset bounds retained scratch
// before a caller returns the Builder to its own finite cache.
type Builder struct {
	p        estreeProjector
	tokens   []projectedToken
	comments []projectedComment
}

// Reset retains at most 4 MiB of source-cleared columns and a small cleared
// string index. Large dictionaries never enter the caller's finite cache.
// Returned frames never alias these buffers, so callers may reset immediately.
func (b *Builder) Reset() {
	b.p.clearSource()
	// Evict the largest columns first. One oversized column must not discard
	// every other reusable buffer and force the next file to rebuild them all.
	sizes := [...]int{
		cap(b.p.nodes) * int(unsafe.Sizeof(nodeRecord{})),
		cap(b.p.values) * 4,
		cap(b.p.lists) * 4,
		cap(b.p.strings) * int(unsafe.Sizeof("")),
		cap(b.p.numbers) * 8,
		cap(b.tokens) * int(unsafe.Sizeof(projectedToken{})),
		cap(b.comments) * int(unsafe.Sizeof(projectedComment{})),
		cap(b.p.tokenCovers) * int(unsafe.Sizeof(tokenCover{})),
		cap(b.p.offsets.entries) * int(unsafe.Sizeof(utf16Offset{})),
		cap(b.p.links) * int(unsafe.Sizeof(nodeLink{})),
		cap(b.p.listScratch) * 4,
		cap(b.p.stringSrcOffsets) * 4,
	}
	total := 0
	for _, size := range sizes {
		total += size
	}
	for total > 4<<20 {
		largest := 0
		for index, size := range sizes {
			if size > sizes[largest] {
				largest = index
			}
		}
		total -= sizes[largest]
		sizes[largest] = 0
		switch largest {
		case 0:
			b.p.nodes = nil
		case 1:
			b.p.values = nil
		case 2:
			b.p.lists = nil
		case 3:
			b.p.strings = nil
		case 4:
			b.p.numbers = nil
		case 5:
			b.tokens = nil
		case 6:
			b.comments = nil
		case 7:
			b.p.tokenCovers = nil
		case 8:
			b.p.offsets.entries = nil
		case 9:
			b.p.links = nil
		case 10:
			b.p.listScratch = nil
		case 11:
			b.p.stringSrcOffsets = nil
		}
	}
}

func (b *Builder) Build(ctx context.Context, file *ast.SourceFile, options Options) (data []byte, err error) {
	return b.BuildInto(ctx, file, options, nil)
}

// BuildInto asks allocate for exactly the final frame size after projection.
// A nil allocator gives the frame independent ownership. Caller-provided
// storage must remain immutable until every consumer has finished; it never
// aliases the Builder's scratch. allocate is called synchronously at most once.
func (b *Builder) BuildInto(ctx context.Context, file *ast.SourceFile, options Options, allocate func(int) ([]byte, error)) (data []byte, err error) {
	return b.build(ctx, file, options, allocate, nil)
}

// projectionError marks expected projection rejections (unsupported syntax,
// malformed/incomplete AST recovery nodes, cancellation, frame encoding limits)
// so build and projectTree only catch these and never swallow unexpected Go
// runtime bugs.
type projectionError struct {
	err error
}

func (e projectionError) Error() string { return e.err.Error() }
func (e projectionError) Unwrap() error { return e.err }

func failProjection(err error) {
	panic(projectionError{err: err})
}

func (b *Builder) build(ctx context.Context, file *ast.SourceFile, options Options, allocate func(int) ([]byte, error), mapping *originProjection) (data []byte, err error) {
	if options.SourceType != "module" && options.SourceType != "script" && options.SourceType != "commonjs" {
		return nil, fmt.Errorf("invalid ESTree sourceType %q", options.SourceType)
	}
	defer func() {
		b.p.clearSource()
		if failure := recover(); failure != nil {
			if pe, ok := failure.(projectionError); ok {
				data = nil
				err = pe.err
				return
			}
			panic(failure)
		}
	}()
	p := &b.p
	p.ctx = ctx
	p.check()
	p.file = file
	p.text = file.Text()
	p.isJS = (file.ScriptKind == core.ScriptKindJS || file.ScriptKind == core.ScriptKindJSX) && !options.TSESTree
	p.sourceType = options.SourceType
	p.mapping = mapping
	p.treeMode = false
	p.originsOnly = mapping != nil && mapping.originsOnly
	p.needTokens = !p.originsOnly
	p.lastTriviaPos = -1
	p.lastTriviaStart = 0
	p.checkCount = 0
	if options.SourceType == "commonjs" && !p.isJS {
		p.sourceType = "script"
	}
	if len(p.text) > maxWireFrameSize-headerSize-6 {
		return nil, errors.New("ESTree source does not fit frame encoding")
	}
	// Reserve the maximum padding between columns before growing scratch.
	p.frameBytes = headerSize + uint64(len(p.text)) + 6
	if p.originsOnly {
		// Defer UTF-16 offset indexing until after conversion: originsOnly only
		// exposes UTF-16 offsets on SequenceAlias/ChainAlias entries.
		p.offsets.entries = p.offsets.entries[:0]
		p.offsets.delta = 0
		p.offsets.asciiOnly = false
	} else {
		p.offsets.reset(ctx, p.text)
	}
	// The native node count is a sizing hint, not a limit on projected syntax.
	// Reserve once per file instead of copying growing columns at every append.
	nodeCapacity := min(file.NodeCount, maxInitialFrameBytes/14)
	p.nodes = slices.Grow(p.nodes[:0], nodeCapacity)
	p.values = slices.Grow(p.values[:0], min(file.NodeCount*4, maxInitialFrameBytes/4))
	if mapping != nil {
		// Both the frame and the compiler reserve index zero for absent nodes.
		mapping.Origins = make([]uint32, 1, nodeCapacity+1)
		mapping.Reverse = make(map[uint32]uint32, nodeCapacity)
	}
	p.lists = p.lists[:0]
	p.listScratch = p.listScratch[:0]
	p.emptyList = 0
	p.strings = p.strings[:0]
	p.stringSrcOffsets = p.stringSrcOffsets[:0]
	p.stringBytes = 0
	p.numbers = p.numbers[:0]
	if !p.originsOnly && p.stringIDs == nil {
		p.stringIDs = make(map[string]uint32)
	}
	p.tokenCovers = p.tokenCovers[:0]
	root := p.convert(file.AsNode(), false)
	if mapping != nil {
		for _, alias := range mapping.ChainAliases {
			delete(mapping.Reverse, alias.Index)
		}
		p.check()
		if mapping.originsOnly {
			if len(mapping.Aliases) > 0 || len(mapping.ChainAliases) > 0 {
				p.offsets.reset(ctx, p.text)
				if len(p.offsets.entries) > 0 {
					for i := range mapping.Aliases {
						mapping.Aliases[i].Start = p.offsets.At(int(mapping.Aliases[i].Start))
						mapping.Aliases[i].End = p.offsets.At(int(mapping.Aliases[i].End))
					}
					for i := range mapping.ChainAliases {
						mapping.ChainAliases[i].Start = p.offsets.At(int(mapping.ChainAliases[i].Start))
						mapping.ChainAliases[i].End = p.offsets.At(int(mapping.ChainAliases[i].End))
					}
				}
			}
			return nil, nil
		}
	}
	initialTokenBytes := maxInitialFrameBytes - int(min(p.frameBytes, maxInitialFrameBytes))
	b.tokens = slices.Grow(b.tokens[:0], min(max(16, file.NodeCount*2), initialTokenBytes/9))
	b.tokens, b.comments = scanTokensAndCommentsInto(ctx, &p.scan, file, !p.isJS, p.offsets, p.tokenCovers, b.tokens[:0], b.comments[:0], maxWireFrameSize-int(p.frameBytes))
	return b.encode(root, options.HasBOM, allocate)
}

func (p *estreeProjector) check() {
	if p.ctx != nil {
		if err := p.ctx.Err(); err != nil {
			failProjection(err)
		}
	}
}

func (p *estreeProjector) maybeCheck() {
	p.checkCount++
	if p.checkCount&1023 == 0 {
		p.check()
	}
}

func (p *estreeProjector) clearSource() {
	p.origin = nil
	p.mapping = nil
	p.file = nil
	p.text = ""
	p.sourceType = ""
	p.ctx = nil
	p.treeMode = false
	p.originsOnly = false
	p.needTokens = false
	p.offsets.entries = p.offsets.entries[:0]
	p.offsets.delta = 0
	p.offsets.asciiOnly = false
	indexSize := len(p.stringIDs)
	clear(p.stringIDs)
	if indexSize > 4096 {
		p.stringIDs = nil
	}
	clear(p.strings)
	p.strings = p.strings[:0]
	p.stringSrcOffsets = p.stringSrcOffsets[:0]
	p.tokenCovers = p.tokenCovers[:0]
	p.listScratch = p.listScratch[:0]
	p.triviaStarts = nil
	p.lastTriviaPos = -1
	p.lastTriviaStart = 0
	p.checkCount = 0
	// Numeric caches and token state may contain source-backed strings.
	// Reuse the scanner's storage, never state from a previous file.
	p.scan = scanner.Scanner{}
}

func (p *estreeProjector) reserve(bytes uint64) {
	if bytes > uint64(maxWireFrameSize)-p.frameBytes {
		failProjection(errors.New("ESTree frame size does not fit its encoding"))
	}
	p.frameBytes += bytes
}
func taggedValue(tag, payload uint32) uint32 {
	if payload > payloadMask {
		failProjection(errors.New("ESTree wire payload exceeds 29 bits"))
	}
	return tag<<tagShift | payload
}

func nodeValue(id uint32) uint32 {
	if id == 0 {
		return taggedValue(tagNull, 0)
	}
	return taggedValue(tagNode, id)
}

func optionalNodeValue(id uint32) uint32 {
	if id == 0 {
		return undefinedValue()
	}
	return taggedValue(tagNode, id)
}

func boolValue(value bool) uint32 {
	if value {
		return taggedValue(tagTrue, 0)
	}
	return taggedValue(tagFalse, 0)
}

func nullValue() uint32      { return taggedValue(tagNull, 0) }
func undefinedValue() uint32 { return taggedValue(tagUndefined, 0) }

func (p *estreeProjector) stringValue(value string) uint32 {
	if p.originsOnly {
		return taggedValue(tagString, 0)
	}
	if p.treeMode {
		id := uint32(len(p.strings))
		p.strings = append(p.strings, value)
		return taggedValue(tagString, id)
	}
	if id, ok := p.stringIDs[value]; ok {
		return taggedValue(tagString, id)
	}
	id := uint32(len(p.strings))
	p.stringIDs[value] = id
	srcOffset := nonSourceStringOffset
	encodedSize := uint64(8)
	if offset, ok := p.sourceStringOffset(value); ok {
		srcOffset = uint32(offset)
	} else {
		encodedSize = (4 + uint64(ecmascript.StringCodeUnitCount(value))*2 + 3) &^ 3
	}
	p.reserve(encodedSize)
	p.stringBytes += int(encodedSize)
	p.strings = append(p.strings, value)
	p.stringSrcOffsets = append(p.stringSrcOffsets, srcOffset)
	return taggedValue(tagString, id)
}

// sourceStringOffset recognizes immutable slices of this file's source. The
// addresses are only a sizing hint: bounds, equality and UTF-8 validity guard
// the representation. No pointer or source-backed view enters the frame.
// Source-span lengths reserve their high bit to distinguish UTF-16 records.
func (p *estreeProjector) sourceStringOffset(value string) (int, bool) {
	if len(value) < 3 || len(value) > math.MaxInt32 || len(value) > len(p.text) {
		return 0, false
	}
	base := uintptr(unsafe.Pointer(unsafe.StringData(p.text)))
	address := uintptr(unsafe.Pointer(unsafe.StringData(value)))
	if address < base || address-base > uintptr(len(p.text)-len(value)) {
		return 0, false
	}
	offset := int(address - base)
	if uint64(offset) >= uint64(nonSourceStringOffset) {
		return 0, false
	}
	if p.text[offset:offset+len(value)] != value {
		return 0, false
	}
	if !p.offsets.asciiOnly && !utf8.ValidString(value) {
		return 0, false
	}
	return offset, true
}

// Encode straight into the final frame instead of retaining a second UTF-16
// byte column. clearSource releases all staged string references on return.
func (p *estreeProjector) encodeStrings(out []byte) {
	for i, value := range p.strings {
		if srcOffset := p.stringSrcOffsets[i]; srcOffset != nonSourceStringOffset {
			if i&1023 == 0 {
				p.check()
			}
			binary.LittleEndian.PutUint32(out, ^uint32(len(value)))
			binary.LittleEndian.PutUint32(out[4:], srcOffset)
			out = out[8:]
			continue
		}
		cursor := 4
		for index := 0; index < len(value); {
			if index > 0 || i&1023 == 0 {
				p.check()
			}
			end := min(len(value), index+4096)
			for index < end {
				if b := value[index]; b < utf8.RuneSelf {
					out[cursor+1] = 0
					out[cursor] = b
					cursor += 2
					index++
					continue
				}
				r, size := ecmascript.DecodeStringRune(value[index:])
				if r > 0xFFFF {
					high, low := utf16.EncodeRune(r)
					binary.LittleEndian.PutUint16(out[cursor:], uint16(high))
					binary.LittleEndian.PutUint16(out[cursor+2:], uint16(low))
					cursor += 4
				} else {
					binary.LittleEndian.PutUint16(out[cursor:], uint16(r))
					cursor += 2
				}
				index += size
			}
		}
		binary.LittleEndian.PutUint32(out, uint32((cursor-4)/2))
		end := align4(cursor)
		clear(out[cursor:end])
		out = out[end:]
	}
}

func (p *estreeProjector) numberValue(value float64) uint32 {
	if p.originsOnly {
		return taggedValue(tagNumber, 0)
	}
	if !p.treeMode {
		p.reserve(8)
	}
	index := uint32(len(p.numbers))
	p.numbers = append(p.numbers, value)
	return taggedValue(tagNumber, index)
}

func (p *estreeProjector) listValue(ids []uint32) uint32 {
	if p.originsOnly {
		return taggedValue(tagList, 0)
	}
	if len(ids) == 0 && p.emptyList != 0 {
		return p.emptyList
	}
	if !p.treeMode {
		p.reserve((uint64(len(ids)) + 1) * 4)
	}
	offset := uint32(len(p.lists))
	p.lists = append(p.lists, uint32(len(ids)))
	p.lists = append(p.lists, ids...)
	value := taggedValue(tagList, offset)
	if len(ids) == 0 {
		p.emptyList = value
	}
	return value
}

func (p *estreeProjector) convertList(nodes []*ast.Node, pattern bool) uint32 {
	if len(nodes) == 0 {
		return p.listValue(nil)
	}
	base := len(p.listScratch)
	for _, node := range nodes {
		if id := p.convert(node, pattern); id != 0 {
			p.listScratch = append(p.listScratch, id)
		}
	}
	res := p.listValue(p.listScratch[base:])
	p.listScratch = p.listScratch[:base]
	return res
}

func (p *estreeProjector) convertListWithNulls(nodes []*ast.Node, pattern bool) uint32 {
	if len(nodes) == 0 {
		return p.listValue(nil)
	}
	base := len(p.listScratch)
	for _, node := range nodes {
		id := p.convert(node, pattern)
		p.listScratch = append(p.listScratch, id)
	}
	res := p.listValue(p.listScratch[base:])
	p.listScratch = p.listScratch[:base]
	return res
}

func (p *estreeProjector) add(typeID TypeID, start, end uint32, values ...uint32) uint32 {
	return p.addWithOrigin(typeID, p.origin, start, end, values...)
}

func (p *estreeProjector) addWithOrigin(typeID TypeID, origin *ast.Node, start, end uint32, values ...uint32) uint32 {
	if p.isJS {
		for mask := jsUndefinedMask[typeID]; mask != 0; mask &= mask - 1 {
			values[bits.TrailingZeros16(mask)] = undefinedValue()
		}
	}
	if !p.treeMode {
		p.reserve(14 + uint64(len(values))*4)
	}
	id := uint32(len(p.nodes) + 1)
	p.nodes = append(p.nodes, nodeRecord{
		typeID:     uint16(typeID),
		start:      start,
		end:        end,
		valueStart: uint32(len(p.values)),
	})
	if m := p.mapping; m != nil {
		var index uint32
		if origin != nil {
			index = m.table.GetIndex(origin)
		}
		m.Origins = append(m.Origins, index)
	}
	p.values = append(p.values, values...)
	return id
}

func (p *estreeProjector) tokenStart(node *ast.Node) int {
	// Missing and JSDoc/JSX nodes use different trivia rules. Keep their
	// scanner behavior rather than sharing an ordinary-source cache entry.
	// Compare the kind range inline to avoid the out-of-line //go:linkname
	// ast.IsJSDocNode shim.
	if ast.NodeIsMissing(node) ||
		(node.Kind >= ast.KindFirstJSDocNode && node.Kind <= ast.KindLastJSDocNode) ||
		node.Kind == ast.KindJsxText || node.Flags&ast.NodeFlagsJSDoc != 0 {
		return scanner.GetTokenPosOfNode(node, p.file, false)
	}
	pos := node.Pos()
	if pos == p.lastTriviaPos {
		return p.lastTriviaStart
	}
	if p.triviaStarts != nil {
		if start, ok := p.triviaStarts[pos]; ok {
			p.lastTriviaPos = pos
			p.lastTriviaStart = start
			return start
		}
	}
	start := scanner.GetTokenPosOfNode(node, p.file, false)
	p.lastTriviaPos = pos
	p.lastTriviaStart = start
	// Only index long runs: ordinary short spacing needs no extra storage.
	// Every parent in a deep expression can share this same full-start pos.
	if start-pos >= 64 {
		if p.triviaStarts == nil {
			p.triviaStarts = make(map[int]int)
		}
		p.triviaStarts[pos] = start
	}
	return start
}

func (p *estreeProjector) rangeOf(node *ast.Node) (uint32, uint32) {
	if node == nil {
		return 0, 0
	}
	start := node.Pos()
	if node.Kind == ast.KindSourceFile {
		start = 0
	} else if node.Kind != ast.KindJsxText && node.Kind != ast.KindJsxTextAllWhiteSpaces {
		start = p.tokenStart(node)
	}
	return p.offsets.At(start), p.offsets.At(node.End())
}

func (p *estreeProjector) addNode(typeID TypeID, node *ast.Node, values ...uint32) uint32 {
	if p.originsOnly && typeID != typeChainExpression {
		return p.addWithOrigin(typeID, node, 0, 0, values...)
	}
	start, end := p.rangeOf(node)
	return p.addWithOrigin(typeID, node, start, end, values...)
}

func (p *estreeProjector) hasModifier(node *ast.Node, flag ast.ModifierFlags) bool {
	return node != nil && utils.ESTreeModifierFlags(node)&flag != 0
}

func (p *estreeProjector) decorators(node *ast.Node) uint32 {
	if p.isJS && (node == nil || len(node.Decorators()) == 0) {
		return undefinedValue()
	}
	if node == nil {
		return p.listValue(nil)
	}
	return p.convertList(node.Decorators(), false)
}

func (p *estreeProjector) accessibility(node *ast.Node) uint32 {
	flags := utils.ESTreeModifierFlags(node)
	switch {
	case flags&ast.ModifierFlagsPrivate != 0:
		return p.stringValue("private")
	case flags&ast.ModifierFlagsProtected != 0:
		return p.stringValue("protected")
	case flags&ast.ModifierFlagsPublic != 0:
		return p.stringValue("public")
	default:
		return undefinedValue()
	}
}

func (p *estreeProjector) typeAnnotation(node *ast.Node) uint32 {
	if node == nil || isJSDocCommentSyntax(node) {
		return undefinedValue()
	}
	if p.isJS {
		// Espree has no type positions, but their tokens stay in the stream.
		p.recordOmittedTokenCovers(node)
		return undefinedValue()
	}
	typeID := p.convert(node, false)
	if typeID == 0 {
		return undefinedValue()
	}
	end := p.offsets.At(node.End())
	if node.Parent != nil && node.Parent.Kind == ast.KindTypePredicate {
		inner := p.nodes[typeID-1]
		return nodeValue(p.addWithOrigin(typeTSTypeAnnotation, nil, inner.start, inner.end, nodeValue(typeID)))
	}
	// The parser's full start follows the authored ':' or '=>' token and
	// includes intervening trivia, so comments cannot confuse a backward scan.
	width := 1
	if parent := node.Parent; parent != nil && (parent.Kind == ast.KindFunctionType || parent.Kind == ast.KindConstructorType) {
		width = 2
	}
	start := p.offsets.At(max(0, node.Pos()-width))
	return nodeValue(p.addWithOrigin(typeTSTypeAnnotation, nil, start, end, nodeValue(typeID)))
}

func (p *estreeProjector) typeParameters(list *ast.NodeList, declaration bool) uint32 {
	if list == nil || (len(list.Nodes) > 0 && isJSDocCommentSyntax(list.Nodes[0])) {
		return undefinedValue()
	}
	if p.isJS {
		for _, typeNode := range list.Nodes {
			p.recordOmittedTokenCovers(typeNode)
		}
		return undefinedValue()
	}
	typeID := typeTSTypeParameterInstantiation
	origin := p.origin
	if declaration {
		typeID = typeTSTypeParameterDeclaration
		origin = nil
	}
	start := p.offsets.At(max(0, list.Pos()-1))
	endPos := list.End()
	scan := &p.scan
	scan.SetText(p.text)
	scan.SetSkipTrivia(true)
	scan.ResetTokenState(endPos)
	if scan.Scan() != ast.KindGreaterThanToken {
		if !p.treeMode {
			failProjection(errors.New("missing type parameter closing token"))
		}
	} else {
		endPos = scan.TokenEnd()
	}
	end := p.offsets.At(endPos)
	return nodeValue(p.addWithOrigin(typeID, origin, start, end, p.convertList(list.Nodes, false)))
}

// canHaveBindingExtras reports whether converting node in pattern position can
// yield an ESTree node that owns `typeAnnotation` or `decorators` slots.
func canHaveBindingExtras(node *ast.Node) bool {
	for node != nil {
		if expr := utils.JSDocTypeCastExpression(node); expr != nil {
			node = expr
			continue
		}
		if node.Kind == ast.KindParenthesizedExpression {
			node = node.AsParenthesizedExpression().Expression
			continue
		}
		break
	}
	if node == nil || isJSDocCommentSyntax(node) {
		return false
	}
	switch node.Kind {
	case ast.KindIdentifier, ast.KindObjectBindingPattern, ast.KindArrayBindingPattern,
		ast.KindObjectLiteralExpression, ast.KindArrayLiteralExpression,
		ast.KindSpreadElement, ast.KindSpreadAssignment, ast.KindBinaryExpression,
		ast.KindParameter, ast.KindBindingElement:
		return true
	}
	return false
}

func (p *estreeProjector) identifierWithAnnotation(name, typeNode *ast.Node) uint32 {
	if name == nil || isJSDocCommentSyntax(name) {
		return 0
	}
	// Evaluate the type annotation before converting the binding name so its
	// node ID is strictly smaller than the owning pattern's ID (post-order).
	annotation := undefinedValue()
	if typeNode != nil && !isJSDocCommentSyntax(typeNode) {
		if p.isJS {
			p.recordOmittedTokenCovers(typeNode)
		} else if canHaveBindingExtras(name) {
			annotation = p.typeAnnotation(typeNode)
		}
	}
	id := p.convert(name, true)
	if id == 0 || annotation == undefinedValue() {
		return id
	}
	record := p.nodes[id-1]
	if slot := fieldSlot[record.typeID][fieldTypeAnnotation]; slot >= 0 {
		p.values[int(record.valueStart)+int(slot)] = annotation
		p.nodes[id-1].end = p.offsets.At(typeNode.End())
	}
	return id
}

// JSDoc kinds can also represent source-authored TypeScript recovery syntax.
// Only the flags identify syntax synthesized from comments.
func isJSDocCommentSyntax(node *ast.Node) bool {
	return node != nil && node.Flags&(ast.NodeFlagsJSDoc|ast.NodeFlagsReparsed) != 0
}

func (p *estreeProjector) parseNumberLiteral(text string) float64 {
	value, ok := ecmascript.StringToNumber(strings.ReplaceAll(text, "_", ""))
	if !ok {
		if p.treeMode {
			return math.NaN()
		}
		failProjection(fmt.Errorf("invalid numeric literal %q", text))
	}
	return value
}

// The plugin projection owns this reusable sparse index. Do not populate the
// SourceFile's native PositionMap cache: it outlives the projected frame.
// Each sparse 64-byte block records rune ends whose byte/UTF-16 difference
// increases by one (two-byte UTF-8) or two (three/four-byte UTF-8). Prefix
// deltas and population counts preserve queries inside a rune without keeping
// an entry per character in large Unicode strings. No source is retained.
type utf16Offset struct {
	block, delta uint32
	one, two     uint64
}
type utf16Offsets struct {
	entries   []utf16Offset
	delta     uint32
	asciiOnly bool
}

func (o *utf16Offsets) reset(ctx context.Context, text string) {
	o.entries = o.entries[:0]
	o.delta = 0
	o.asciiOnly = true
	n := len(text)
	if n == 0 {
		return
	}
	data := unsafe.Slice(unsafe.StringData(text), n)
	delta := 0
	for index := 0; index < n; {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				failProjection(err)
			}
		}
		chunkEnd := min(n, index+4096)
		chunk := data[:chunkEnd]
		for index < chunkEnd {
			// Skip pure-ASCII runs 8 bytes at a time via a 64-bit word high-bit test.
			for index+8 <= len(chunk) {
				if binary.NativeEndian.Uint64(chunk[index:index+8])&0x8080808080808080 != 0 {
					break
				}
				index += 8
			}
			for index < chunkEnd && chunk[index] < utf8.RuneSelf {
				index++
			}
			if index >= chunkEnd {
				break
			}
			o.asciiOnly = false
			r, size := ecmascript.DecodeStringRune(text[index:])
			units := 1
			if r >= 0x10000 {
				units = 2
			}
			index += size
			step := size - units
			if step == 0 {
				continue
			}
			block := uint32(index) &^ 63
			if len(o.entries) == 0 || o.entries[len(o.entries)-1].block != block {
				o.entries = append(o.entries, utf16Offset{block: block, delta: uint32(delta)})
			}
			entry := &o.entries[len(o.entries)-1]
			if step == 1 {
				entry.one |= uint64(1) << (uint32(index) & 63)
			} else {
				entry.two |= uint64(1) << (uint32(index) & 63)
			}
			delta += step
		}
	}
	o.delta = uint32(delta)
}

func (o utf16Offsets) At(offset int) uint32 {
	if len(o.entries) == 0 {
		return uint32(offset)
	}
	return o.nonASCIIAt(offset)
}

func (o utf16Offsets) nonASCIIAt(offset int) uint32 {
	lo, hi := 0, len(o.entries)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if int(o.entries[mid].block) <= offset {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return uint32(offset)
	}
	entry := o.entries[lo-1]
	within := offset - int(entry.block)
	if within >= 63 {
		// Between populated blocks, the next prefix is the complete delta for
		// this block. The final block uses the total, avoiding bit counts in
		// long ASCII gaps without adding a field to every entry.
		if lo < len(o.entries) {
			return uint32(offset) - o.entries[lo].delta
		}
		return uint32(offset) - o.delta
	}
	mask := ^uint64(0) >> (63 - within)
	delta := entry.delta + uint32(bits.OnesCount64(entry.one&mask)+2*bits.OnesCount64(entry.two&mask))
	return uint32(offset) - delta
}
func align4(n int) int { return (n + 3) &^ 3 }

var isLittleEndian = binary.NativeEndian.Uint16([]byte{1, 0}) == 1

const bulkCopyChunkWords = 65536

func copyUint32SliceLE(dst []byte, src []uint32) {
	if len(src) == 0 {
		return
	}
	if isLittleEndian {
		copy(dst, unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(src))), len(src)*4))
		return
	}
	for index, value := range src {
		binary.LittleEndian.PutUint32(dst[index*4:], value)
	}
}

func copyFloat64SliceLE(dst []byte, src []float64) {
	if len(src) == 0 {
		return
	}
	if isLittleEndian {
		copy(dst, unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(src))), len(src)*8))
		return
	}
	for index, value := range src {
		binary.LittleEndian.PutUint64(dst[index*8:], math.Float64bits(value))
	}
}

func (p *estreeProjector) encodeUint32Column(dst []byte, src []uint32) {
	for offset := 0; offset < len(src); offset += bulkCopyChunkWords {
		p.check()
		end := min(len(src), offset+bulkCopyChunkWords)
		copyUint32SliceLE(dst[offset*4:end*4], src[offset:end])
	}
}

func (b *Builder) encode(root uint32, hasBOM bool, allocate func(int) ([]byte, error)) ([]byte, error) {
	p := &b.p
	n := len(p.nodes)
	types := headerSize
	starts := align4(types + n*2)
	ends := starts + n*4
	valueStarts := ends + n*4
	values := valueStarts + n*4
	lists := values + len(p.values)*4
	stringsOffset := lists + len(p.lists)*4
	numbers := stringsOffset + p.stringBytes
	tokenTypes := numbers + len(p.numbers)*8
	tokenStarts := align4(tokenTypes + len(b.tokens))
	tokenEnds := tokenStarts + len(b.tokens)*4
	comments := tokenEnds + len(b.tokens)*4
	source := comments + len(b.comments)*12
	size := source + len(p.text)
	if size > maxWireFrameSize {
		return nil, errors.New("ESTree frame size does not fit its encoding")
	}
	var out []byte
	if allocate == nil {
		out = make([]byte, size)
	} else {
		var err error
		out, err = allocate(size)
		if err != nil {
			return nil, err
		}
	}
	// A reused buffer may contain a previous frame's flags and alignment bytes.
	clear(out[:headerSize])
	clear(out[types+n*2 : starts])
	clear(out[tokenTypes+len(b.tokens) : tokenStarts])
	put := func(offset int, value uint32) { binary.LittleEndian.PutUint32(out[offset:], value) }
	// One private format shared by the matching Go and Node build. Counts
	// locate the columns; the remaining bytes are the source text.
	flags := frameFlagStrictPostOrder
	if hasBOM {
		flags |= frameFlagHasBOM
	}
	put(0, flags)
	put(4, root)
	put(8, uint32(n))
	put(12, uint32(len(p.values)))
	put(16, uint32(len(p.lists)))
	put(20, uint32(len(p.strings)))
	put(24, uint32(p.stringBytes))
	put(28, uint32(len(p.numbers)))
	put(32, uint32(len(b.tokens)))
	put(36, uint32(len(b.comments)))
	for index, node := range p.nodes {
		if index&1023 == 0 {
			p.check()
		}
		binary.LittleEndian.PutUint16(out[types+index*2:], node.typeID)
		put(starts+index*4, node.start)
		put(ends+index*4, node.end)
		put(valueStarts+index*4, node.valueStart)
	}
	p.encodeUint32Column(out[values:lists], p.values)
	copyUint32SliceLE(out[lists:stringsOffset], p.lists)
	p.encodeStrings(out[stringsOffset:numbers])
	copyFloat64SliceLE(out[numbers:tokenTypes], p.numbers)
	for index, token := range b.tokens {
		if index&1023 == 0 {
			p.check()
		}
		out[tokenTypes+index] = token.typeCode
		put(tokenStarts+index*4, token.start)
		put(tokenEnds+index*4, token.end)
	}
	for index, comment := range b.comments {
		base := comments + index*12
		put(base, comment.kind)
		put(base+4, comment.start)
		put(base+8, comment.end)
	}
	copy(out[source:], p.text)
	p.check()
	return out[:size:size], nil
}
