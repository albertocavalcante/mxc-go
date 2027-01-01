package mxc

import (
	"context"
	"io"
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// spawnStdout keeps only the stream, as a helper that returns an io.Reader does.
func spawnStdout(t *testing.T, ctx context.Context) io.Reader {
	t.Helper()
	p, err := Spawn(ctx, sh("for i in 1 2 3 4 5 6; do echo $i; sleep 0.1; done"))
	if err != nil {
		t.Fatal(err)
	}
	return p.Stdout()
}

// A stream in use must keep its process alive.
func TestFinalizerSparesProcessWhileStreamIsRead(t *testing.T) {
	needSandbox(t)
	out := spawnStdout(t, context.Background())
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
				time.Sleep(10 * time.Millisecond)
			}
		}
	}()
	got, err := io.ReadAll(out)
	close(stop)
	<-done
	if err != nil || string(got) != "1\n2\n3\n4\n5\n6\n" {
		t.Fatalf("read %q, err %v", got, err)
	}
}

// A dropped Process is reclaimed, whether or not its context can be canceled.
func TestFinalizerReclaimsDroppedProcess(t *testing.T) {
	needSandbox(t)
	if runtime.GOOS == "windows" {
		t.Skip("uses pgrep")
	}
	cancelable, cancel := context.WithCancel(context.Background())
	defer cancel()
	for name, tc := range map[string]struct {
		ctx    context.Context
		marker string
	}{
		"background": {context.Background(), "sleep 31.4142"},
		"cancelable": {cancelable, "sleep 31.4143"},
	} {
		t.Run(name, func(t *testing.T) {
			running := func() bool { return exec.Command("pgrep", "-f", tc.marker).Run() == nil }
			func() {
				if _, err := Spawn(tc.ctx, sh("exec "+tc.marker)); err != nil {
					t.Fatal(err)
				}
			}()
			deadline := time.Now().Add(8 * time.Second)
			for running() {
				if time.Now().After(deadline) {
					t.Fatal("process still running after the Process was dropped")
				}
				runtime.GC()
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}
