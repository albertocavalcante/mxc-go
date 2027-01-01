package mxc

import (
	"context"
	"errors"
	"testing"
)

// spawnSleeper starts a process whose native calls a test can then replace. Its
// own timeout is far enough away that neither layer acts on it.
func spawnSleeper(t *testing.T) *Process {
	t.Helper()
	needSandbox(t)
	req := sh("sleep 10")
	p, err := Spawn(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// failNative makes the next n kills fail, and every poll report the failure the
// native layer latches when it could not tear a timed out tree down.
func failNative(p *Process, kills int) {
	s := p.s
	s.mu.Lock()
	defer s.mu.Unlock()
	kill := s.nativeKill
	s.nativeKill = func() int {
		if kills > 0 {
			kills--
			return int(CodeBackendError)
		}
		return kill()
	}
	s.nativeTryWait = func() (int, bool, bool, int) {
		return 0, false, false, int(CodeBackendError)
	}
}

func wantBackendError(t *testing.T, p *Process) {
	t.Helper()
	res, err := p.Wait(context.Background())
	var me *Error
	if !errors.As(err, &me) || me.Code != CodeBackendError {
		t.Fatalf("Wait = %+v, %v; want backend_error", res, err)
	}
}

func TestKillRetriesTransientFailure(t *testing.T) {
	p := spawnSleeper(t)
	failNative(p, 2)
	if err := p.Kill(); err != nil {
		t.Fatalf("Kill = %v", err)
	}
}

func TestWaitFailureBeforeDeadlineIsReported(t *testing.T) {
	p := spawnSleeper(t)
	failNative(p, 0)
	wantBackendError(t, p)
}

// Polling sees only the exit. The native wait also reports what happened around
// it, such as a lost network provider, which would otherwise pass for the
// workload's own result.
func TestWaitReportsNativeFailureAfterExit(t *testing.T) {
	needSandbox(t)
	p := mustSpawn(t, context.Background(), "true")
	defer func() { _ = p.Close() }()
	p.s.mu.Lock()
	finish := p.s.nativeFinish
	p.s.nativeFinish = func() int {
		_ = finish()
		return int(CodeBackendError)
	}
	p.s.mu.Unlock()
	wantBackendError(t, p)
	wantBackendError(t, p) // and it stays the answer
}
