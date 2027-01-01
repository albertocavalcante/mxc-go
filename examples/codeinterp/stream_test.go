package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stdout and stderr arrive on separate goroutines; both write to one response.
func TestStreamInterleavedOutput(t *testing.T) {
	h := newHarness(t, nil)
	body, _ := json.Marshal(runRequest{
		Language: "sh",
		Code:     "for i in $(seq 200); do echo oooooooo; echo eeeeeeee >&2; done",
	})
	for range 10 {
		resp, err := http.Post(h.srv.URL+"/v1/run/stream", "application/json", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(resp.Body)
		last := ""
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				last = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				if !json.Valid([]byte(strings.TrimPrefix(line, "data: "))) {
					t.Fatalf("broken event: %q", line)
				}
			case line != "":
				t.Fatalf("broken stream line: %q", line)
			}
		}
		_ = resp.Body.Close()
		if err := sc.Err(); err != nil {
			t.Fatalf("stream broke off: %v", err)
		}
		if last != "result" {
			t.Fatalf("last event = %q, want result", last)
		}
	}
}

// A canceled request must not leave a chunk callback running after execute
// returns: the HTTP handler that owns the response is finished by then.
func TestExecuteCancelWaitsForOutputCallbacks(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var running atomic.Int32
	_, err := h.cfg.execute(ctx, runRequest{Language: "sh", Code: "echo a; sleep 30"}, func(string, []byte) {
		running.Add(1)
		defer running.Add(-1)
		cancel()
		time.Sleep(500 * time.Millisecond)
	})
	if err == nil {
		t.Fatal("want an error from a canceled run")
	}
	if n := running.Load(); n != 0 {
		t.Fatalf("execute returned with %d output callback(s) still running", n)
	}
}
