package mxc

import (
	"context"
	"testing"
	"time"
)

// expire puts the Go side past the deadline without waiting for it.
func expire(p *Process) {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	p.s.limit = timeLimit{time.Now().Add(-time.Hour), time.Second}
}

func TestWaitAfterFailedTimeoutTeardown(t *testing.T) {
	p := spawnSleeper(t)
	pid := p.ID()
	failNative(p, 2)
	expire(p)
	res, err := p.Wait(context.Background())
	if err != nil || !res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("Wait = %+v, %v; want a timed out result", res, err)
	}
	if !rootGone(pid) {
		t.Fatal("reported a timeout while the process was still there")
	}
}

// A timeout is only reported for a tree that is gone.
func TestWaitFailureStaysWhenTreeSurvives(t *testing.T) {
	for name, kill := range map[string]int{
		"kill fails":            int(CodeBackendError),
		"kill does not stop it": 0,
	} {
		t.Run(name, func(t *testing.T) {
			p := spawnSleeper(t)
			failNative(p, 0)
			p.s.mu.Lock()
			nativeKill := p.s.nativeKill
			p.s.nativeKill = func() int { return kill }
			p.s.mu.Unlock()
			t.Cleanup(func() {
				p.s.mu.Lock()
				defer p.s.mu.Unlock()
				p.s.nativeKill = nativeKill
			})
			expire(p)
			wantBackendError(t, p)
			// The attempt is spent: a later wait fails at once.
			start := time.Now()
			wantBackendError(t, p)
			if d := time.Since(start); d > recoveryWindow/2 {
				t.Fatalf("second wait took %v", d)
			}
		})
	}
}
