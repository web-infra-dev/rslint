package ipc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

func TestChannelAttachmentsPreserveCompleteValues(t *testing.T) {
	binary := []byte{0, 0xff, 0xfe, 0xc0, 0xaf, 0x80, '\n', '\r', '"', '\\'}
	large := bytes.Repeat(binary, MemorySlotSize/len(binary)+1)
	values := []Attachment{Text(""), Bytes(nil), Text("\ufeff" + "const café = '😀';\r\n// \x00"), Text(string([]byte{0xff, 0xfe, 'x'})), Bytes(binary), Bytes(large), Text("tail")}
	pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+2*MemorySlotSize)}}
	msg, err := NewMessage("snapshot", 1, map[string]bool{"unchanged": true})
	if err != nil {
		t.Fatal(err)
	}
	payload := string(msg.Data)
	batches := attach(msg, pool, values)
	if len(batches) != 2 || string(msg.Data) != payload {
		t.Fatalf("incorrect batches or modified application payload: %+v", batches)
	}
	if values[3].text != "��x" {
		t.Fatalf("Text does not match Go JSON's invalid UTF-8 replacement: %q", values[3].text)
	}
	for i, value := range values {
		attachment := msg.Attachments[i]
		if value.length() == 0 {
			if attachment.Range != nil || (attachment.Bytes != nil) != value.binary || (attachment.Text != nil) == value.binary {
				t.Fatalf("empty attachment %d lost its inline type: %+v", i, attachment)
			}
			continue
		}
		if attachment.Text != nil || attachment.Bytes != nil || attachment.Range == nil {
			t.Fatalf("attachment %d was not shared: %+v", i, attachment)
		}
		got := readMemoryRange(t, pool, batches, *attachment.Range)
		want := value.bytes
		if !value.binary {
			want = []byte(value.text)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("shared attachment %d changed", i)
		}
	}
	for i := range pool.slots {
		pool.slots[i].busy = true
	}
	for _, backend := range []*memoryPool{nil, pool} {
		inline := &Message{Kind: "binary", ID: 1}
		if len(attach(inline, backend, values)) != 0 || inline.Transport != nil {
			t.Fatal("unavailable storage did not preserve inline attachments")
		}
		var wire bytes.Buffer
		if err := WriteFrame(&wire, inline); err != nil {
			t.Fatal(err)
		}
		decoded, err := ReadFrame(bufio.NewReader(&wire))
		if err != nil {
			t.Fatal(err)
		}
		for i, attachment := range decoded.Attachments {
			value := values[i]
			if value.binary {
				if attachment.Bytes == nil || !bytes.Equal(*attachment.Bytes, value.bytes) || attachment.Text != nil || attachment.Range != nil {
					t.Fatalf("inline binary attachment %d changed", i)
				}
			} else if attachment.Text == nil || *attachment.Text != value.text || attachment.Bytes != nil || attachment.Range != nil {
				t.Fatalf("inline text attachment %d changed", i)
			}
		}
	}
}

func TestChannelAttachmentReleaseAcknowledgement(t *testing.T) {
	full := Text(strings.Repeat("x", MemorySlotSize))
	for _, mode := range []string{"release", "missing", "wrong-slot", "wrong-generation", "wrong-length", "partial", "reordered", "duplicate", "extra", "error-release", "error-missing"} {
		t.Run(mode, func(t *testing.T) {
			client, peer := newChannelPair(t)
			pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+MemorySlotSize+64)}}
			client.memory = pool
			client.memoryInitialized = true
			client.Start()
			peerDone := make(chan error, 1)
			go func() {
				request, err := ReadFrame(peer.reader)
				if err != nil {
					peerDone <- err
					return
				}
				if request.Transport == nil || len(request.Transport.Batches) != 2 || len(request.Attachments) != 2 || request.Attachments[1].Range == nil {
					peerDone <- errors.New("one request did not publish both attachments")
					_ = client.Close()
					return
				}
				batches := append([]MemoryBatch(nil), request.Transport.Batches...)
				response := &Message{Kind: KindResponse, ID: request.ID}
				switch mode {
				case "wrong-slot":
					batches[1].Slot++
				case "wrong-generation":
					batches[1].Generation++
				case "wrong-length":
					batches[1].Length++
				case "partial":
					batches = batches[:1]
				case "reordered":
					batches[0], batches[1] = batches[1], batches[0]
				case "duplicate":
					batches[1] = batches[0]
				case "extra":
					batches = append(batches, batches[0])
				}
				if mode != "missing" && mode != "error-missing" {
					response.Transport = &TransportMetadata{Released: batches}
				}
				if strings.HasPrefix(mode, "error-") {
					response.Kind = KindError
					response.Data = []byte(`{"message":"worker failed"}`)
				}
				peerDone <- peer.writeFrame(response)
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, err := client.SendRequest(ctx, "attached", nil, full, Bytes([]byte{0, 0xff, 0x80}))
			if strings.HasPrefix(mode, "error-") != (err != nil) {
				t.Fatalf("unexpected request result: %v", err)
			}
			if err := <-peerDone; err != nil {
				t.Fatal(err)
			}
			wantReleased := mode == "release" || mode == "error-release"
			for i := range 2 {
				if pool.slots[i].busy == wantReleased {
					t.Fatalf("wrong release outcome for slot %d: busy=%v, mode=%s", i, pool.slots[i].busy, mode)
				}
			}
		})
	}
}

func TestChannelResponseAttachmentsSeparateRequestOwnership(t *testing.T) {
	client, peer := newChannelPair(t)
	pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+2*MemorySlotSize)}}
	client.memory, client.memoryInitialized = pool, true
	client.SetInboundHandler(func(_ context.Context, msg *Message) (any, error) {
		if msg.Kind == "replyBytes" {
			return ResponseWithAttachments("reply", Bytes([]byte{0, 255, 128})), nil
		}
		return true, nil
	})
	client.Start()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.SendRequest(ctx, "requestBytes", nil, Bytes([]byte("request")))
		done <- err
	}()
	request, err := ReadFrame(peer.reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.writeFrame(&Message{Kind: "replyBytes", ID: request.ID}); err != nil {
		t.Fatal(err)
	}
	response, err := ReadFrame(peer.reader)
	if err != nil {
		t.Fatal(err)
	}
	if response.Kind != KindResponse || response.ID != request.ID || string(response.Data) != `"reply"` || response.Transport == nil || len(response.Attachments) != 1 {
		t.Fatalf("unexpected attachment response: %+v", response)
	}
	batches := response.Transport.Batches
	if got := readMemoryRange(t, pool, batches, *response.Attachments[0].Range); !bytes.Equal(got, []byte{0, 255, 128}) {
		t.Fatalf("response bytes changed: %v", got)
	}
	barrier := func() {
		t.Helper()
		if err := peer.writeFrame(&Message{Kind: "barrier", ID: request.ID + 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFrame(peer.reader); err != nil {
			t.Fatal(err)
		}
	}
	ack := func(response bool, released []MemoryBatch) {
		t.Helper()
		if err := peer.writeFrame(&Message{Kind: KindTransportRelease, ID: request.ID, Transport: &TransportMetadata{Released: released, Response: response}}); err != nil {
			t.Fatal(err)
		}
		barrier()
	}
	ack(false, batches)
	ack(true, request.Transport.Batches)
	if len(client.published) != 2 {
		t.Fatal("a response ACK affected the same-ID request")
	}
	ack(true, batches)
	if len(client.published) != 1 || !pool.slots[request.Transport.Batches[0].Slot].busy || pool.slots[batches[0].Slot].busy {
		t.Fatal("response release did not preserve request ownership")
	}
	select {
	case err := <-done:
		t.Fatalf("response storage ACK resolved the unrelated request: %v", err)
	default:
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel result: %v", err)
	}
	ack(false, request.Transport.Batches)
	if len(client.published) != 0 {
		t.Fatal("late request release retained storage")
	}
}

func TestChannelCancelledAttachmentAcceptsOnlyExactLateAck(t *testing.T) {
	client, peer := newChannelPair(t)
	pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+64)}}
	client.memory = pool
	client.memoryInitialized = true
	client.SetInboundHandler(func(context.Context, *Message) (any, error) { return struct{}{}, nil })
	client.Start()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.SendRequest(ctx, "attached", nil, Text("snapshot"))
		done <- err
	}()
	request, err := ReadFrame(peer.reader)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel result: %v", err)
	}
	if request.Transport == nil || len(request.Transport.Batches) != 1 || !pool.slots[0].busy {
		t.Fatal("cancelled request prematurely released its memory")
	}
	barrier := func() {
		t.Helper()
		if err := peer.writeFrame(&Message{Kind: "barrier", ID: request.ID + 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFrame(peer.reader); err != nil {
			t.Fatal(err)
		}
	}
	// An unsolicited response cannot acknowledge another request's storage.
	if err := peer.writeFrame(&Message{Kind: KindResponse, ID: request.ID + 100, Transport: &TransportMetadata{Released: request.Transport.Batches}}); err != nil {
		t.Fatal(err)
	}
	barrier()
	if !pool.slots[0].busy {
		t.Fatal("unsolicited ACK released a live slot")
	}
	if err := peer.writeFrame(&Message{Kind: KindResponse, ID: request.ID, Transport: &TransportMetadata{Released: request.Transport.Batches}}); err != nil {
		t.Fatal(err)
	}
	barrier()
	if pool.slots[0].busy {
		t.Fatal("exact late ACK did not release the cancelled request's slot")
	}
	// Reuse advances the generation; a duplicate reply cannot reclaim it.
	reused, _ := pool.store([]Attachment{Text("next")})
	if len(reused) != 1 || reused[0].Generation <= request.Transport.Batches[0].Generation {
		t.Fatal("slot did not become reusable after the late ACK")
	}
	if err := peer.writeFrame(&Message{Kind: KindResponse, ID: request.ID, Transport: &TransportMetadata{Released: request.Transport.Batches}}); err != nil {
		t.Fatal(err)
	}
	barrier()
	if !pool.slots[0].busy {
		t.Fatal("duplicate ACK released a later generation")
	}
}

func TestChannelDeferredAttachmentRelease(t *testing.T) {
	for _, outcome := range []string{"response", "error", "cancel", "release-before-result"} {
		t.Run(outcome, func(t *testing.T) {
			client, peer := newChannelPair(t)
			pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+64)}}
			for i := 1; i < MemorySlotCount; i++ {
				pool.slots[i].busy = true
			}
			client.memory, client.memoryInitialized = pool, true
			client.SetInboundHandler(func(context.Context, *Message) (any, error) { return struct{}{}, nil })
			client.Start()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := client.SendRequest(ctx, "attached", nil, Text("snapshot"))
				done <- err
			}()
			request, err := ReadFrame(peer.reader)
			if err != nil {
				t.Fatal(err)
			}
			batches := request.Transport.Batches
			barrier := func() {
				t.Helper()
				if err := peer.writeFrame(&Message{Kind: "barrier", ID: request.ID + 1}); err != nil {
					t.Fatal(err)
				}
				if _, err := ReadFrame(peer.reader); err != nil {
					t.Fatal(err)
				}
			}
			reply := func() {
				t.Helper()
				kind := KindResponse
				if outcome == "error" {
					kind = KindError
				}
				if err := peer.writeFrame(&Message{Kind: kind, ID: request.ID}); err != nil {
					t.Fatal(err)
				}
			}
			if outcome == "cancel" {
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("cancel result: %v", err)
				}
				reply()
			} else if outcome != "release-before-result" {
				reply()
				if err := <-done; (err != nil) != (outcome == "error") {
					t.Fatalf("request result: %v", err)
				}
			}
			barrier()
			if !pool.slots[0].busy || len(client.published) != 1 {
				t.Fatal("result/cancel lost ownership before reader completion")
			}
			if full, _ := pool.store([]Attachment{Text("must remain inline")}); len(full) != 0 {
				t.Fatal("live reader's slot was reused")
			}
			ack := func(id int, released []MemoryBatch) {
				t.Helper()
				if err := peer.writeFrame(&Message{Kind: KindTransportRelease, ID: id, Transport: &TransportMetadata{Released: released}}); err != nil {
					t.Fatal(err)
				}
				barrier()
			}
			ack(request.ID+100, batches)
			for _, invalid := range [][]MemoryBatch{
				{{Slot: 1, Generation: batches[0].Generation, Length: batches[0].Length}},
				{{Slot: 0, Generation: batches[0].Generation + 1, Length: batches[0].Length}},
				{{Slot: 0, Generation: batches[0].Generation, Length: batches[0].Length + 1}},
				{batches[0], batches[0]},
			} {
				ack(request.ID, invalid)
				if !pool.slots[0].busy || len(client.published) != 1 {
					t.Fatal("invalid ACK lost or released ownership")
				}
			}
			ack(request.ID, batches)
			if pool.slots[0].busy || len(client.published) != 0 {
				t.Fatal("deferred ACK did not reclaim the completed lease")
			}
			if outcome == "release-before-result" {
				select {
				case err := <-done:
					t.Fatalf("storage ACK resolved an application request: %v", err)
				default:
				}
				reply()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			reused, _ := pool.store([]Attachment{Text("next")})
			if len(reused) != 1 || reused[0].Generation <= batches[0].Generation {
				t.Fatal("deferred completion did not restore capacity")
			}
			ack(request.ID, batches)
			if !pool.slots[0].busy {
				t.Fatal("duplicate ACK freed a newer generation")
			}
		})
	}
}

func TestChannelRejectsMalformedDeferredRelease(t *testing.T) {
	for _, message := range []Message{
		{Kind: KindTransportRelease, ID: 1},
		{Kind: KindTransportRelease, ID: 0, Transport: &TransportMetadata{Released: []MemoryBatch{{}}}},
		{Kind: KindTransportRelease, ID: 1, Data: []byte(`null`), Transport: &TransportMetadata{Released: []MemoryBatch{{}}}},
		{Kind: KindTransportRelease, ID: 1, Attachments: []AttachmentData{{Text: new("payload")}}, Transport: &TransportMetadata{Released: []MemoryBatch{{}}}},
		{Kind: KindTransportRelease, ID: 1, Transport: &TransportMetadata{Mapping: &MemoryMapping{}, Released: []MemoryBatch{{}}}},
		{Kind: KindResponse, ID: 1, Transport: &TransportMetadata{Response: true, Released: []MemoryBatch{{}}}},
	} {
		client, _ := newChannelPair(t)
		client.dispatch(&message)
		select {
		case <-client.Done():
		default:
			t.Fatalf("malformed release did not close channel: %+v", message)
		}
	}
}

func TestReadFrameRejectsMalformedAttachmentEnvelopes(t *testing.T) {
	for _, body := range []string{
		`null`,
		`{"kind":"request","id":1,"attachments":null}`,
		`{"kind":"request","id":1,"attachments":{}}`,
		`{"kind":"request","id":1,"attachments":[null]}`,
		`{"kind":"request","id":1,"attachments":[{}]}`,
		`{"kind":"request","id":1,"attachments":[{"text":null}]}`,
		`{"kind":"request","id":1,"attachments":[{"bytes":null}]}`,
		`{"kind":"request","id":1,"attachments":[{"range":null}]}`,
		`{"kind":"request","id":1,"attachments":[{"text":"","bytes":""}]}`,
		`{"kind":"request","id":1,"attachments":[{"text":null,"bytes":"AA=="}]}`,
		`{"kind":"request","id":1,"attachments":[{"text":"x","range":{"offset":0,"length":1}}]}`,
		`{"kind":"request","id":1,"attachments":[{"bytes":"AA==","range":null}]}`,
		`{"kind":"request","id":1,"attachments":[{"text":false}]}`,
		`{"kind":"request","id":1,"attachments":[{"bytes":[0,255]}]}`,
		`{"kind":"request","id":1,"attachments":[{"bytes":"AA"}]}`,
		`{"kind":"request","id":1,"attachments":[{"bytes":"AB=="}]}`,
		`{"kind":"request","id":1,"attachments":[{"bytes":"AA==\n"}]}`,
		`{"kind":"request","id":1,"transport":null}`,
		`{"kind":"request","id":1,"transport":[]}`,
		`{"kind":"request","id":1,"transport":{"batches":null}}`,
		`{"kind":"request","id":1,"transport":{"batches":[]}}`,
	} {
		t.Run(body, func(t *testing.T) {
			var wire bytes.Buffer
			var hdr [FrameHeaderSize]byte
			binary.LittleEndian.PutUint32(hdr[:], uint32(len(body)))
			wire.Write(hdr[:])
			wire.WriteString(body)
			if _, err := ReadFrame(bufio.NewReader(&wire)); err == nil {
				t.Fatal("malformed attachment envelope was accepted")
			}
		})
	}
}

func TestChannelReceivesInlineAttachmentsAndKeepsPayloadOpaque(t *testing.T) {
	client, peer := newChannelPair(t)
	client.SetInboundHandler(func(_ context.Context, msg *Message) (any, error) {
		if string(msg.Data) != `[true,{"unrelated":[1,"two"]}]` || len(msg.Attachments) != 3 {
			return nil, errors.New("transport changed the application payload")
		}
		if msg.Attachments[0].Text == nil || *msg.Attachments[0].Text != "" || msg.Attachments[1].Bytes == nil || len(*msg.Attachments[1].Bytes) != 0 || msg.Attachments[2].Bytes == nil || !bytes.Equal(*msg.Attachments[2].Bytes, []byte{0, 0xff, 0x80}) {
			return nil, errors.New("inline attachment contents or types changed")
		}
		return true, nil
	})
	client.Start()
	peer.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	response, err := peer.SendRequest(ctx, "opaque", []any{true, map[string]any{"unrelated": []any{1, "two"}}}, Text(""), Bytes(nil), Bytes([]byte{0, 0xff, 0x80}))
	if err != nil || string(response.Data) != "true" {
		t.Fatalf("valid inline request failed: response=%+v error=%v", response, err)
	}
}

func TestChannelRejectsSharedInboundAttachmentsBeforeRouting(t *testing.T) {
	for _, kind := range []MessageKind{"request", "notification", KindResponse, KindError} {
		for _, batch := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/batches=%v", kind, batch), func(t *testing.T) {
				client, peer := newChannelPair(t)
				var calls atomic.Int32
				client.SetInboundHandler(func(context.Context, *Message) (any, error) {
					calls.Add(1)
					return struct{}{}, nil
				})
				client.RegisterNotification(kind, func(*Message) { calls.Add(1) })
				client.Start()
				msg := &Message{Kind: kind, ID: 1}
				if kind == "notification" {
					msg.ID = 0
				}
				if batch {
					msg.Transport = &TransportMetadata{Batches: []MemoryBatch{{Slot: 0, Generation: 1, Length: 1}}}
				} else {
					msg.Attachments = []AttachmentData{{Range: &MemoryRange{Offset: 0, Length: 1}}}
				}
				if err := peer.writeFrame(msg); err != nil {
					t.Fatal(err)
				}
				select {
				case <-client.Done():
				case <-time.After(2 * time.Second):
					t.Fatal("unsupported shared attachment entered application routing")
				}
				if calls.Load() != 0 || !strings.Contains(client.closeErr.Error(), "shared inbound attachments") {
					t.Fatalf("invalid shared input was not rejected at the transport boundary: calls=%d, close=%v", calls.Load(), client.closeErr)
				}
			})
		}
	}
}

func TestChannelMemoryBootstrapBeforeHandlerAndOnlyOnce(t *testing.T) {
	client, peer := newChannelPair(t)
	var calls atomic.Int32
	client.SetInboundHandler(func(_ context.Context, _ *Message) (any, error) {
		calls.Add(1)
		client.mu.Lock()
		initialized, memory := client.memoryInitialized, client.memory
		client.mu.Unlock()
		if !initialized || memory != nil {
			return nil, errors.New("unavailable mapping was not initialized before the handler")
		}
		return true, nil
	})
	client.Start()
	if err := peer.writeFrame(&Message{Kind: KindTransportConfig, ID: 1}); err != nil {
		t.Fatal(err)
	}
	configuration, err := ReadFrame(peer.reader)
	if err != nil {
		t.Fatal(err)
	}
	var layout MemoryConfiguration
	if err := configuration.Decode(&layout); err != nil {
		t.Fatal(err)
	}
	if configuration.Kind != KindResponse || configuration.ID != 1 || layout != memoryConfiguration(false) {
		t.Fatalf("incorrect runtime storage configuration: %+v, %+v", configuration, layout)
	}
	// Even malformed control requests must not install a mapping or dispatch
	// application work before the actual initialization request.
	if err := peer.writeFrame(&Message{Kind: KindTransportConfig, ID: 2, Transport: &TransportMetadata{Mapping: &MemoryMapping{Version: MemoryVersion}}}); err != nil {
		t.Fatal(err)
	}
	rejected, err := ReadFrame(peer.reader)
	if err != nil {
		t.Fatal(err)
	}
	if rejected.Kind != KindError || rejected.ID != 2 {
		t.Fatalf("accepted malformed configuration request: %+v", rejected)
	}
	client.mu.Lock()
	initialized := client.memoryInitialized
	client.mu.Unlock()
	if initialized || calls.Load() != 0 {
		t.Fatal("configuration lookup consumed the mapping bootstrap or invoked the application")
	}
	// Invalid handles/FDs reject on every OS without closing unrelated handles.
	descriptor := &MemoryMapping{Version: MemoryVersion, FD: MemoryInheritedFD + 1, Handle: "invalid", ProcessID: 1}
	for id := range 2 {
		if err := peer.writeFrame(&Message{Kind: "init", ID: id + 3, Transport: &TransportMetadata{Mapping: descriptor}}); err != nil {
			t.Fatal(err)
		}
		response, err := ReadFrame(peer.reader)
		if err != nil {
			t.Fatal(err)
		}
		want := KindResponse
		if id == 1 {
			want = KindError
		}
		if response.Kind != want {
			t.Fatalf("bootstrap response %d: %s", id, response.Kind)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("repeated memory bootstrap reached the application handler")
	}
}

func TestChannelAbsentInitialMappingCannotBeInstalledLater(t *testing.T) {
	client, peer := newChannelPair(t)
	var calls atomic.Int32
	client.SetInboundHandler(func(_ context.Context, _ *Message) (any, error) {
		calls.Add(1)
		return true, nil
	})
	client.Start()
	requests := []*Message{
		{Kind: "init", ID: 1},
		{Kind: "late", ID: 2, Transport: &TransportMetadata{Mapping: &MemoryMapping{Version: MemoryVersion}}},
		{Kind: "ordinary", ID: 3},
	}
	for i, request := range requests {
		if err := peer.writeFrame(request); err != nil {
			t.Fatal(err)
		}
		response, err := ReadFrame(peer.reader)
		if err != nil {
			t.Fatal(err)
		}
		want := KindResponse
		if i == 1 {
			want = KindError
		}
		if response.Kind != want {
			t.Fatalf("response %d: %s", i, response.Kind)
		}
	}
	if calls.Load() != 2 || client.memory != nil {
		t.Fatal("late bootstrap reached the handler or changed the inline backend")
	}
}

func TestChannelCloseJoinsMemoryWriter(t *testing.T) {
	entered, finish := make(chan struct{}), make(chan struct{})
	var unmapped atomic.Bool
	pool := &memoryPool{mapping: memoryMapping{
		data: make([]byte, MemoryHeaderSize+64),
		commitSlot: func(int) error {
			close(entered)
			<-finish
			return nil
		},
		unmap: func() error { unmapped.Store(true); return nil },
	}}
	client := NewChannel(strings.NewReader(""), io.Discard)
	client.memory = pool
	sent := make(chan error, 1)
	go func() {
		_, err := client.SendRequest(context.Background(), "attached", nil, Text("snapshot"))
		sent <- err
	}()
	<-entered
	closed := make(chan struct{})
	go func() { _ = client.Close(); close(closed) }()
	<-client.Done()
	select {
	case <-closed:
		t.Error("Close returned before the memory writer")
	default:
	}
	if unmapped.Load() {
		t.Error("mapping was removed during an active memory write")
	}
	close(finish)
	<-closed
	if err := <-sent; err == nil || !unmapped.Load() || client.memory != nil {
		t.Fatalf("memory shutdown did not finish: send=%v, unmapped=%v", err, unmapped.Load())
	}
	if err := client.initializeMemory(&TransportMetadata{Mapping: &MemoryMapping{Version: MemoryVersion}}); err == nil {
		t.Fatal("closed channel accepted a mapping")
	}
}

// newChannelPair wires two channels back-to-back over two io.Pipes so they
// can talk to each other in-process (A writes → B reads, and vice versa).
// Returned channels are NOT started; the caller sets handlers then Start()s.
func newChannelPair(t *testing.T) (a *Channel, b *Channel) {
	t.Helper()
	abR, abW := io.Pipe() // A → B
	baR, baW := io.Pipe() // B → A
	a = NewChannel(baR, abW)
	b = NewChannel(abR, baW)
	t.Cleanup(func() {
		_ = a.Close()
		_ = b.Close()
		_ = abW.Close()
		_ = baW.Close()
	})
	return a, b
}

type greetReq struct {
	Name string `json:"name"`
}
type greetResp struct {
	Greeting string `json:"greeting"`
}

func TestChannel_RequestResponse(t *testing.T) {
	a, b := newChannelPair(t)
	b.SetInboundHandler(func(_ context.Context, msg *Message) (any, error) {
		var req greetReq
		if err := msg.Decode(&req); err != nil {
			return nil, err
		}
		if msg.Kind != "greet" {
			t.Errorf("unexpected kind %q", msg.Kind)
		}
		return greetResp{Greeting: "hi " + req.Name}, nil
	})
	a.Start()
	b.Start()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := a.SendRequest(ctx, "greet", greetReq{Name: "world"})
	if err != nil {
		t.Fatalf("SendRequest: %v", err)
	}
	if resp.Kind != KindResponse {
		t.Fatalf("expected response kind, got %q", resp.Kind)
	}
	var out greetResp
	if err := resp.Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Greeting != "hi world" {
		t.Fatalf("got %q", out.Greeting)
	}
}

func TestChannel_InboundError(t *testing.T) {
	for _, test := range []struct {
		name    string
		message string
		want    string
	}{
		{name: "message", message: "invalid config: boom", want: "invalid config: boom"},
		{name: "empty", want: "request failed"},
		{name: "user prefix", message: "ipc: peer error: from config", want: "ipc: peer error: from config"},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, b := newChannelPair(t)
			b.SetInboundHandler(func(_ context.Context, _ *Message) (any, error) {
				return nil, errors.New(test.message)
			})
			a.Start()
			b.Start()

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, err := a.SendRequest(ctx, "boom", nil)
			if err == nil {
				t.Fatal("expected error from peer handler")
				return
			}
			if got := err.Error(); got != test.want {
				t.Fatalf("handler error = %q, want %q", got, test.want)
			}
		})
	}
}

func TestChannel_Notification(t *testing.T) {
	a, b := newChannelPair(t)
	got := make(chan string, 1)
	b.RegisterNotification("log", func(msg *Message) {
		var s struct {
			Text string `json:"text"`
		}
		_ = msg.Decode(&s)
		got <- s.Text
	})
	a.Start()
	b.Start()

	if err := a.SendNotification("log", map[string]string{"text": "hello"}); err != nil {
		t.Fatalf("SendNotification: %v", err)
	}
	select {
	case s := <-got:
		if s != "hello" {
			t.Fatalf("got %q", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notification not delivered")
	}
}

func TestChannel_ContextCancel(t *testing.T) {
	a, b := newChannelPair(t)
	// Handler never replies (blocks), so the request only ends via ctx.
	block := make(chan struct{})
	b.SetInboundHandler(func(_ context.Context, _ *Message) (any, error) {
		<-block
		return struct{}{}, nil
	})
	t.Cleanup(func() { close(block) })
	a.Start()
	b.Start()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := a.SendRequest(ctx, "hang", nil)
	if err == nil {
		t.Fatal("expected ctx cancel error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
}

func TestChannel_CloseRejectsPending(t *testing.T) {
	a, b := newChannelPair(t)
	block := make(chan struct{})
	b.SetInboundHandler(func(_ context.Context, _ *Message) (any, error) {
		<-block
		return struct{}{}, nil
	})
	t.Cleanup(func() { close(block) })
	a.Start()
	b.Start()

	errCh := make(chan error, 1)
	go func() {
		_, err := a.SendRequest(context.Background(), "hang", nil)
		errCh <- err
	}()
	time.Sleep(50 * time.Millisecond) // let the request register + write
	_ = a.Close()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected close error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending request not rejected on close")
	}
}

func TestFrame_RoundTrip(t *testing.T) {
	src, err := NewMessage("hello", 7, map[string]int{"x": 42})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WriteFrame(&buf, src); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	got, err := ReadFrame(bufio.NewReader(&buf))
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if got.Kind != "hello" || got.ID != 7 {
		t.Fatalf("got kind=%q id=%d", got.Kind, got.ID)
	}
	var v struct {
		X int `json:"x"`
	}
	if err := got.Decode(&v); err != nil || v.X != 42 {
		t.Fatalf("decode mismatch: v=%+v err=%v", v, err)
	}
}

type shortWriteWriter struct {
	failCall int
	failN    func(int) int
	failErr  error
	calls    int
}

func (w *shortWriteWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls == w.failCall {
		return w.failN(len(p)), w.failErr
	}
	return len(p), nil
}

func TestWriteFrame_RejectsShortWrites(t *testing.T) {
	msg, err := NewMessage("hello", 7, map[string]int{"x": 42})
	if err != nil {
		t.Fatal(err)
	}
	writeBoom := errors.New("write boom")
	tests := []struct {
		name     string
		failCall int
		failN    func(int) int
		failErr  error
		want     error
	}{
		{"partial inside header", 1, func(int) int { return 2 }, nil, io.ErrShortWrite},
		{"partial at header boundary", 1, func(int) int { return FrameHeaderSize }, nil, io.ErrShortWrite},
		{"partial in body", 1, func(n int) int { return n - 1 }, nil, io.ErrShortWrite},
		{"zero nil", 1, func(int) int { return 0 }, nil, io.ErrShortWrite},
		{"full with error", 1, func(n int) int { return n }, writeBoom, writeBoom},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			writer := &shortWriteWriter{
				failCall: test.failCall,
				failN:    test.failN,
				failErr:  test.failErr,
			}
			err := WriteFrame(writer, msg)
			if !errors.Is(err, test.want) {
				t.Fatalf("WriteFrame error = %v, want %v", err, test.want)
			}
			if writer.calls != 1 {
				t.Fatalf("WriteFrame write calls = %d, want 1", writer.calls)
			}
		})
	}
}

func TestWriteFrame_SingleWriteAndDirectEnvelopeParity(t *testing.T) {
	// Drift guard: if any field is added to these envelope structs, update
	// appendMessageJSON and these counts together.
	if got := reflect.TypeFor[Message]().NumField(); got != 6 {
		t.Fatalf("Message field count = %d, want 6; update appendMessageJSON", got)
	}
	if got := reflect.TypeFor[AttachmentData]().NumField(); got != 3 {
		t.Fatalf("AttachmentData field count = %d, want 3; update appendMessageJSON", got)
	}
	if got := reflect.TypeFor[MemoryRange]().NumField(); got != 2 {
		t.Fatalf("MemoryRange field count = %d, want 2; update appendMessageJSON", got)
	}
	if got := reflect.TypeFor[TransportMetadata]().NumField(); got != 4 {
		t.Fatalf("TransportMetadata field count = %d, want 4; update appendMessageJSON", got)
	}
	if got := reflect.TypeFor[MemoryBatch]().NumField(); got != 3 {
		t.Fatalf("MemoryBatch field count = %d, want 3; update appendMessageJSON", got)
	}

	emptyStr := ""
	emptyBytes := []byte{}
	rawBytes := []byte{0, 1, 255}
	msgFromNew, err := newCompactMessage("pluginLint", 12, map[string]any{
		"html": "<div>a & b</div>",
		"list": []int{1, 2, 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgFromNew.Attachments = []AttachmentData{
		{Range: &MemoryRange{Offset: 0, Length: 1024}},
		{Range: &MemoryRange{Offset: 1024, Length: 2048}},
	}
	msgFromNew.Transport = &TransportMetadata{
		Batches: []MemoryBatch{{Slot: 2, Generation: 5, Length: 3072}},
	}

	cases := []struct {
		name string
		msg  *Message
	}{
		{"no data", &Message{Kind: KindExit, ID: 0}},
		{"new message with shared range and transport", msgFromNew},
		{"negative id and special kind html", &Message{Kind: MessageKind("a<b&c>d"), ID: -3}},
		{"special kind quotes backslash ctrl unicode", &Message{Kind: MessageKind("k\"\\\n\t\x00世界\u2028\u2029\xff"), ID: 9}},
		{"manual non-compact raw data", &Message{Kind: "raw", ID: 4, Data: json.RawMessage("  {\n  \"x\" : [ 1, 2 ], \"s\": \"<>&\" \n}  ")}},
		{"manual null data", &Message{Kind: "nullData", ID: 5, Data: json.RawMessage("null")}},
		{"inline attachments", &Message{
			Kind: "inline",
			ID:   6,
			Attachments: []AttachmentData{
				{Text: &emptyStr},
				{Bytes: &emptyBytes},
				{Bytes: &rawBytes},
				{Range: &MemoryRange{Offset: 10, Length: 20}},
			},
		}},
		{"transport released and response", &Message{
			Kind: KindTransportRelease,
			ID:   7,
			Transport: &TransportMetadata{
				Released: []MemoryBatch{{Slot: 0, Generation: 1, Length: 42}},
				Response: true,
			},
		}},
		{"transport empty struct", &Message{Kind: "emptyT", ID: 8, Transport: &TransportMetadata{}}},
		{"transport with mapping", &Message{
			Kind: "map",
			ID:   9,
			Transport: &TransportMetadata{
				Mapping: &MemoryMapping{Version: 1, FD: 3, ProcessID: 99},
			},
		}},
		{"oversized non-pooled frame", func() *Message {
			m, err := NewMessage("big", 10, map[string]string{"blob": strings.Repeat("z", maxPooledFrameCap+4096)})
			if err != nil {
				t.Fatal(err)
			}
			return m
		}()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantBody, err := marshalJSON(tc.msg)
			if err != nil {
				t.Fatalf("marshalJSON: %v", err)
			}
			var recorded [][]byte
			writer := &recordingWriter{chunks: &recorded}
			if err := WriteFrame(writer, tc.msg); err != nil {
				t.Fatalf("WriteFrame: %v", err)
			}
			if len(recorded) != 1 {
				t.Fatalf("WriteFrame made %d Write calls, want 1", len(recorded))
			}
			wire := recorded[0]
			if len(wire) < FrameHeaderSize {
				t.Fatalf("frame shorter than header: %d", len(wire))
			}
			gotLen := binary.LittleEndian.Uint32(wire[:FrameHeaderSize])
			gotBody := wire[FrameHeaderSize:]
			if int(gotLen) != len(gotBody) {
				t.Fatalf("length prefix = %d, actual body len = %d", gotLen, len(gotBody))
			}
			if !bytes.Equal(gotBody, wantBody) {
				t.Fatalf("encoded body mismatch:\ngot : %s\nwant: %s", gotBody, wantBody)
			}
			// Round-trip through ReadFrame.
			decoded, err := ReadFrame(bufio.NewReader(bytes.NewReader(wire)))
			if err != nil {
				t.Fatalf("ReadFrame: %v", err)
			}
			if decoded.ID != tc.msg.ID {
				t.Fatalf("decoded ID = %d, want %d", decoded.ID, tc.msg.ID)
			}
		})
	}

	// Malformed raw Data must fail just like encoding/json.
	for _, bad := range []string{"{bad", "   ", `{"unterminated`} {
		if err := WriteFrame(io.Discard, &Message{Kind: "bad", ID: 1, Data: json.RawMessage(bad)}); err == nil {
			t.Fatalf("expected error for malformed Data %q", bad)
		}
	}
	// Mutating Data in place on a caller-owned NewMessage must still be
	// rejected rather than bypassing JSON validation via compactData.
	mutated, err := NewMessage("mutated", 1, map[string]string{"ok": "123456"})
	if err != nil {
		t.Fatal(err)
	}
	copy(mutated.Data, "INVALID")
	if err := WriteFrame(io.Discard, mutated); err == nil {
		t.Fatal("expected WriteFrame error after in-place mutation of NewMessage.Data")
	}
	if err := WriteFrame(io.Discard, nil); err == nil {
		t.Fatal("expected error for nil Message")
	}

	// Verify NewChannel configures a 64 KiB read buffer.
	ch := NewChannel(bytes.NewReader(nil), io.Discard)
	if ch.reader.Size() != 64*1024 {
		t.Fatalf("NewChannel reader buffer size = %d, want %d", ch.reader.Size(), 64*1024)
	}

	// Concurrent WriteFrame under -race exercises frameBufPool reuse safely.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 64 {
				m, err := NewMessage("concurrent", id*100+i, map[string]int{"g": id, "i": i})
				if err != nil {
					t.Errorf("NewMessage: %v", err)
					return
				}
				var buf bytes.Buffer
				if err := WriteFrame(&buf, m); err != nil {
					t.Errorf("WriteFrame: %v", err)
					return
				}
				got, err := ReadFrame(bufio.NewReader(&buf))
				if err != nil || got.ID != m.ID {
					t.Errorf("ReadFrame: got=%+v err=%v", got, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

type recordingWriter struct {
	chunks *[][]byte
}

func (w *recordingWriter) Write(p []byte) (int, error) {
	*w.chunks = append(*w.chunks, bytes.Clone(p))
	return len(p), nil
}

// TestNewMessage_NilContainerPayloadOmitted pins the wire-parity fix: a nil
// map/slice/pointer (and untyped nil) is "no payload" → the data field is
// omitted, matching Node where `undefined` is dropped by JSON.stringify. An
// EMPTY but non-nil container still marshals to `{}` / `[]`.
func TestNewMessage_NilContainerPayloadOmitted(t *testing.T) {
	cases := []struct {
		name     string
		payload  any
		wantData bool
	}{
		{"untyped nil", nil, false},
		{"nil map", map[string]any(nil), false},
		{"nil slice", []int(nil), false},
		{"nil pointer", (*struct{ X int })(nil), false},
		{"empty map", map[string]any{}, true},
		{"empty slice", []int{}, true},
		{"non-empty map", map[string]any{"a": 1}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := NewMessage("k", 1, tc.payload)
			if err != nil {
				t.Fatalf("NewMessage: %v", err)
			}
			if gotData := len(msg.Data) > 0; gotData != tc.wantData {
				t.Errorf("data present = %v, want %v (Data=%q)", gotData, tc.wantData, msg.Data)
			}
		})
	}
}

func TestReadFrame_EOF(t *testing.T) {
	// Empty reader → clean io.EOF (unwrapped, so callers can detect close).
	_, err := ReadFrame(bufio.NewReader(bytes.NewReader(nil)))
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF, got %v", err)
	}
}

// ── robustness regressions (aligning with the Node IpcClient) ──

func TestChannel_RegisterAfterStartPanics(t *testing.T) {
	a, _ := newChannelPair(t)
	a.Start()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic when registering a handler after Start")
		}
	}()
	a.SetInboundHandler(func(context.Context, *Message) (any, error) { return struct{}{}, nil })
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("write boom") }

type gatedFrameWriter struct {
	mu          sync.Mutex
	buf         bytes.Buffer
	calls       int
	bodyEntered chan struct{}
	releaseBody chan struct{}
	releaseOnce sync.Once
}

func newGatedFrameWriter() *gatedFrameWriter {
	return &gatedFrameWriter{
		bodyEntered: make(chan struct{}),
		releaseBody: make(chan struct{}),
	}
}

func (w *gatedFrameWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.calls++
	call := w.calls
	w.mu.Unlock()
	if call == 1 {
		close(w.bodyEntered)
		<-w.releaseBody
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *gatedFrameWriter) release() {
	w.releaseOnce.Do(func() { close(w.releaseBody) })
}

func (w *gatedFrameWriter) bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return bytes.Clone(w.buf.Bytes())
}

func writeInboundRequest(t *testing.T, w io.Writer, kind MessageKind, id int) {
	t.Helper()
	msg, err := NewMessage(kind, id, struct{}{})
	if err != nil {
		t.Fatalf("NewMessage: %v", err)
	}
	if err := WriteFrame(w, msg); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
}

func TestChannel_ResponseReceiptWaitsForCompleteFrame(t *testing.T) {
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	writer := newGatedFrameWriter()
	t.Cleanup(writer.release)

	receiptCh := make(chan *ResponseReceipt, 1)
	c := NewChannel(inR, writer)
	c.SetInboundHandler(func(context.Context, *Message) (any, error) {
		response, receipt := TrackResponse(map[string]any{"ok": true})
		receiptCh <- receipt
		return response, nil
	})
	c.Start()
	t.Cleanup(func() { _ = c.Close() })

	writeInboundRequest(t, inW, "init", 1)
	receipt := <-receiptCh
	select {
	case <-writer.bodyEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("response body write did not reach the gate")
	}
	select {
	case <-receipt.Done():
		t.Fatal("receipt completed before the response body write returned")
	default:
	}

	writer.release()
	select {
	case <-receipt.Done():
		if err := receipt.Err(); err != nil {
			t.Fatalf("response receipt: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("receipt did not complete after the full response write")
	}

	msg, err := ReadFrame(bufio.NewReader(bytes.NewReader(writer.bytes())))
	if err != nil {
		t.Fatalf("read committed response: %v", err)
	}
	if msg.Kind != KindResponse || msg.ID != 1 {
		t.Fatalf("committed frame = kind %q id %d, want response id 1", msg.Kind, msg.ID)
	}
}

func TestChannel_ResponseReceiptWithAttachments(t *testing.T) {
	t.Run("waits for complete attachment frame", func(t *testing.T) {
		inR, inW := io.Pipe()
		t.Cleanup(func() { _ = inW.Close() })
		writer := newGatedFrameWriter()
		t.Cleanup(writer.release)

		receiptCh := make(chan *ResponseReceipt, 1)
		c := NewChannel(inR, writer)
		c.SetInboundHandler(func(context.Context, *Message) (any, error) {
			response, receipt := TrackResponse(ResponseWithAttachments(map[string]any{"ok": true}, Bytes([]byte("reply"))))
			receiptCh <- receipt
			return response, nil
		})
		c.Start()
		t.Cleanup(func() { _ = c.Close() })

		writeInboundRequest(t, inW, "init", 1)
		receipt := <-receiptCh
		select {
		case <-writer.bodyEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("attachment response body write did not reach the gate")
		}
		select {
		case <-receipt.Done():
			t.Fatal("receipt completed before attachment response body write returned")
		default:
		}
		writer.release()
		select {
		case <-receipt.Done():
			if err := receipt.Err(); err != nil {
				t.Fatalf("attachment response receipt: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("attachment response receipt did not complete")
		}
		msg, err := ReadFrame(bufio.NewReader(bytes.NewReader(writer.bytes())))
		if err != nil {
			t.Fatalf("read committed attachment response: %v", err)
		}
		if msg.Kind != KindResponse || msg.ID != 1 || len(msg.Attachments) != 1 || msg.Attachments[0].Bytes == nil || !bytes.Equal(*msg.Attachments[0].Bytes, []byte("reply")) {
			t.Fatalf("committed attachment frame = %+v", msg)
		}
	})

	t.Run("rejects request-output backed response attachment", func(t *testing.T) {
		inR, inW := io.Pipe()
		t.Cleanup(func() { _ = inW.Close() })
		var output bytes.Buffer

		receiptCh := make(chan *ResponseReceipt, 1)
		c := NewChannel(inR, &output)
		t.Cleanup(func() { _ = c.Close() })
		c.memory = &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+MemorySlotSize)}}
		c.memoryInitialized = true
		out, err := c.NewRequestOutput(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = out.Close() }()
		leased := out.Bytes(out.Allocate(4))

		c.SetInboundHandler(func(context.Context, *Message) (any, error) {
			response, receipt := TrackResponse(ResponseWithAttachments(map[string]any{"ok": true}, leased))
			receiptCh <- receipt
			return response, nil
		})
		c.Start()

		writeInboundRequest(t, inW, "init", 1)
		receipt := <-receiptCh
		select {
		case <-receipt.Done():
			if err := receipt.Err(); err == nil || !strings.Contains(err.Error(), "must own their bytes") {
				t.Fatalf("receipt error = %v, want owned-bytes rejection", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("rejected attachment did not complete receipt")
		}
		msg, err := ReadFrame(bufio.NewReader(bytes.NewReader(output.Bytes())))
		if err != nil {
			t.Fatalf("read fallback error response: %v", err)
		}
		if msg.Kind != KindError || msg.ID != 1 {
			t.Fatalf("fallback frame = kind %q id %d, want error id 1", msg.Kind, msg.ID)
		}
	})
}

func TestChannel_ResponseReceiptReportsMarshalFailure(t *testing.T) {
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	var output bytes.Buffer

	receiptCh := make(chan *ResponseReceipt, 1)
	c := NewChannel(inR, &output)
	c.SetInboundHandler(func(context.Context, *Message) (any, error) {
		response, receipt := TrackResponse(func() {})
		receiptCh <- receipt
		return response, nil
	})
	c.Start()
	t.Cleanup(func() { _ = c.Close() })

	writeInboundRequest(t, inW, "init", 1)
	receipt := <-receiptCh
	select {
	case <-receipt.Done():
		if err := receipt.Err(); err == nil || !strings.Contains(err.Error(), "unsupported type") {
			t.Fatalf("receipt error = %v, want marshal failure", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("marshal failure did not complete the response receipt")
	}

	msg, err := ReadFrame(bufio.NewReader(bytes.NewReader(output.Bytes())))
	if err != nil {
		t.Fatalf("read fallback error response: %v", err)
	}
	if msg.Kind != KindError || msg.ID != 1 {
		t.Fatalf("fallback frame = kind %q id %d, want error id 1", msg.Kind, msg.ID)
	}
	if err := c.SendNotification("late", nil); err == nil {
		t.Fatal("tracked marshal failure did not seal later writes")
	}
}

func TestChannel_TrackedHandlerErrorCompletesReceipt(t *testing.T) {
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	var output bytes.Buffer
	receiptCh := make(chan *ResponseReceipt, 1)

	c := NewChannel(inR, &output)
	c.SetInboundHandler(func(context.Context, *Message) (any, error) {
		response, receipt := TrackResponse(map[string]any{"ignored": true})
		receiptCh <- receipt
		return response, errors.New("handler failed")
	})
	c.Start()
	t.Cleanup(func() { _ = c.Close() })

	writeInboundRequest(t, inW, "init", 1)
	receipt := <-receiptCh
	select {
	case <-receipt.Done():
		if err := receipt.Err(); err == nil || !strings.Contains(err.Error(), "handler failed") {
			t.Fatalf("receipt error = %v, want handler failure", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("tracked handler error did not complete the response receipt")
	}

	msg, err := ReadFrame(bufio.NewReader(bytes.NewReader(output.Bytes())))
	if err != nil {
		t.Fatalf("read handler error response: %v", err)
	}
	if msg.Kind != KindError || msg.ID != 1 {
		t.Fatalf("handler error frame = kind %q id %d, want error id 1", msg.Kind, msg.ID)
	}
	var responseErr ErrorResponseData
	if err := msg.Decode(&responseErr); err != nil {
		t.Fatalf("decode handler error: %v", err)
	}
	if responseErr.Message != "handler failed" {
		t.Fatalf("handler error message = %q, want %q", responseErr.Message, "handler failed")
	}
	if err := c.SendNotification("late", nil); !errors.Is(err, errTerminalResponse) {
		t.Fatalf("late write error = %v, want %v", err, errTerminalResponse)
	}
}

func TestChannel_ResponseReceiptReportsCloseBeforeWrite(t *testing.T) {
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	var output bytes.Buffer
	handlerRelease := make(chan struct{})

	receiptCh := make(chan *ResponseReceipt, 1)
	c := NewChannel(inR, &output)
	c.SetInboundHandler(func(context.Context, *Message) (any, error) {
		response, receipt := TrackResponse(map[string]any{"ok": true})
		receiptCh <- receipt
		<-handlerRelease
		return response, nil
	})
	c.Start()
	t.Cleanup(func() { _ = c.Close() })

	writeInboundRequest(t, inW, "init", 1)
	receipt := <-receiptCh
	_ = c.Close()
	close(handlerRelease)
	select {
	case <-receipt.Done():
		if err := receipt.Err(); err == nil {
			t.Fatal("receipt reported success after the channel closed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("closed channel did not complete the response receipt")
	}
	if output.Len() != 0 {
		t.Fatalf("closed channel wrote %d unexpected bytes", output.Len())
	}
}

type panicWriter struct{}

func (panicWriter) Write([]byte) (int, error) { panic("writer boom") }

func TestChannel_ResponseReceiptReportsWriterPanic(t *testing.T) {
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	receiptCh := make(chan *ResponseReceipt, 1)

	c := NewChannel(inR, panicWriter{})
	c.SetInboundHandler(func(context.Context, *Message) (any, error) {
		response, receipt := TrackResponse(map[string]any{"ok": true})
		receiptCh <- receipt
		return response, nil
	})
	c.Start()
	t.Cleanup(func() { _ = c.Close() })

	writeInboundRequest(t, inW, "init", 1)
	receipt := <-receiptCh
	select {
	case <-receipt.Done():
		if err := receipt.Err(); err == nil || !strings.Contains(err.Error(), "writer panicked") {
			t.Fatalf("receipt error = %v, want writer panic", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("writer panic did not complete the response receipt")
	}
	select {
	case <-c.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("writer panic did not close the channel")
	}
}

func TestChannel_TerminalResponseSealsLaterWrites(t *testing.T) {
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	writer := newGatedFrameWriter()
	t.Cleanup(writer.release)
	receiptCh := make(chan *ResponseReceipt, 1)

	c := NewChannel(inR, writer)
	c.SetInboundHandler(func(context.Context, *Message) (any, error) {
		response, receipt := TrackTerminalResponse(struct{}{})
		receiptCh <- receipt
		return response, nil
	})
	c.Start()
	t.Cleanup(func() { _ = c.Close() })

	writeInboundRequest(t, inW, KindExit, 1)
	receipt := <-receiptCh
	select {
	case <-writer.bodyEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("terminal response body write did not reach the gate")
	}

	lateResult := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() {
		_, err := c.SendRequest(ctx, "late", nil)
		lateResult <- err
	}()

	pendingDeadline := time.After(2 * time.Second)
	for {
		c.mu.Lock()
		pending := len(c.pending)
		c.mu.Unlock()
		if pending == 1 {
			break
		}
		select {
		case <-pendingDeadline:
			t.Fatal("late writer did not queue behind the terminal response")
		default:
			runtime.Gosched()
		}
	}
	select {
	case err := <-lateResult:
		t.Fatalf("queued writer returned before terminal response was released: %v", err)
	default:
	}

	writer.release()
	select {
	case <-receipt.Done():
		if err := receipt.Err(); err != nil {
			t.Fatalf("terminal response receipt: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("terminal response receipt did not complete")
	}

	select {
	case err := <-lateResult:
		if !errors.Is(err, errTerminalResponse) {
			t.Fatalf("queued write error = %v, want %v", err, errTerminalResponse)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued writer did not observe the terminal write seal")
	}
	reader := bufio.NewReader(bytes.NewReader(writer.bytes()))
	if _, err := ReadFrame(reader); err != nil {
		t.Fatalf("read terminal response: %v", err)
	}
	if _, err := ReadFrame(reader); !errors.Is(err, io.EOF) {
		t.Fatalf("unexpected frame after terminal response: %v", err)
	}

	_ = c.Close()
	c.writeMu.Lock()
	admissionErr := c.writeAdmissionError()
	c.writeMu.Unlock()
	if !errors.Is(admissionErr, errTerminalResponse) {
		t.Fatalf("post-close admission error = %v, want first seal reason %v", admissionErr, errTerminalResponse)
	}
}

type panickingError struct{}

func (panickingError) Error() string { panic("error boom") }

func TestChannel_HandlerErrorPanicRecovered(t *testing.T) {
	a, b := newChannelPair(t)
	b.SetInboundHandler(func(context.Context, *Message) (any, error) {
		return nil, panickingError{}
	})
	a.Start()
	b.Start()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for range 2 {
		_, err := a.SendRequest(ctx, "x", nil)
		if err == nil {
			t.Fatal("expected peer error")
		}
		if !strings.Contains(err.Error(), "inbound handler error panicked: error boom") {
			t.Fatalf("unexpected peer error: %v", err)
		}
		select {
		case <-b.Done():
			t.Fatal("panicking error stringer closed the channel")
		default:
		}
	}
}

func TestChannel_WriteErrorCascades(t *testing.T) {
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	c := NewChannel(pr, failWriter{})
	c.Start()

	// A write failure is terminal: SendRequest returns the error AND the
	// channel closes, so other in-flight requests don't hang forever.
	if _, err := c.SendRequest(context.Background(), "x", "payload"); err == nil {
		t.Fatal("expected write error")
	}
	select {
	case <-c.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("write failure did not cascade-close the channel")
	}
}

func TestChannel_HandlerPanicRecovered(t *testing.T) {
	a, b := newChannelPair(t)
	b.SetInboundHandler(func(context.Context, *Message) (any, error) {
		panic("handler boom")
	})
	a.Start()
	b.Start()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// A panicking handler must surface as an error frame, not crash the
	// process or hang the caller.
	_, err := a.SendRequest(ctx, "x", nil)
	if err == nil {
		t.Fatal("expected error from panicking handler")
	}
	if got, want := err.Error(), "inbound handler panicked: handler boom"; got != want {
		t.Fatalf("handler error = %q, want %q", got, want)
	}
}

// TestChannel_WriteDeadline pins #1: a peer that never drains its read end
// makes a large Write block in the kernel; the per-write deadline turns that
// into a terminal error so SendRequest returns instead of hanging forever.
func TestChannel_WriteDeadline(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Windows anonymous pipes (os.Pipe) don't implement SetWriteDeadline, so
		// the write deadline degrades to a no-op there (by design — writeFrame
		// ignores the SetWriteDeadline error). The deadline path this test pins
		// is POSIX-only; on Windows the blocking Write never unblocks, so skip.
		t.Skip("os.Pipe does not support SetWriteDeadline on Windows")
	}
	inR, inW := io.Pipe() // inbound never produces a frame (readLoop parks, not EOF)
	defer inW.Close()
	pr, pw, err := os.Pipe() // outbound: reader end (pr) is never drained
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()

	c := NewChannel(inR, pw)
	c.writeTimeout = 100 * time.Millisecond // short; set before Start
	c.Start()
	defer c.Close()

	// A frame far larger than the OS pipe buffer (~64 KiB) that pr never
	// drains: Write blocks → deadline fires → writeFrame errors → closeWith.
	big := strings.Repeat("x", 512*1024)
	done := make(chan error, 1)
	go func() {
		_, e := c.SendRequest(context.Background(), "big", map[string]string{"d": big})
		done <- e
	}()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("expected write-deadline error, got nil")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SendRequest hung past the write deadline")
	}
}

// TestChannel_RequestTimeout pins #6: when the caller's ctx carries no
// deadline, the channel's requestTimeout bounds a request whose peer is alive
// but never replies.
func TestChannel_RequestTimeout(t *testing.T) {
	a, b := newChannelPair(t)
	b.SetInboundHandler(func(ctx context.Context, _ *Message) (any, error) {
		<-ctx.Done() // never reply until the channel closes
		return nil, ctx.Err()
	})
	a.requestTimeout = 100 * time.Millisecond // set before Start
	a.Start()
	b.Start()

	start := time.Now()
	_, err := a.SendRequest(context.Background(), "slow", nil) // ctx has no deadline
	if err == nil {
		t.Fatal("expected request-timeout error, got nil")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("request not bounded by requestTimeout (took %v)", elapsed)
	}
}

func TestChannel_SendAfterClose(t *testing.T) {
	a, _ := newChannelPair(t)
	a.Start()
	_ = a.Close()
	if _, err := a.SendRequest(context.Background(), "x", nil); err == nil {
		t.Fatal("expected SendRequest error after close")
	}
	if err := a.SendNotification("x", nil); err == nil {
		t.Fatal("expected SendNotification error after close")
	}
}

// blockingCloseReader models a Windows synchronous-I/O stdin pipe: Read parks
// (so readLoop blocks in ReadFrame) and Close blocks until released — mirroring
// (*os.File).Close on a fd whose in-flight ReadFile cannot be interrupted.
type blockingCloseReader struct {
	release     chan struct{} // test closes this to let Read and Close return
	closeCalled chan struct{} // closed iff Close is ever invoked
}

func (r *blockingCloseReader) Read([]byte) (int, error) {
	<-r.release
	return 0, io.EOF
}

func (r *blockingCloseReader) Close() error {
	close(r.closeCalled)
	<-r.release // uninterruptible, like a Windows FD.Close awaiting a live read
	return nil
}

// TestChannel_CloseDoesNotBlockOnReader pins the windows-latest hang fix:
// closeWith must NOT close (or otherwise block on) the underlying reader. When
// the channel closes, readLoop is typically parked in a blocked ReadFrame; on a
// Windows synchronous pipe, closing the reader to interrupt it makes
// (*os.File).Close block until that read returns — which it can't, since the
// peer is waiting for this process to exit — deadlocking the CLI's exit path.
// Reaping the parked readLoop is left to os.Exit (the sole caller is the CLI).
func TestChannel_CloseDoesNotBlockOnReader(t *testing.T) {
	r := &blockingCloseReader{
		release:     make(chan struct{}),
		closeCalled: make(chan struct{}),
	}
	t.Cleanup(func() { close(r.release) }) // unpark Read (and any Close) at the end
	_, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })

	c := NewChannel(r, pw)
	c.Start() // readLoop parks in r.Read

	done := make(chan struct{})
	go func() { _ = c.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked while readLoop was parked in Read — closeWith must not close/await the reader")
	}

	// The channel is closed, and the reader was never touched.
	select {
	case <-c.Done():
	default:
		t.Fatal("Close did not shut the channel down")
	}
	select {
	case <-r.closeCalled:
		t.Fatal("closeWith closed the underlying reader; on Windows that deadlocks the exit path")
	default:
	}
}

func TestChannelRequestOutputPublishesDirectStorage(t *testing.T) {
	client, peer := newChannelPair(t)
	pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+2*MemorySlotSize)}}
	client.memory = pool
	client.memoryInitialized = true
	client.Start()
	output, err := client.NewRequestOutput(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	first := output.Allocate(19)
	copy(first, []byte("direct frame bytes!"))
	discarded := output.Allocate(23)
	output.Discard(discarded)
	second := output.Allocate(MemorySlotSize + 7)
	for i := range second {
		second[i] = byte(i)
	}
	if &first[0] != &pool.mapping.data[MemoryHeaderSize] {
		t.Fatal("output was not allocated in the transport mapping")
	}
	if !pool.slots[0].reserved || pool.slots[0].busy || pool.slots[0].generation != 0 {
		t.Fatal("unpublished output acquired a reader generation")
	}
	values := []Attachment{output.Bytes(first), Text("inline value"), output.Bytes(second)}
	expected := [][]byte{bytes.Clone(first), bytes.Clone(second)}
	done := make(chan error, 1)
	go func() {
		request, err := ReadFrame(peer.reader)
		if err != nil {
			done <- err
			return
		}
		if request.Transport == nil || len(request.Transport.Batches) != 2 {
			done <- errors.New("missing direct output batches")
			return
		}
		if request.Attachments[0].Range.Offset != 0 || request.Attachments[2].Range.Offset != uint32(len(first)) {
			done <- errors.New("output ranges are not contiguous")
			return
		}
		for i, index := range []int{0, 2} {
			if got := readMemoryRange(t, pool, request.Transport.Batches, *request.Attachments[index].Range); !bytes.Equal(got, expected[i]) {
				done <- errors.New("direct bytes changed during publication")
				return
			}
		}
		done <- peer.writeFrame(&Message{Kind: KindResponse, ID: request.ID, Transport: &TransportMetadata{Released: request.Transport.Batches}})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := client.SendRequest(ctx, "output", nil, values...); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for i, slot := range pool.slots {
		if slot.busy || slot.reserved {
			t.Fatalf("slot %d survived acknowledgement", i)
		}
	}
	if !output.published || pool.writers != 0 {
		t.Fatal("publication did not end the producer borrow")
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SendRequest(ctx, "stale", nil, values...); err == nil {
		t.Fatal("closed output was published twice")
	}
}

func TestChannelRequestOutputRollbackAndClose(t *testing.T) {
	t.Run("fragmented blocks preserve logical attachment order", func(t *testing.T) {
		client, _ := newChannelPair(t)
		pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+3*MemorySlotSize)}}
		client.memory = pool
		pool.slots[1] = memorySlot{busy: true, generation: 1, length: 1}
		out, err := client.NewRequestOutput(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		first := out.Allocate(MemorySlotSize - 3)
		second := out.Allocate(8)
		copy(first, "first")
		copy(second, "second!!")
		msg := &Message{}
		batches, err := attachOutput(msg, pool, []Attachment{out.Bytes(first), Bytes([]byte("inline")), out.Bytes(second)})
		if err != nil {
			t.Fatal(err)
		}
		if len(batches) != 2 || batches[0].Slot != 0 || batches[1].Slot != 2 || msg.Attachments[1].Bytes == nil {
			t.Fatalf("fragmented storage lost its physical or inline layout: %+v", msg)
		}
		if got := readMemoryRange(t, pool, batches, *msg.Attachments[2].Range); !bytes.Equal(got, []byte("second!!")) {
			t.Fatalf("fragmented logical range read %q", got)
		}
		if msg.Attachments[2].Range.Offset != uint32(len(first)) {
			t.Fatal("unused physical tail became a logical gap")
		}
		pool.release(batches)
		if !pool.slots[1].busy || pool.slots[0].busy || pool.slots[2].busy {
			t.Fatal("acknowledgement changed another request's slot")
		}
	})
	t.Run("invalid publication is atomic", func(t *testing.T) {
		for _, mode := range []string{"reordered", "duplicate", "unused", "different owners"} {
			t.Run(mode, func(t *testing.T) {
				client, _ := newChannelPair(t)
				pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+2*MemorySlotSize)}}
				client.memory = pool
				out, err := client.NewRequestOutput(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				defer out.Close()
				a, b := out.Bytes(out.Allocate(4)), out.Bytes(out.Allocate(5))
				values := []Attachment{a, b}
				switch mode {
				case "reordered":
					values = []Attachment{b, a}
				case "duplicate":
					values = []Attachment{a, a}
				case "unused":
					values = []Attachment{a}
				case "different owners":
					other, err := client.NewRequestOutput(context.Background())
					if err != nil {
						t.Fatal(err)
					}
					defer other.Close()
					values = append(values, other.Bytes(other.Allocate(4)))
				}
				if _, err := attachOutput(&Message{}, pool, values); err == nil {
					t.Fatal("invalid publication succeeded")
				}
				for _, slot := range pool.slots {
					if slot.busy || slot.generation != 0 {
						t.Fatal("rejected publication exposed a partial batch")
					}
				}
			})
		}
	})
	t.Run("publication ends the producer borrow before acknowledgement", func(t *testing.T) {
		client, _ := newChannelPair(t)
		unmapped := false
		pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+MemorySlotSize), unmap: func() error { unmapped = true; return nil }}}
		client.memory = pool
		out, err := client.NewRequestOutput(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		if _, err := attachOutput(&Message{}, pool, []Attachment{out.Bytes(out.Allocate(4))}); err != nil {
			t.Fatal(err)
		}
		if !pool.slots[0].busy || pool.writers != 0 {
			t.Fatal("reader ownership still pins a Go producer")
		}
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		if !unmapped {
			t.Fatal("published output kept the closed mapping alive")
		}
	})
	t.Run("page commit failure leaves no reservation", func(t *testing.T) {
		client, _ := newChannelPair(t)
		pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+2*MemorySlotSize), commitSlot: func(slot int) error {
			if slot == 1 {
				return errors.New("page commit failed")
			}
			return nil
		}}}
		client.memory = pool
		out, err := client.NewRequestOutput(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		data := out.Allocate(MemorySlotSize + 1)
		if out.Bytes(data).output != nil {
			t.Fatal("commit failure did not use owned output")
		}
		for _, slot := range pool.slots {
			if slot.busy || slot.reserved || slot.generation != 0 {
				t.Fatal("commit failure retained a partial reservation")
			}
		}
	})
	t.Run("rollback reuses unpublished bytes", func(t *testing.T) {
		client, _ := newChannelPair(t)
		pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+MemorySlotSize)}}
		client.memory = pool
		out, err := client.NewRequestOutput(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		a := out.Allocate(4)
		out.Discard(a)
		b := out.Allocate(4)
		if &a[0] != &b[0] {
			t.Fatal("failed output was not rolled back")
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		if pool.slots[0].reserved || pool.slots[0].busy || pool.slots[0].generation != 0 || pool.writers != 0 {
			t.Fatal("unpublished output leaked a reservation")
		}
	})
	t.Run("shutdown pins an active writer", func(t *testing.T) {
		client, _ := newChannelPair(t)
		unmapped := false
		pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+MemorySlotSize), unmap: func() error { unmapped = true; return nil }}}
		client.memory = pool
		out, err := client.NewRequestOutput(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		data := out.Allocate(4)
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		if unmapped {
			t.Fatal("channel unmapped an active encoder's output")
		}
		copy(data, "safe")
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		if !unmapped || pool.mapping.data != nil || pool.writers != 0 {
			t.Fatal("last writer did not release the closed mapping")
		}
	})
	t.Run("cancel before publication", func(t *testing.T) {
		client, _ := newChannelPair(t)
		pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+MemorySlotSize)}}
		client.memory = pool
		ctx, cancel := context.WithCancel(context.Background())
		out, err := client.NewRequestOutput(ctx)
		if err != nil {
			t.Fatal(err)
		}
		value := out.Bytes(out.Allocate(8))
		cancel()
		if _, err := client.SendRequest(ctx, "cancel", nil, value); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		if pool.slots[0].reserved || pool.slots[0].busy || pool.slots[0].generation != 0 {
			t.Fatal("cancellation published or retained storage")
		}
	})
	t.Run("full mapping keeps owned inline bytes", func(t *testing.T) {
		client, _ := newChannelPair(t)
		pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+MemorySlotSize)}}
		client.memory = pool
		pool.slots[0].busy = true
		out, err := client.NewRequestOutput(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		data := out.Allocate(5)
		copy(data, "owned")
		value := out.Bytes(data)
		if value.output != nil || !bytes.Equal(value.bytes, []byte("owned")) {
			t.Fatal("full mapping did not preserve owned output")
		}
	})
	t.Run("TryAllocate returns errors without panicking", func(t *testing.T) {
		// Nil context on NewRequestOutput(nil) stays safe.
		//nolint:staticcheck // Deliberately testing nil context tolerance.
		nilCtxOut := NewRequestOutput(nil)
		if data, err := nilCtxOut.TryAllocate(4); err != nil || len(data) != 4 {
			t.Fatalf("TryAllocate(nil ctx) = (%d, %v), want (4, nil)", len(data), err)
		}
		if _, err := nilCtxOut.TryAllocate(-1); err == nil {
			t.Fatal("TryAllocate(-1) succeeded, want error")
		}
		_ = nilCtxOut.Close()
		if _, err := nilCtxOut.TryAllocate(4); err == nil {
			t.Fatal("TryAllocate after Close succeeded, want error")
		}

		// Canceled context returns ctx.Err() without panicking.
		ctx, cancel := context.WithCancel(context.Background())
		cancelOut := NewRequestOutput(ctx)
		cancel()
		if _, err := cancelOut.TryAllocate(4); !errors.Is(err, context.Canceled) {
			t.Fatalf("TryAllocate(canceled) = %v, want context.Canceled", err)
		}
		_ = cancelOut.Close()

		// Closing channel pool returns a channel-closed error without panicking.
		client, _ := newChannelPair(t)
		pool := &memoryPool{mapping: memoryMapping{data: make([]byte, MemoryHeaderSize+MemorySlotSize)}}
		client.memory = pool
		out, err := client.NewRequestOutput(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		for _, size := range []int{0, 8, MemorySlotCount * MemorySlotSize, MemorySlotCount*MemorySlotSize + 1} {
			if _, err := out.TryAllocate(size); err == nil || !strings.Contains(err.Error(), "closed") {
				t.Fatalf("TryAllocate(closed pool, size=%d) = %v, want closed error", size, err)
			}
		}
	})
}

func TestEncodeFramedMessage_InlineBinaryAttachmentsParityAndAllocs(t *testing.T) {
	emptyBytes := []byte{}
	var nilBytes []byte
	oneByte := []byte{0x00}
	twoBytes := []byte{0x01, 0xff}
	threeBytes := []byte{0x10, 0x20, 0x30}
	fourBytes := []byte{'<', '>', '&', '"'}
	fiveBytes := []byte{'\\', '\n', '\r', 0x00, 0xfe}
	allByteValues := make([]byte, 256)
	for i := range allByteValues {
		allByteValues[i] = byte(i)
	}
	textVal := "inline text <&> 界"

	cases := []struct {
		name        string
		attachments []AttachmentData
	}{
		{
			name: "empty and nil byte slices",
			attachments: []AttachmentData{
				{Bytes: &emptyBytes},
				{Bytes: &nilBytes},
			},
		},
		{
			name: "unaligned lengths and all byte values",
			attachments: []AttachmentData{
				{Bytes: &oneByte},
				{Bytes: &twoBytes},
				{Bytes: &threeBytes},
				{Bytes: &fourBytes},
				{Bytes: &fiveBytes},
				{Bytes: &allByteValues},
			},
		},
		{
			name: "mixed inline text binary and range",
			attachments: []AttachmentData{
				{Text: &textVal},
				{Bytes: &allByteValues},
				{Range: &MemoryRange{Offset: 12, Length: 34}},
				{Bytes: &emptyBytes},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := newCompactMessage("pluginLint", 42, map[string]any{"ok": true})
			if err != nil {
				t.Fatal(err)
			}
			msg.Attachments = tc.attachments
			wantBody, err := marshalJSON(msg)
			if err != nil {
				t.Fatalf("marshalJSON: %v", err)
			}
			framed, err := encodeFramedMessage(msg)
			if err != nil {
				t.Fatalf("encodeFramedMessage: %v", err)
			}
			defer framed.release()

			gotLen := binary.LittleEndian.Uint32(framed.data[:FrameHeaderSize])
			gotBody := framed.data[FrameHeaderSize:]
			if int(gotLen) != len(gotBody) {
				t.Fatalf("length prefix = %d, body len = %d", gotLen, len(gotBody))
			}
			if !bytes.Equal(gotBody, wantBody) {
				t.Fatalf("encoded body mismatch:\ngot : %s\nwant: %s", gotBody, wantBody)
			}
		})
	}

	// Large inline binary window (32 x 64 KiB): verify exact byte-for-byte
	// parity with marshalJSON, ReadFrame round-trip, and single-pass low allocs.
	const count = 32
	frames := make([]Attachment, count)
	files := make([]map[string]any, count)
	for i := range count {
		frames[i] = Bytes(bytes.Repeat([]byte{byte(i), byte(i ^ 0x5a)}, 32<<10))
		files[i] = map[string]any{"path": fmt.Sprintf("/src/file%02d.ts", i), "frameAttachment": i}
	}
	windowMsg, err := newCompactMessage("pluginLint", 99, map[string]any{"files": files})
	if err != nil {
		t.Fatal(err)
	}
	if len(attach(windowMsg, nil, frames)) != 0 {
		t.Fatal("expected inline attachments when memory pool is nil")
	}

	wantBody, err := marshalJSON(windowMsg)
	if err != nil {
		t.Fatalf("marshalJSON window: %v", err)
	}
	framed, err := encodeFramedMessage(windowMsg)
	if err != nil {
		t.Fatalf("encodeFramedMessage window: %v", err)
	}
	if !bytes.Equal(framed.data[FrameHeaderSize:], wantBody) {
		framed.release()
		t.Fatal("large inline binary window did not match marshalJSON byte-for-byte")
	}
	decoded, err := ReadFrame(bufio.NewReader(bytes.NewReader(framed.data)))
	framed.release()
	if err != nil {
		t.Fatalf("ReadFrame large inline window: %v", err)
	}
	if len(decoded.Attachments) != count || decoded.Attachments[0].Bytes == nil || len(*decoded.Attachments[0].Bytes) != 64<<10 {
		t.Fatalf("unexpected decoded attachments count=%d", len(decoded.Attachments))
	}

	allocs := testing.AllocsPerRun(5, func() {
		f, encErr := encodeFramedMessage(windowMsg)
		if encErr != nil {
			t.Fatal(encErr)
		}
		f.release()
	})
	if allocs > 10 {
		t.Fatalf("encodeFramedMessage(32x64KiB inline binary) allocs = %v, want <= 10", allocs)
	}
}

func TestMarshalJSONPooledEncoderSafetyAndParity(t *testing.T) {
	// Preserves literal HTML characters (<, >, &) and returns independently owned slices.
	first, err := marshalJSON(map[string]string{"expr": "Foo<Bar> && a > b"})
	if err != nil {
		t.Fatalf("first marshalJSON: %v", err)
	}
	wantFirst := `{"expr":"Foo<Bar> && a > b"}`
	if string(first) != wantFirst {
		t.Fatalf("first = %q, want %q", first, wantFirst)
	}
	// Mutating the returned slice must not affect subsequent pooled encodings.
	for i := range first {
		first[i] = 'X'
	}

	// Failed encode must not poison the pool.
	if _, err := marshalJSON(make(chan int)); err == nil {
		t.Fatal("expected error marshaling channel")
	}

	// Oversized payload (> maxPooledFrameCap) must succeed without pinning huge
	// buffers in the pool or redundantly cloning the discarded buffer.
	hugePayload := struct {
		Blob string `json:"blob"`
	}{Blob: "<tag>&" + strings.Repeat("a", maxPooledFrameCap+4096)}
	wantHuge := `{"blob":"` + hugePayload.Blob + `"}`
	hugeBytes, err := marshalJSON(&hugePayload)
	if err != nil {
		t.Fatalf("huge marshalJSON: %v", err)
	}
	if string(hugeBytes) != wantHuge {
		t.Fatalf("huge marshalJSON output mismatch (len=%d, want=%d)", len(hugeBytes), len(wantHuge))
	}
	if cap(hugeBytes) != len(hugeBytes) {
		t.Fatalf("huge marshalJSON cap=%d, want len=%d", cap(hugeBytes), len(hugeBytes))
	}
	// Scribbling the returned oversized slice must not affect subsequent encodes.
	clear(hugeBytes)
	afterHuge, err := marshalJSON(map[string]string{"ok": "1"})
	if err != nil || string(afterHuge) != `{"ok":"1"}` {
		t.Fatalf("post-huge marshalJSON = %q, err=%v", afterHuge, err)
	}
	// Verify deterministic buffer handoff contract via finishJSONEncoderBuffer:
	// oversized buffers (> maxPooledFrameCap) transfer zero-copy without pooling,
	// while normal buffers (<= maxPooledFrameCap) clone before returning to the pool.
	oversizedEnc := getJSONEncoder()
	if err := oversizedEnc.enc.Encode(&hugePayload); err != nil {
		t.Fatalf("oversizedEnc.Encode: %v", err)
	}
	oversizedOrigPtr := unsafe.SliceData(oversizedEnc.buf.Bytes())
	oversizedOut := finishJSONEncoderBuffer(oversizedEnc)
	if unsafe.SliceData(oversizedOut) != oversizedOrigPtr {
		t.Fatal("oversized buffer unexpectedly cloned instead of direct zero-copy handoff")
	}
	if cap(oversizedOut) != len(oversizedOut) || string(oversizedOut) != wantHuge {
		t.Fatalf("oversized handoff mismatch: len=%d cap=%d wantLen=%d", len(oversizedOut), cap(oversizedOut), len(wantHuge))
	}

	smallEnc := getJSONEncoder()
	if err := smallEnc.enc.Encode(map[string]string{"k": "v"}); err != nil {
		t.Fatalf("smallEnc.Encode: %v", err)
	}
	smallOrigPtr := unsafe.SliceData(smallEnc.buf.Bytes())
	smallOut := finishJSONEncoderBuffer(smallEnc)
	if unsafe.SliceData(smallOut) == smallOrigPtr {
		t.Fatal("pooled buffer unexpectedly aliased instead of cloned")
	}
	if string(smallOut) != `{"k":"v"}` {
		t.Fatalf("smallOut = %q, want %q", smallOut, `{"k":"v"}`)
	}

	// Concurrent stress test under -race verifies zero aliasing across goroutines.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 50 {
				want := fmt.Sprintf(`{"id":%d,"iter":%d,"text":"<tag>&"}`, id, i)
				got, encErr := marshalJSON(struct {
					ID   int    `json:"id"`
					Iter int    `json:"iter"`
					Text string `json:"text"`
				}{ID: id, Iter: i, Text: "<tag>&"})
				if encErr != nil {
					t.Errorf("concurrent marshalJSON: %v", encErr)
					return
				}
				if string(got) != want {
					t.Errorf("got %q, want %q", got, want)
					return
				}
				// Scribble returned buffer to detect any aliasing bug.
				clear(got)
			}
		}(g)
	}
	wg.Wait()
}
