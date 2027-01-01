package mxc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// collectInBackground forces collections until the test ends.
func collectInBackground(t *testing.T) {
	t.Helper()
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
	t.Cleanup(func() {
		close(stop)
		<-done
	})
}

func mustSpawn(t *testing.T, ctx context.Context, cmd string) *Process {
	t.Helper()
	p, err := Spawn(ctx, sh(cmd))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// spawnStdout keeps only the stream, as a helper that returns an io.Reader does.
func spawnStdout(t *testing.T, cmd string) io.Reader {
	t.Helper()
	return mustSpawn(t, context.Background(), cmd).Stdout()
}

// A stream in use must keep its process alive.
func TestFinalizerSparesProcessWhileStreamIsRead(t *testing.T) {
	needSandbox(t)
	out := spawnStdout(t, "for i in 1 2 3 4 5 6; do echo $i; sleep 0.1; done")
	collectInBackground(t)
	got, err := io.ReadAll(out)
	if err != nil || string(got) != "1\n2\n3\n4\n5\n6\n" {
		t.Fatalf("read %q, err %v", got, err)
	}
}

// A call in flight keeps the process alive even when it is the last use.
func TestFinalizerSparesProcessDuringCall(t *testing.T) {
	needSandbox(t)
	collectInBackground(t)
	ctx := context.Background()

	res, err := mustSpawn(t, ctx, "sleep 0.5; exit 7").Wait(ctx)
	if err != nil || res.ExitCode != 7 {
		t.Errorf("Wait: %+v, err %v", res, err)
	}
	res, err = mustSpawn(t, ctx, "sleep 0.5; echo out").Output(ctx)
	if err != nil || string(res.Stdout) != "out\n" {
		t.Errorf("Output: %+v, err %v", res, err)
	}
	buf := make([]byte, 16)
	n, err := spawnStdout(t, "sleep 0.5; echo one").Read(buf)
	if err != nil || string(buf[:n]) != "one\n" {
		t.Errorf("Read: %q, err %v", buf[:n], err)
	}
}

// processRunning reports whether a command line on this host contains marker.
func processRunning(t *testing.T, marker string) bool {
	t.Helper()
	err := exec.Command("pgrep", "-f", marker).Run()
	if err == nil {
		return true
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("pgrep: %v", err)
	}
	return false
}

// waitRunning waits until processRunning(marker) is want.
func waitRunning(t *testing.T, marker string, want bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for processRunning(t, marker) != want {
		if time.Now().After(deadline) {
			t.Fatalf("process running = %v after 8s, want %v", !want, want)
		}
		if !want {
			runtime.GC()
		}
		time.Sleep(50 * time.Millisecond)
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
	for i, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"background", context.Background()},
		{"cancelable", cancelable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Unique to this run, so that no other process can match.
			marker := fmt.Sprintf("sleep 31.%d%d%d", os.Getpid(), time.Now().UnixNano(), i)
			p := mustSpawn(t, tc.ctx, "exec "+marker)
			waitRunning(t, marker, true)
			runtime.KeepAlive(p) // the last use: p is garbage from here on
			waitRunning(t, marker, false)
		})
	}
}
