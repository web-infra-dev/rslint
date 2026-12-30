package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func decodeResponses(t *testing.T, data []byte) []cacheResponse {
	t.Helper()
	var responses []cacheResponse
	dec := json.NewDecoder(bytes.NewReader(data))
	for dec.More() {
		var resp cacheResponse
		if err := dec.Decode(&resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		responses = append(responses, resp)
	}
	return responses
}

func TestServeGetAndClose(t *testing.T) {
	t.Parallel()
	input := strings.Join([]string{
		`{"ID":1,"Command":"get","ActionID":"YWJj"}`,
		`{"ID":2,"Command":"get","ActionID":"ZGVm"}`,
		`{"ID":3,"Command":"close"}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := serve(strings.NewReader(input), &out); err != nil {
		t.Fatalf("serve failed: %v", err)
	}

	responses := decodeResponses(t, out.Bytes())
	if len(responses) != 4 {
		t.Fatalf("got %d responses, want 4: %+v", len(responses), responses)
	}

	if responses[0].ID != 0 {
		t.Fatalf("handshake ID = %d, want 0", responses[0].ID)
	}
	if !slices.Equal(responses[0].KnownCommands, []string{"get", "close"}) {
		t.Fatalf("KnownCommands = %v, want [get close]", responses[0].KnownCommands)
	}
	if slices.Contains(responses[0].KnownCommands, "put") {
		t.Fatalf("KnownCommands must not advertise put: %v", responses[0].KnownCommands)
	}

	for i, wantID := range []int64{1, 2} {
		got := responses[i+1]
		if got.ID != wantID || !got.Miss || got.Err != "" {
			t.Fatalf("response %d = %+v, want ID=%d Miss=true", i+1, got, wantID)
		}
	}

	if closeResp := responses[3]; closeResp.ID != 3 || closeResp.Miss || closeResp.Err != "" {
		t.Fatalf("close response = %+v, want ID=3 without error", closeResp)
	}
}

func TestServeUnsupportedCommandAndEOF(t *testing.T) {
	t.Parallel()
	input := `{"ID":7,"Command":"put"}` + "\n"

	var out bytes.Buffer
	if err := serve(strings.NewReader(input), &out); err != nil {
		t.Fatalf("serve failed: %v", err)
	}

	responses := decodeResponses(t, out.Bytes())
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2: %+v", len(responses), responses)
	}
	if responses[1].ID != 7 || responses[1].Err == "" {
		t.Fatalf("unsupported command response = %+v, want ID=7 with non-empty Err", responses[1])
	}
}
