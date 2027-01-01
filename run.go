package mxc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/albertocavalcante/mxc-go/internal/ffi"
)

// Option adjusts how a request is launched.
type Option func(*options)

type options struct {
	experimental bool
	rows, cols   uint16
}

// WithExperimental permits experimental backends (never read from the JSON).
func WithExperimental() Option { return func(o *options) { o.experimental = true } }

// WithPTYSize sets the initial terminal size for SpawnPTY (default 24x80).
func WithPTYSize(rows, cols uint16) Option {
	return func(o *options) { o.rows, o.cols = rows, cols }
}

func apply(opts []Option) options {
	o := options{rows: 24, cols: 80}
	for _, f := range opts {
		f(&o)
	}
	return o
}

// Result is a completed run.
type Result struct {
	ExitCode int
	// TimedOut is true when the request's Workload.Timeout expired and the
	// workload was killed; ExitCode is then -1.
	TimedOut bool
	Stdout   []byte
	Stderr   []byte
	// Warnings are security warnings raised during the run (e.g. relaxed policy).
	Warnings []string
	// Metadata is backend-specific output metadata, if any.
	Metadata json.RawMessage
}

func newError(status int, d ffi.Detail) *Error {
	return &Error{
		Code: Code(status), Message: d.Message, Operation: d.Operation,
		NativeCode: d.NativeCode, Remediation: d.Remediation,
	}
}

func resultFrom(r ffi.RunResult) (*Result, error) {
	if r.Status != ffi.StatusSuccess {
		return nil, newError(r.Status, r.Err)
	}
	res := &Result{ExitCode: r.ExitCode, TimedOut: r.TimedOut, Stdout: r.Stdout, Stderr: r.Stderr}
	if r.WarningsJSON != "" {
		_ = json.Unmarshal([]byte(r.WarningsJSON), &res.Warnings)
	}
	if r.MetadataJSON != "" {
		res.Metadata = json.RawMessage(r.MetadataJSON)
	}
	return res, nil
}

// Run executes the request to completion and captures its output.
//
// Captured output is the raw bytes the workload wrote. ExitCode is -1 when the
// workload timed out or was killed by a signal, except that Bubblewrap reports a
// signal as 128 plus its number.
//
// A non-zero workload exit code is not an error; inspect Result.ExitCode. If
// ctx can be canceled, the workload is killed on cancellation and ctx.Err() is
// returned.
//
// On Windows, a ctx that cannot be canceled uses the native one-shot call, which
// decodes the output lossily: invalid UTF-8 and NUL bytes become U+FFFD.
func Run(ctx context.Context, req Request, opts ...Option) (*Result, error) {
	js, err := req.JSON()
	if err != nil {
		return nil, err
	}
	return RunJSON(ctx, js, opts...)
}

// RunJSON is Run for a caller-supplied exact-version MXC request JSON document
// (any registered version, e.g. "1.1.0-alpha").
func RunJSON(ctx context.Context, requestJSON string, opts ...Option) (*Result, error) {
	if err := checkJSON(requestJSON); err != nil {
		return nil, err
	}
	o := apply(opts)
	// Only Windows keeps the native one-shot call: polling a spawned process
	// there never checks the request's timeout, which the one-shot call does.
	if ctx.Done() == nil && runtime.GOOS == "windows" {
		return resultFrom(ffi.RunJSON(requestJSON, o.experimental))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := spawnJSON(ctx, requestJSON, o)
	if err != nil {
		return nil, err
	}
	defer func() { _ = p.Close() }()
	return p.Output(ctx)
}

// Spawn starts the workload and returns a live process with piped stdio.
// Keep the Process or one of its streams referenced while the workload should
// run: once none is, its tree is killed even if ctx is still open.
func Spawn(ctx context.Context, req Request, opts ...Option) (*Process, error) {
	js, err := req.JSON()
	if err != nil {
		return nil, err
	}
	return SpawnJSON(ctx, js, opts...)
}

// SpawnJSON is Spawn for a caller-supplied request JSON document.
func SpawnJSON(ctx context.Context, requestJSON string, opts ...Option) (*Process, error) {
	if err := checkJSON(requestJSON); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return spawnJSON(ctx, requestJSON, apply(opts))
}

// SpawnPTY starts the workload attached to an MXC-owned pseudo-terminal.
// Stdout carries the merged terminal output; Stdin feeds the terminal.
func SpawnPTY(ctx context.Context, req Request, opts ...Option) (*Process, error) {
	js, err := req.JSON()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	o := apply(opts)
	limit := startLimit(js)
	sb, st, d := ffi.SpawnPTY(js, o.experimental, o.rows, o.cols)
	if sb == nil {
		return nil, newError(st, d)
	}
	return newProcess(ctx, sb, limit), nil
}

func spawnJSON(ctx context.Context, js string, o options) (*Process, error) {
	limit := startLimit(js)
	sb, st, d := ffi.Spawn(js, o.experimental)
	if sb == nil {
		return nil, newError(st, d)
	}
	return newProcess(ctx, sb, limit), nil
}

// timeLimit is a request's timeout and the moment it started to count. The zero
// timeout means none.
type timeLimit struct {
	started time.Time
	timeout time.Duration
}

// startLimit must be called before the native spawn, so that the limit never
// expires later than the native one.
func startLimit(js string) timeLimit {
	return timeLimit{time.Now(), requestTimeout(js)}
}

func (l timeLimit) expired() bool {
	return l.timeout > 0 && time.Since(l.started) >= l.timeout
}

// requestTimeout reads process.timeout, in milliseconds, from a request the
// native layer has accepted. 0 means none.
func requestTimeout(js string) time.Duration {
	var req struct {
		Process struct {
			Timeout uint32 `json:"timeout"`
		} `json:"process"`
	}
	if err := json.Unmarshal([]byte(js), &req); err != nil {
		return 0
	}
	return time.Duration(req.Process.Timeout) * time.Millisecond
}

// Process is a live sandboxed process. Methods are safe for concurrent use,
// except that the three streams must each be driven from one goroutine at a
// time (stdout, stderr and stdin may be used concurrently with each other).
//
// A Process that is dropped without Close is reclaimed, and its process tree
// killed, once neither it nor any of its streams is referenced.
type Process struct {
	s *procState
	g *guard

	stdin          *guardedWriter
	stdout, stderr *guardedReader
}

// procState is everything the package's own goroutines use. They must never
// reference Process or guard, or an abandoned process could not be collected.
type procState struct {
	mu     sync.Mutex // serializes every call on the native handle
	sb     *ffi.Sandbox
	done   *Result // set once the exit has been observed
	closed bool
	stop   chan struct{} // closed by Close; releases the context watcher
	limit  timeLimit
	// killedBy is the context error that had a running process killed.
	killedBy error
	// recovered is set once a failed wait has had its one recovery attempt.
	recovered bool

	// failed is what the native wait reported for a process that had exited.
	failed error

	// The native calls that can fail while a tree is being torn down.
	nativeFinish  func() int
	nativeKill    func() int
	nativeTryWait func() (exit int, running, timedOut bool, status int)

	stdin  *stdinPipe
	stdout *readPipe
	stderr *readPipe
}

// guard carries the finalizer. Process and the streams handed to the caller
// point to it and nothing points back, so it becomes unreachable only when the
// caller holds none of them. It cannot be the Process itself: a finalizer on a
// cycle (Process to stream and back) is not guaranteed to run.
type guard struct{ s *procState }

func newProcess(ctx context.Context, sb *ffi.Sandbox, limit timeLimit) *Process {
	s := &procState{
		sb:            sb,
		stop:          make(chan struct{}),
		limit:         limit,
		nativeKill:    sb.Kill,
		nativeTryWait: sb.TryWait,
		nativeFinish: func() int {
			_, _, st := sb.Wait()
			return st
		},
	}
	g := &guard{s}
	p := &Process{s: s, g: g}
	if w := sb.TakeStdin(); w != nil {
		s.stdin = &stdinPipe{w: w}
		p.stdin = &guardedWriter{g, s.stdin}
	}
	if r := sb.TakeStdout(); r != nil {
		s.stdout = &readPipe{r: r, c: sb.StdoutCloser()}
		p.stdout = &guardedReader{g, s.stdout}
	}
	if r := sb.TakeStderr(); r != nil {
		s.stderr = &readPipe{r: r, c: sb.StderrCloser()}
		p.stderr = &guardedReader{g, s.stderr}
	}
	// Safety net for callers that forget Close; Close remains the contract.
	// Close can block, so keep it off the shared finalizer goroutine.
	runtime.SetFinalizer(g, func(g *guard) {
		go func() { _ = g.s.close() }()
	})
	if ctx.Done() != nil || limit.timeout > 0 {
		go s.watch(ctx, limit)
	}
	return p
}

// watch kills the process when ctx is canceled, like exec.CommandContext, and
// polls it once the request timeout has passed. It returns after Close or a
// cancellation.
func (p *procState) watch(ctx context.Context, limit timeLimit) {
	var deadline <-chan time.Time
	if limit.timeout > 0 {
		t := time.NewTimer(time.Until(limit.started.Add(limit.timeout)))
		defer t.Stop()
		deadline = t.C
	}
	var retry time.Duration
	for {
		select {
		case <-ctx.Done():
			p.cancel(ctx.Err())
			return
		case <-p.stop:
			return
		case <-deadline:
		}
		// The native layer checks the deadline only when polled, and no one
		// else may be polling: the caller can be blocked reading a stream.
		if _, done, err := p.tryWait(); done || err != nil {
			// Keep watching ctx: processes the root left behind, or a tree
			// the native layer failed to stop, still have to be killed.
			deadline = nil
			continue
		}
		retry = min(max(2*retry, time.Millisecond), 25*time.Millisecond)
		deadline = time.After(retry)
	}
}

// guardedReader and guardedWriter keep the guard reachable for as long as the
// caller can use a stream, including while a call on it is in flight.
type guardedReader struct {
	g    *guard
	pipe *readPipe
}

func (r *guardedReader) Read(b []byte) (int, error) {
	defer runtime.KeepAlive(r.g)
	return r.pipe.Read(b)
}

func (r *guardedReader) Close() error {
	defer runtime.KeepAlive(r.g)
	return r.pipe.Close()
}

type guardedWriter struct {
	g    *guard
	pipe *stdinPipe
}

func (w *guardedWriter) Write(b []byte) (int, error) {
	defer runtime.KeepAlive(w.g)
	return w.pipe.Write(b)
}

func (w *guardedWriter) Close() error {
	defer runtime.KeepAlive(w.g)
	return w.pipe.Close()
}

// ID returns the native process id.
func (p *Process) ID() uint32 {
	defer runtime.KeepAlive(p.g)
	return p.s.id()
}

func (p *procState) id() uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0
	}
	return p.sb.ID()
}

// Stdin returns the child's stdin, or nil if it is not piped. Closing it sends EOF.
func (p *Process) Stdin() io.WriteCloser {
	if p.stdin == nil {
		return nil
	}
	return p.stdin
}

// Stdout returns the child's stdout (merged terminal output for a PTY), or nil.
func (p *Process) Stdout() io.ReadCloser {
	if p.stdout == nil {
		return nil
	}
	return p.stdout
}

// Stderr returns the child's stderr, or nil (always nil for a PTY).
func (p *Process) Stderr() io.ReadCloser {
	if p.stderr == nil {
		return nil
	}
	return p.stderr
}

// Warnings returns security warnings raised at launch.
func (p *Process) Warnings() []string {
	defer runtime.KeepAlive(p.g)
	return p.s.warnings()
}

func (p *procState) warnings() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	var w []string
	if js := p.sb.WarningsJSON(); js != "" {
		_ = json.Unmarshal([]byte(js), &w)
	}
	return w
}

// Resize changes the terminal size of a PTY process.
func (p *Process) Resize(rows, cols uint16) error {
	defer runtime.KeepAlive(p.g)
	return p.s.resize(rows, cols)
}

func (p *procState) resize(rows, cols uint16) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errClosed
	}
	if st := p.sb.Resize(rows, cols); st != 0 {
		return &Error{Code: Code(st), Message: "pty resize failed"}
	}
	return nil
}

// Kill terminates the process tree.
func (p *Process) Kill() error {
	defer runtime.KeepAlive(p.g)
	return p.s.kill()
}

func (p *procState) kill() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errClosed
	}
	if st := p.killLocked(); st != 0 {
		return &Error{Code: Code(st), Message: "kill failed"}
	}
	return nil
}

// killAttempts bounds the retries of a failed kill; the waits add up to 63ms.
const killAttempts = 7

// killLocked terminates the tree and returns the native status. Seatbelt can
// report a failure while the root is still exiting from the same kill, so a
// failed attempt is repeated before it is believed. p.mu must be held.
func (p *procState) killLocked() int {
	st := p.nativeKill()
	for attempt := 1; st != 0 && attempt < killAttempts; attempt++ {
		time.Sleep(time.Millisecond << (attempt - 1))
		st = p.nativeKill()
	}
	return st
}

var errClosed = errors.New("mxc: process is closed")

// recoveryWindow bounds the one attempt to finish a failed teardown. It is
// only spent in full when the root does not exit.
const recoveryWindow = time.Second

// tearDownLocked kills the tree until the root is gone. A kill that succeeds
// only says the signal was accepted. It runs at most once. p.mu must be held.
func (p *procState) tearDownLocked() bool {
	if !canRecover || p.recovered {
		return false
	}
	p.recovered = true
	pid := p.sb.ID()
	deadline := time.Now().Add(recoveryWindow)
	for wait := time.Millisecond; ; wait = min(2*wait, 25*time.Millisecond) {
		if p.nativeKill() == 0 && rootGone(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(wait)
	}
}

// cancel kills the process on behalf of a context that ended with cause.
func (p *procState) cancel(cause error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	// A root that has already exited was not killed by this. The kill is sent
	// either way: processes it left behind may still hold the pipes.
	if _, done, _ := p.tryWaitLocked(); !done && p.killedBy == nil {
		p.killedBy = cause
	}
	_ = p.killLocked()
}

func (p *procState) cancelCause() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.killedBy
}

// tryWait polls once. done reports whether the process has exited.
func (p *procState) tryWait() (res *Result, done bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tryWaitLocked()
}

func (p *procState) tryWaitLocked() (res *Result, done bool, err error) {
	if p.done != nil {
		cp := *p.done
		return &cp, true, nil
	}
	if p.failed != nil {
		return nil, false, p.failed
	}
	if p.closed {
		return nil, false, errClosed
	}
	exit, running, timedOut, st := p.nativeTryWait()
	if st != 0 {
		// The native layer gives up for good if its own teardown of a timed
		// out tree fails once. If the tree can be torn down after all, the
		// outcome is still a timeout.
		if Code(st) != CodeBackendError || !p.limit.expired() || !p.tearDownLocked() {
			return nil, false, &Error{Code: Code(st), Message: "wait failed"}
		}
		exit, running, timedOut = -1, false, true
	} else if !running {
		// A poll only observes the exit. The native wait returns at once now,
		// and it tears the backend down and reports what went wrong around the
		// run, which the warnings read afterwards include.
		if st := p.nativeFinish(); st != 0 {
			p.failed = &Error{Code: Code(st), Message: "wait failed"}
			return nil, false, p.failed
		}
	}
	if running {
		return nil, false, nil
	}
	p.done = &Result{ExitCode: exit, TimedOut: timedOut}
	cp := *p.done
	return &cp, true, nil
}

// Wait blocks until the process exits and returns its exit status (Stdout and
// Stderr are not populated; use Output to capture them). Per the native
// concurrency contract, cancellation is implemented by polling and killing from
// the same call, never by blocking one thread while another kills. On
// cancellation the process is killed and ctx.Err() is returned.
func (p *Process) Wait(ctx context.Context) (*Result, error) {
	defer runtime.KeepAlive(p.g)
	return p.s.wait(ctx)
}

func (p *procState) wait(ctx context.Context) (*Result, error) {
	delay := time.Millisecond
	for {
		res, done, err := p.tryWait()
		if err != nil || done {
			// As with os/exec, a process that a context killed reports that
			// context's error, whoever asks.
			if cause := p.cancelCause(); cause != nil {
				return nil, cause
			}
			return res, err
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			p.cancel(ctx.Err())
			// Reap so the handle can be freed cleanly.
			for range 500 {
				if _, d, _ := p.tryWait(); d {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			return nil, ctx.Err()
		case <-t.C:
		}
		if delay < 25*time.Millisecond {
			delay *= 2
		}
	}
}

// Output drains stdout and stderr concurrently, waits for exit, and returns
// everything captured. It must not be combined with manual reads of the streams.
func (p *Process) Output(ctx context.Context) (*Result, error) {
	defer runtime.KeepAlive(p.g)
	return p.s.output(ctx)
}

func (p *procState) output(ctx context.Context) (*Result, error) {
	// Nothing is supplied on stdin here; close it so children such as `cat`
	// see EOF instead of waiting forever.
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	var out, errb lockedBuf
	var wg sync.WaitGroup
	drain := func(r io.Reader, dst *lockedBuf) {
		defer wg.Done()
		if r != nil {
			_, _ = io.Copy(dst, r)
		}
	}
	var so, se io.Reader
	if p.stdout != nil {
		so = p.stdout
	}
	if p.stderr != nil {
		se = p.stderr
	}
	wg.Add(2)
	go drain(so, &out)
	go drain(se, &errb)

	res, err := p.wait(ctx)
	if err != nil {
		// Unblock the readers before returning.
		p.closeStreams()
		wg.Wait()
		return nil, err
	}
	// The child has exited, but a grandchild may still hold the pipes open.
	// Give the readers a short grace to drain, bounded by ctx.
	drained := make(chan struct{})
	go func() { wg.Wait(); close(drained) }()
	grace := time.NewTimer(drainGrace)
	defer grace.Stop()
	select {
	case <-drained:
	case <-grace.C:
		go p.closeStreams() // may block behind a Read; never wait on it
	case <-ctx.Done():
		go p.closeStreams()
		return nil, ctx.Err()
	}
	full := *res
	full.Stdout, full.Stderr = out.bytes(), errb.bytes()
	full.Warnings = p.warnings()
	p.mu.Lock()
	if !p.closed {
		if md := p.sb.MetadataJSON(); md != "" {
			full.Metadata = json.RawMessage(md)
		}
	}
	p.mu.Unlock()
	return &full, nil
}

// lockedBuf is a bytes sink that can be snapshotted while a reader is still
// appending to it.
type lockedBuf struct {
	mu sync.Mutex
	b  []byte
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	l.b = append(l.b, p...)
	l.mu.Unlock()
	return len(p), nil
}

func (l *lockedBuf) bytes() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]byte(nil), l.b...)
}

// drainGrace bounds how long Output waits for stdout/stderr to reach EOF after
// the child has exited (a surviving grandchild may keep the pipes open).
const drainGrace = 500 * time.Millisecond

func (p *procState) closeStreams() {
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	if p.stdout != nil {
		_ = p.stdout.Close()
	}
	if p.stderr != nil {
		_ = p.stderr.Close()
	}
}

// Close releases the process. If it is still running its tree is killed.
// Safe to call more than once.
func (p *Process) Close() error {
	defer runtime.KeepAlive(p.g)
	return p.s.close()
}

func (p *procState) close() error {
	// Kill first: this unblocks any in-flight stream Read/Write (including
	// readers with no native closer) so closeStreams cannot hang behind them.
	p.mu.Lock()
	if !p.closed {
		_ = p.killLocked()
	}
	p.mu.Unlock()
	p.closeStreams()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	close(p.stop)
	p.sb.Free()
	return nil
}

// --- stream wrappers -------------------------------------------------------

type readPipe struct {
	mu   sync.Mutex // held across each native read; Close frees under it
	r    *ffi.ReadStream
	c    *ffi.Closer
	once sync.Once
}

func (rp *readPipe) Read(b []byte) (int, error) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if rp.r == nil {
		return 0, io.EOF
	}
	n, st := rp.r.Read(b)
	if st != 0 {
		return n, &Error{Code: Code(st), Message: "stream read failed"}
	}
	if n == 0 && len(b) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

// Close unblocks any in-flight Read (without killing the child), then frees.
func (rp *readPipe) Close() error {
	rp.once.Do(func() {
		if rp.c != nil {
			rp.c.Close() // unblock a blocked Read; closer is not guarded by mu
		}
		rp.mu.Lock()
		if rp.r != nil {
			rp.r.Free()
			rp.r = nil
		}
		if rp.c != nil {
			rp.c.Free()
			rp.c = nil
		}
		rp.mu.Unlock()
	})
	return nil
}

type stdinPipe struct {
	mu sync.Mutex
	w  *ffi.WriteStream
}

func (sp *stdinPipe) Write(b []byte) (int, error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.w == nil {
		return 0, io.ErrClosedPipe
	}
	total := 0
	for total < len(b) {
		n, st := sp.w.Write(b[total:])
		total += n
		if st != 0 {
			return total, &Error{Code: Code(st), Message: "stream write failed"}
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
	}
	if st := sp.w.Flush(); st != 0 {
		return total, &Error{Code: Code(st), Message: "stream flush failed"}
	}
	return total, nil
}

// Close flushes and closes stdin, delivering EOF to the child.
func (sp *stdinPipe) Close() error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.w != nil {
		sp.w.Free()
		sp.w = nil
	}
	return nil
}

// checkJSON rejects a document the C boundary would silently truncate at a NUL
// byte, which could otherwise run a different request than the caller wrote.
func checkJSON(js string) error {
	if strings.IndexByte(js, 0) >= 0 {
		return &Error{Code: CodeMalformedRequest, Message: "request JSON contains a NUL byte"}
	}
	return nil
}
