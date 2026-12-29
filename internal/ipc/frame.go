// Package ipc is the task-agnostic bidirectional IPC transport between the
// Go process and a Node peer.
//
// Wire format (mirrors the Node-side IpcClient in
// packages/rslint/src/ipc/client.ts):
//
//	[4 bytes u32 LE length][JSON body]
//	body = Message{kind, id, data, attachments?, transport?}
//
// `data` is opaque to the transport (json.RawMessage). Application layers
// marshal/unmarshal their own typed payloads at the task boundary — the
// transport never inspects task content. Storage settings are exchanged at
// runtime; cross-language tests pin the fixed frame and envelope contract.
package ipc

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"unsafe"
)

// MessageKind identifies a frame's purpose. The transport only owns the
// protocol-level kinds below; application kinds (e.g. task dispatch,
// output, log) are declared by the layers above and travel through the
// same opaque envelope.
type MessageKind string

const (
	// KindResponse replies to a request frame (carries the handler result).
	KindResponse MessageKind = "response"
	// KindError replies to a request frame with a failure (ErrorResponseData).
	KindError MessageKind = "error"
	// KindHandshake is the initial version-negotiation exchange.
	KindHandshake MessageKind = "handshake"
	// KindTransportConfig returns storage settings before mapping bootstrap.
	KindTransportConfig MessageKind = "transportConfig"
	// KindTransportRpcOpen lazily activates the bidirectional shared-memory RPC channel.
	KindTransportRpcOpen MessageKind = "transportRpcOpen"
	// KindTransportRelease acknowledges storage after a handler already replied.
	// Its ID identifies that request; it carries no application result.
	KindTransportRelease MessageKind = "transportRelease"
	// KindExit requests termination.
	KindExit MessageKind = "exit"
)

// Message is one decoded wire frame. `ID` is 0 for notifications and a
// positive monotonic integer for requests/responses; transport release frames
// reuse the owning request's ID without replying again. `Data` is the
// untyped payload — handlers decode it into a typed shape as needed.
type Message struct {
	Kind        MessageKind        `json:"kind"`
	ID          int                `json:"id"`
	Data        json.RawMessage    `json:"data,omitempty"`
	Attachments []AttachmentData   `json:"attachments,omitempty"`
	Transport   *TransportMetadata `json:"transport,omitempty"`

	// compactData aliases Data only on Channel-internal messages created by
	// newCompactMessage / sendErrorFrame (never exposed to external callers),
	// allowing frame serialization to embed pre-compacted JSON directly without
	// re-parsing it through encoding/json.
	compactData []byte
}

// Keep explicit null containers invalid rather than silently treating them as
// omitted attachments or transport metadata. Data remains application-owned.
func (m *Message) UnmarshalJSON(data []byte) error {
	if raw := bytes.TrimSpace(data); len(raw) == 0 || raw[0] != '{' {
		return errors.New("ipc: message envelope must be an object")
	}
	type fields Message
	*m = Message{}
	decoded := struct {
		*fields
		Attachments json.RawMessage `json:"attachments"`
		Transport   json.RawMessage `json:"transport"`
	}{fields: (*fields)(m)}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.Attachments != nil {
		if raw := bytes.TrimSpace(decoded.Attachments); len(raw) == 0 || raw[0] != '[' {
			return errors.New("ipc: attachments must be an array")
		}
		if err := json.Unmarshal(decoded.Attachments, &m.Attachments); err != nil {
			return err
		}
	}
	if decoded.Transport != nil {
		if raw := bytes.TrimSpace(decoded.Transport); len(raw) == 0 || raw[0] != '{' {
			return errors.New("ipc: transport metadata must be an object")
		}
		if err := json.Unmarshal(decoded.Transport, &m.Transport); err != nil {
			return err
		}
	}
	return nil
}

// Decode unmarshals the message's Data into v.
func (m *Message) Decode(v any) error {
	if len(m.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(m.Data, v); err != nil {
		return fmt.Errorf("ipc: decode message data (kind=%s): %w", m.Kind, err)
	}
	return nil
}

// ErrorResponseData is the canonical body of an `error` frame. Mirrors the
// Node side's ErrorResponseData.
type ErrorResponseData struct {
	Message string `json:"message"`
}

// NewMessage marshals payload into a Message with the given kind and id. A
// nil payload (untyped nil OR a typed-nil pointer/interface) omits the data
// field entirely — matching the Node side, where `undefined` data is dropped
// by JSON.stringify — so "no payload" is wire-identical on both ends, not
// Go's `null` vs Node's omitted.
func NewMessage(kind MessageKind, id int, payload any) (*Message, error) {
	if isNilPayload(payload) {
		return &Message{Kind: kind, ID: id}, nil
	}
	raw, err := marshalJSON(payload)
	if err != nil {
		return nil, fmt.Errorf("ipc: marshal payload (kind=%s): %w", kind, err)
	}
	return &Message{Kind: kind, ID: id, Data: raw}, nil
}

// newCompactMessage is used only inside Channel where the returned *Message
// never escapes to external callers, so compactData cannot be invalidated by
// in-place mutation of Message.Data.
func newCompactMessage(kind MessageKind, id int, payload any) (*Message, error) {
	msg, err := NewMessage(kind, id, payload)
	if err != nil {
		return nil, err
	}
	msg.compactData = msg.Data
	return msg, nil
}

// isNilPayload reports whether payload should omit the data field: an untyped
// nil, or a typed-nil pointer/interface/map/slice/chan/func (e.g. a handler
// returning `(*LintResponse)(nil)` or a nil `map[string]any`). Without this a
// typed-nil value marshals to `data:null` instead of being omitted, diverging
// from Node, where `undefined` data is dropped by JSON.stringify. (An EMPTY
// but non-nil map/slice still marshals to `{}`/`[]` — only the nil case is a
// "no payload" omission; reflect.Value.IsNil distinguishes the two.)
func isNilPayload(payload any) bool {
	if payload == nil {
		return true
	}
	switch rv := reflect.ValueOf(payload); rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func:
		return rv.IsNil()
	default:
		return false
	}
}

type pooledJSONEncoder struct {
	buf bytes.Buffer
	enc *json.Encoder
}

var jsonEncoderPool = sync.Pool{
	New: func() any {
		p := &pooledJSONEncoder{}
		p.buf.Grow(4096)
		p.enc = json.NewEncoder(&p.buf)
		p.enc.SetEscapeHTML(false)
		return p
	},
}

func getJSONEncoder() *pooledJSONEncoder {
	p := jsonEncoderPool.Get().(*pooledJSONEncoder) //nolint:forcetypeassert // Private pool stores only *pooledJSONEncoder.
	p.buf.Reset()
	return p
}

func putJSONEncoder(p *pooledJSONEncoder) {
	if p.buf.Cap() <= maxPooledFrameCap {
		p.buf.Reset()
		jsonEncoderPool.Put(p)
	}
}

func finishJSONEncoderBuffer(p *pooledJSONEncoder) []byte {
	// Encoder.Encode appends a trailing newline; drop it for framing.
	b := p.buf.Bytes()
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	if p.buf.Cap() > maxPooledFrameCap {
		// Oversized buffers are discarded rather than returned to jsonEncoderPool,
		// so transfer ownership directly without cloning.
		return b[:len(b):len(b)]
	}
	// Copy exact bytes before returning the pooled buffer so the caller owns
	// an independent slice with no aliasing or excess capacity.
	out := bytes.Clone(b)
	putJSONEncoder(p)
	return out
}

// marshalJSON encodes v WITHOUT Go's default HTML escaping (`<` `>` `&` →
// `<` …) so the bytes match Node's JSON.stringify, which emits those
// characters literally. Lint diagnostics routinely contain `<`/`>`/`&` (JSX,
// generics like `Foo<Bar>`, `&&`); escaping would diverge the wire from Node
// and break byte-level frame compatibility.
func marshalJSON(v any) ([]byte, error) {
	p := getJSONEncoder()
	if err := p.enc.Encode(v); err != nil {
		return nil, err
	}
	return finishJSONEncoderBuffer(p), nil
}

func appendMarshaledJSON(dst []byte, v any) ([]byte, error) {
	p := getJSONEncoder()
	if err := p.enc.Encode(v); err != nil {
		return nil, err
	}
	b := p.buf.Bytes()
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	dst = append(dst, b...)
	putJSONEncoder(p)
	return dst, nil
}

// ReadFrame reads one length-prefixed frame from r and decodes its
// Message. Returns io.EOF (unwrapped) on a clean stream close so callers
// can distinguish it from a transport fault.
func ReadFrame(r *bufio.Reader) (*Message, error) {
	var length uint32
	if err := binary.Read(r, binary.LittleEndian, &length); err != nil {
		// Propagate io.EOF unwrapped: a clean close is not an error.
		return nil, err
	}
	if length > MaxFrameSize {
		return nil, fmt.Errorf("ipc: frame length %d does not fit int", length)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, fmt.Errorf("ipc: read frame body (len=%d): %w", length, err)
	}
	var msg Message
	if err := json.Unmarshal(body, &msg); err != nil {
		return nil, fmt.Errorf("ipc: decode frame (len=%d): %w", length, err)
	}
	return &msg, nil
}

const maxPooledFrameCap = 256 * 1024

var frameBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 4096)
		return &b
	},
}

type encodedFrame struct {
	buf  *[]byte
	data []byte
}

func (f *encodedFrame) release() {
	if f.buf == nil {
		return
	}
	b := f.buf
	f.buf = nil
	f.data = nil
	if cap(*b) <= maxPooledFrameCap {
		*b = (*b)[:0]
		frameBufPool.Put(b)
	}
}

// WriteFrame encodes msg into the wire format and writes it to w. Callers
// that share a writer across goroutines must serialize WriteFrame calls
// (Channel does this via its write mutex).
func WriteFrame(w io.Writer, msg *Message) error {
	framed, err := encodeFramedMessage(msg)
	if err != nil {
		return err
	}
	defer framed.release()
	if err := writeExact(w, framed.data); err != nil {
		return fmt.Errorf("ipc: write frame: %w", err)
	}
	return nil
}

func encodeFramedMessage(msg *Message) (encodedFrame, error) {
	if msg == nil {
		return encodedFrame{}, errors.New("ipc: encode frame: nil message")
	}
	bp := frameBufPool.Get().(*[]byte) //nolint:forcetypeassert // Private pool stores only *[]byte.
	est := FrameHeaderSize + 32 + len(msg.Kind) + len(msg.Data) + len(msg.Attachments)*48
	for _, a := range msg.Attachments {
		if a.Text == nil && a.Bytes != nil && *a.Bytes != nil && a.Range == nil {
			est += base64.StdEncoding.EncodedLen(len(*a.Bytes))
		} else if a.Text != nil && a.Bytes == nil && a.Range == nil {
			est += len(*a.Text)
		}
	}
	b := slices.Grow((*bp)[:0], est)
	b = append(b, 0, 0, 0, 0)
	out, err := appendMessageJSON(b, msg)
	if err != nil {
		if cap(b) <= maxPooledFrameCap {
			*bp = b[:0]
			frameBufPool.Put(bp)
		}
		return encodedFrame{}, fmt.Errorf("ipc: encode frame (kind=%s): %w", msg.Kind, err)
	}
	b = out
	bodyLen := len(b) - FrameHeaderSize
	if bodyLen > MaxFrameSize {
		if cap(b) <= maxPooledFrameCap {
			*bp = b[:0]
			frameBufPool.Put(bp)
		}
		return encodedFrame{}, fmt.Errorf("ipc: frame body %d does not fit uint32 length", bodyLen)
	}
	binary.LittleEndian.PutUint32(b[:FrameHeaderSize], uint32(bodyLen))
	*bp = b
	return encodedFrame{buf: bp, data: b}, nil
}

// appendMessageJSON writes the Message JSON envelope directly around msg.Data
// without re-parsing Channel-internal pre-compacted Data through encoding/json.
// Output matches marshalJSON(msg) byte-for-byte for Channel-produced messages
// (no HTML escaping, exact struct field order). For hand-constructed
// json.RawMessage payloads, json.Compact validates and compacts the JSON while
// preserving raw U+2028/U+2029 bytes (valid in ES2019/Node JSON.parse).
func appendMessageJSON(dst []byte, msg *Message) ([]byte, error) {
	dst = append(dst, `{"kind":`...)
	var err error
	dst, err = appendJSONString(dst, string(msg.Kind))
	if err != nil {
		return nil, err
	}
	dst = append(dst, `,"id":`...)
	dst = strconv.AppendInt(dst, int64(msg.ID), 10)
	if len(msg.Data) > 0 {
		dst = append(dst, `,"data":`...)
		if len(msg.Data) == len(msg.compactData) && unsafe.SliceData(msg.Data) == unsafe.SliceData(msg.compactData) {
			dst = append(dst, msg.Data...)
		} else {
			p := getJSONEncoder()
			if err := json.Compact(&p.buf, msg.Data); err != nil {
				return nil, err
			}
			dst = append(dst, p.buf.Bytes()...)
			putJSONEncoder(p)
		}
	}
	if len(msg.Attachments) > 0 {
		dst = append(dst, `,"attachments":[`...)
		for i, a := range msg.Attachments {
			if i > 0 {
				dst = append(dst, ',')
			}
			if a.Text == nil && a.Bytes == nil && a.Range != nil {
				dst = append(dst, `{"range":{"offset":`...)
				dst = strconv.AppendUint(dst, uint64(a.Range.Offset), 10)
				dst = append(dst, `,"length":`...)
				dst = strconv.AppendUint(dst, uint64(a.Range.Length), 10)
				dst = append(dst, `}}`...)
			} else if a.Text == nil && a.Bytes != nil && *a.Bytes != nil && a.Range == nil {
				dst = append(dst, `{"bytes":"`...)
				dst = base64.StdEncoding.AppendEncode(dst, *a.Bytes)
				dst = append(dst, `"}`...)
			} else {
				dst, err = appendMarshaledJSON(dst, a)
				if err != nil {
					return nil, err
				}
			}
		}
		dst = append(dst, ']')
	}
	if msg.Transport != nil {
		dst = append(dst, `,"transport":`...)
		t := msg.Transport
		if t.Mapping == nil {
			dst = append(dst, '{')
			first := true
			if len(t.Batches) > 0 {
				dst = append(dst, `"batches":`...)
				dst = appendMemoryBatchesJSON(dst, t.Batches)
				first = false
			}
			if len(t.Released) > 0 {
				if !first {
					dst = append(dst, ',')
				}
				dst = append(dst, `"released":`...)
				dst = appendMemoryBatchesJSON(dst, t.Released)
				first = false
			}
			if t.Response {
				if !first {
					dst = append(dst, ',')
				}
				dst = append(dst, `"response":true`...)
			}
			dst = append(dst, '}')
		} else {
			dst, err = appendMarshaledJSON(dst, t)
			if err != nil {
				return nil, err
			}
		}
	}
	dst = append(dst, '}')
	return dst, nil
}

func appendJSONString(dst []byte, s string) ([]byte, error) {
	for i := range len(s) {
		c := s[i]
		if c < 0x20 || c >= 0x80 || c == '"' || c == '\\' {
			return appendMarshaledJSON(dst, s)
		}
	}
	dst = append(dst, '"')
	dst = append(dst, s...)
	dst = append(dst, '"')
	return dst, nil
}

func appendMemoryBatchesJSON(dst []byte, batches []MemoryBatch) []byte {
	dst = append(dst, '[')
	for i, batch := range batches {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, `{"slot":`...)
		dst = strconv.AppendUint(dst, uint64(batch.Slot), 10)
		dst = append(dst, `,"generation":`...)
		dst = strconv.AppendUint(dst, uint64(batch.Generation), 10)
		dst = append(dst, `,"length":`...)
		dst = strconv.AppendUint(dst, uint64(batch.Length), 10)
		dst = append(dst, '}')
	}
	dst = append(dst, ']')
	return dst
}

func writeEncodedFrame(w io.Writer, body []byte) error {
	if len(body) > MaxFrameSize {
		return fmt.Errorf("ipc: frame body %d does not fit uint32 length", len(body))
	}
	bp := frameBufPool.Get().(*[]byte) //nolint:forcetypeassert // Private pool stores only *[]byte.
	b := slices.Grow((*bp)[:0], FrameHeaderSize+len(body))
	b = binary.LittleEndian.AppendUint32(b, uint32(len(body)))
	b = append(b, body...)
	err := writeExact(w, b)
	if cap(b) <= maxPooledFrameCap {
		*bp = b[:0]
		frameBufPool.Put(bp)
	}
	if err != nil {
		return fmt.Errorf("ipc: write frame: %w", err)
	}
	return nil
}

// writeExact treats any short write as terminal, even when a broken Writer
// returns a nil error. Retrying would be unsafe for framing: the peer has
// already received a prefix, and a Writer returning (0, nil) could otherwise
// spin forever.
func writeExact(w io.Writer, p []byte) error {
	n, err := w.Write(p)
	if err != nil {
		return err
	}
	if n != len(p) {
		return io.ErrShortWrite
	}
	return nil
}
