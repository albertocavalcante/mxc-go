package mxc

import (
	"context"
	"errors"
	"testing"
	"time"
)

// spawnSleeper starts a process whose native calls a test can then replace.
func spawnSleeper(t *testing.T, timeout time.Duration) *Process {
	t.Helper()
	needSandbox(t)
	req := sh("sleep 10")
	req.Process.Timeout = timeout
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

func TestWaitAfterFailedTimeoutTeardown(t *testing.T) {
	p := spawnSleeper(t, 300*time.Millisecond)
	failNative(p, 2)
	time.Sleep(300 * time.Millisecond)
	res, err := p.Wait(context.Background())
	if err != nil || !res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("Wait = %+v, %v; want a timed out result", res, err)
	}
}

func TestKillRetriesTransientFailure(t *testing.T) {
	p := spawnSleeper(t, 20*time.Second)
	failNative(p, 2)
	if err := p.Kill(); err != nil {
		t.Fatalf("Kill = %v", err)
	}
}

// The failure stays visible when it is not a timeout, or the tree survives.
func TestWaitFailureIsReported(t *testing.T) {
	for name, tc := range map[string]struct {
		timeout time.Duration
		kills   int
	}{
		"before the deadline": {20 * time.Second, 0},
		// Long enough that the fakes are in place before the deadline.
		"kill keeps failing": {time.Second, 1 << 30},
	} {
		t.Run(name, func(t *testing.T) {
			p := spawnSleeper(t, tc.timeout)
			failNative(p, tc.kills)
			if tc.kills > 0 {
				time.Sleep(tc.timeout)
			}
			_, err := p.Wait(context.Background())
			var me *Error
			if !errors.As(err, &me) || me.Code != CodeBackendError {
				t.Fatalf("Wait = %v, want backend_error", err)
			}
		})
	}
}
