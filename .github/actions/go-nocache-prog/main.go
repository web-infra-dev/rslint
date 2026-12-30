// cspell:ignore GOCACHE GOCACHEPROG nocache

// Command go-nocache-prog implements Go's GOCACHEPROG protocol as a read-only
// cache that always misses and does not advertise "put". When used for
// single-invocation CI builds or tests, cmd/go compiles into $WORK as usual
// while skipping the redundant 30+ GiB copy of compiled archives into GOCACHE.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

type cacheRequest struct {
	ID      int64  `json:"ID"`
	Command string `json:"Command"`
}

type cacheResponse struct {
	ID            int64    `json:"ID"`
	Err           string   `json:"Err,omitempty"`
	KnownCommands []string `json:"KnownCommands,omitempty"`
	Miss          bool     `json:"Miss,omitempty"`
}

func serve(in io.Reader, out io.Writer) error {
	bw := bufio.NewWriter(out)
	enc := json.NewEncoder(bw)

	writeResp := func(resp cacheResponse) error {
		if err := enc.Encode(resp); err != nil {
			return err
		}
		return bw.Flush()
	}

	// Advertise only "get" and "close" (omitting "put") so cmd/go's ProgCache
	// treats this helper as read-only and skips serializing archives on Put.
	if err := writeResp(cacheResponse{KnownCommands: []string{"get", "close"}}); err != nil {
		return err
	}

	dec := json.NewDecoder(in)
	for {
		var req cacheRequest
		if err := dec.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}

		switch req.Command {
		case "get":
			if err := writeResp(cacheResponse{ID: req.ID, Miss: true}); err != nil {
				return err
			}
		case "close":
			return writeResp(cacheResponse{ID: req.ID})
		default:
			if err := writeResp(cacheResponse{
				ID:  req.ID,
				Err: fmt.Sprintf("unsupported command %q", req.Command),
			}); err != nil {
				return err
			}
		}
	}
}

func main() {
	if err := serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "go-nocache-prog: %v\n", err)
		os.Exit(1)
	}
}
