package mxc

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/albertocavalcante/mxc-go/internal/ffi"
)

// Exec works only on Windows backends, so the native calls are stood in for: a
// spawn of a real sleeper, and a one-shot call that cannot be interrupted.
func TestExecHonorsCancellation(t *testing.T) {
	needSandbox(t)
	js, err := sh("sleep 10").JSON()
	if err != nil {
		t.Fatal(err)
	}
	spawn, run := execSpawn, execRun
	t.Cleanup(func() { execSpawn, execRun = spawn, run })
	execSpawn = func(_ string, experimental bool) (*ffi.Sandbox, int, ffi.Detail) {
		return ffi.Spawn(js, experimental)
	}
	execRun = func(string, bool) ffi.RunResult {
		time.Sleep(3 * time.Second)
		return ffi.RunResult{}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := Exec(ctx, "sandbox", ExecRequest{Process: Workload{CommandLine: "sleep 10"}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Exec = %+v, %v; want DeadlineExceeded", res, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Exec returned after %v", d)
	}
}

// When the context did the killing, Wait says so, even if the exit is already
// there to be read.
func TestWaitReportsCancellation(t *testing.T) {
	needSandbox(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := mustSpawn(t, ctx, "sleep 10")
	defer func() { _ = p.Close() }()
	cancel()
	time.Sleep(300 * time.Millisecond)
	res, err := p.Wait(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait = %+v, %v; want Canceled", res, err)
	}
}

// A process that ended by itself keeps its result, canceled context or not.
func TestWaitKeepsResultOfFinishedProcess(t *testing.T) {
	needSandbox(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := mustSpawn(t, ctx, "exit 3")
	defer func() { _ = p.Close() }()
	if _, err := p.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	cancel()
	time.Sleep(100 * time.Millisecond)
	res, err := p.Wait(ctx)
	if err != nil || res.ExitCode != 3 {
		t.Fatalf("Wait = %+v, %v; want exit 3", res, err)
	}
}
