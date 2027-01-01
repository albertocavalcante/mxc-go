package mxc

import (
	"context"
	"encoding/json"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The native layer checks the deadline only when polled, so a caller that reads
// before it waits must still see the workload stopped.
func TestTimeoutEndsReadWithoutWait(t *testing.T) {
	needSandbox(t)
	req := sh("echo hi; sleep 4")
	req.Process.Timeout = 500 * time.Millisecond
	ctx := context.Background()

	spawns := map[string]func() (*Process, error){
		"pipes": func() (*Process, error) { return Spawn(ctx, req) },
		"pty":   func() (*Process, error) { return SpawnPTY(ctx, req) },
	}
	for name, spawn := range spawns {
		t.Run(name, func(t *testing.T) {
			p, err := spawn()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = p.Close() }()

			start := time.Now()
			_, _ = io.ReadAll(p.Stdout())
			if d := time.Since(start); d > 3*time.Second {
				t.Fatalf("read ended after %v, want the 500ms timeout", d)
			}
			res, err := p.Wait(ctx)
			if err != nil || !res.TimedOut {
				t.Fatalf("Wait = %+v, %v; want TimedOut", res, err)
			}
		})
	}
}

// Close must not leave the deadline watcher sleeping.
func TestTimeoutWatcherEndsOnClose(t *testing.T) {
	needSandbox(t)
	before := runtime.NumGoroutine()
	for range 10 {
		p, err := Spawn(context.Background(), sh("true"))
		if err != nil {
			t.Fatal(err)
		}
		_ = p.Close()
	}
	waitGoroutines(t, before)
}

func TestRequestTimeout(t *testing.T) {
	for js, want := range map[string]time.Duration{
		`{"process":{"timeout":1500}}`: 1500 * time.Millisecond,
		`{"process":{}}`:               0,
		`{}`:                           0,
		`not json`:                     0,
	} {
		if got := requestTimeout(js); got != want {
			t.Errorf("requestTimeout(%s) = %v, want %v", js, got, want)
		}
	}
}

// The deadline passing must not stop cancellation from working: a child left
// behind by an exited root still holds the pipe, and only a kill ends it.
func TestCancelAfterDeadlineEndsRead(t *testing.T) {
	needSandbox(t)
	req := sh("sleep 6 & exit 0")
	req.Process.Timeout = 500 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, err := Spawn(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	start := time.Now()
	stop := time.AfterFunc(1500*time.Millisecond, cancel)
	defer stop.Stop()
	_, _ = io.ReadAll(p.Stdout())
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("read ended after %v, want the cancel at 1.5s", d)
	}
}

func TestNegativeTimeoutIsRejected(t *testing.T) {
	for _, d := range []time.Duration{-time.Nanosecond, -5 * time.Second} {
		_, err := json.Marshal(Request{Process: Workload{CommandLine: "true", Timeout: d}})
		if err == nil || !strings.Contains(err.Error(), "negative") {
			t.Errorf("Timeout %v: got error %v, want one saying it is negative", d, err)
		}
	}
}
