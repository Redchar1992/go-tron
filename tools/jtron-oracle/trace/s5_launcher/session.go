package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// Never take a PID argument to poll, wait, or terminate. The Linux
// implementation owns a pidfd captured at creation. The in-process tests
// supply a fake object with the same semantics, not a process by number.
// terminate must be safe concurrently with a blocked wait of the owned
// handle, and must not signal once it has confirmed the terminal state.
type originalHandle interface {
	identity() started
	poll() (childExit, bool, error)
	wait(context.Context) (childExit, error)
	terminate() error
	release() error
}

// Close must unblock an outstanding read/write. Production only uses private
// anonymous pipe endpoints, and the caller transfers exclusive ownership.
type parentPipes struct {
	facts, stdout, stderr io.ReadCloser
	release               io.WriteCloser
}

type ownedCloser struct {
	io.Closer
	once sync.Once
	err  error
}

func (c *ownedCloser) Close() error {
	c.once.Do(func() {
		if c.Closer != nil {
			c.err = c.Closer.Close()
		}
	})
	return c.err
}

type releaseWriter struct {
	io.Writer
	*ownedCloser
}

type job[T any] struct {
	done  chan struct{}
	value T
}

func begin[T any](run func() T) *job[T] {
	j := &job[T]{done: make(chan struct{})}
	go func() {
		j.value = run()
		close(j.done)
	}()
	return j
}

func (j *job[T]) join(ctx context.Context) error {
	if j == nil {
		return nil
	}
	select {
	case <-j.done:
		return nil
	default:
	}
	select {
	case <-j.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (j *job[T]) ready() bool {
	if j == nil {
		return false
	}
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

type captured struct {
	data []byte
	eof  bool
	err  error
}

// Retain no more than the budget, plus at most one byte consumed to detect a
// too-large pipe. An unproductive read cannot turn into a busy loop.
func capture(in io.Reader, limit int, phase *atomic.Bool) captured {
	b := make([]byte, 0, min(limit, 8192))
	buf := make([]byte, 8192)
	for {
		n, err := in.Read(buf[:min(len(buf), limit-len(b)+1)])
		if n < 0 || n > min(len(buf), limit-len(b)+1) {
			return captured{data: b, err: errors.New("invalid pipe read length")}
		}
		if phase != nil && n != 0 && !phase.Load() {
			b = append(b, buf[:min(n, limit-len(b))]...)
			return captured{data: b, err: errors.New("probe stdout before release EOF")}
		}
		if n > limit-len(b) {
			b = append(b, buf[:limit-len(b)]...)
			return captured{data: b, err: errors.New("pipe byte limit exceeded")}
		}
		b = append(b, buf[:n]...)
		if errors.Is(err, io.EOF) {
			return captured{data: b, eof: true}
		}
		if err != nil {
			return captured{data: b, err: err}
		}
		if n == 0 {
			return captured{data: b, err: io.ErrNoProgress}
		}
	}
}

type handleResult struct {
	exit childExit
	err  error
}

// The public-to-runOne methods have one supervisor caller. Jobs own each
// pipe at most once; cancellation closes endpoints, not just a context
// that a blocked writer/read syscall would not observe.
type pipeSession struct {
	h                       originalHandle
	id                      started
	role                    roleInput
	measured                measurement
	in                      releaseWriter
	factEnd, outEnd, errEnd *ownedCloser
	facts, out, stderr      *job[captured]
	fault                   chan error
	send                    *job[error]
	waiter                  *job[handleResult]
	stopWait                context.CancelFunc
	releasing               atomic.Bool
	factsCalled, factsOK    bool
	sent, waited            bool
	closed, stopTried       bool
	known                   bool
	closeErr                error
	polled                  childExit
}

// Always return the handle-bearing session if attachment fails after spawn,
// so runOne can reclaim it. An incomplete set of endpoints cannot release G12.
func attachPipes(h originalHandle, r roleInput, m measurement, p parentPipes) (*pipeSession, error) {
	s := &pipeSession{h: h, role: r, measured: m,
		in:      releaseWriter{p.release, &ownedCloser{Closer: p.release}},
		factEnd: &ownedCloser{Closer: p.facts}, outEnd: &ownedCloser{Closer: p.stdout},
		errEnd: &ownedCloser{Closer: p.stderr}, fault: make(chan error, 2)}
	if h == nil {
		return s, errors.Join(errors.New("no original process handle"), s.closePipes())
	}
	s.id = h.identity()
	if p.release == nil || p.facts == nil || p.stdout == nil || p.stderr == nil ||
		s.id.pid <= 0 || s.id.start < 0 {
		return s, errors.New("partial worker attachment: missing pipe or start identity")
	}
	watch := func(name string, in io.Reader, limit int, phase *atomic.Bool) *job[captured] {
		return begin(func() captured {
			done := capture(in, limit, phase)
			if done.err != nil {
				s.fault <- fmt.Errorf("%s: %w", name, done.err)
			}
			return done
		})
	}
	s.facts = begin(func() captured { return capture(p.facts, maxGuard, nil) })
	s.out = watch("probe stdout", p.stdout, maxJSON, &s.releasing)
	s.stderr = watch("probe stderr", p.stderr, maxGuard, nil)
	return s, nil
}

func (s *pipeSession) started() started { return s.id }

func (s *pipeSession) beforeLookup(ctx context.Context) (rawDenials, error) {
	if s.factsCalled || s.facts == nil {
		return rawDenials{}, errors.New("before-lookup channel already consumed or absent")
	}
	s.factsCalled = true
	select {
	case <-ctx.Done():
		return rawDenials{}, ctx.Err()
	case err := <-s.fault:
		return rawDenials{}, err
	case <-s.facts.done:
	}
	if err := ctx.Err(); err != nil {
		return rawDenials{}, err
	}
	packet := s.facts.value
	line := packet.data
	if packet.err != nil || !packet.eof || len(line) < 2 || bytes.IndexByte(line, '\n') != len(line)-1 ||
		bytes.ContainsRune(line, '\r') {
		return rawDenials{}, errors.Join(errors.New("dedicated facts pipe: expected one bounded line then EOF"), packet.err)
	}
	report, exact, err := readFacts(bufio.NewReaderSize(bytes.NewReader(line), maxGuard))
	if err != nil {
		return rawDenials{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		return rawDenials{}, err
	}
	keys := []string{"role", "pid", "uid", "monotonicNs", "landlockABI", "seccompMode",
		"noNewPrivs", "peerMetadataVisible", "facts"}
	if len(fields) != len(keys) {
		return rawDenials{}, errors.New("unexpected dedicated facts fields")
	}
	for _, key := range keys {
		if fields[key] == nil || bytes.Equal(bytes.TrimSpace(fields[key]), []byte("null")) {
			return rawDenials{}, fmt.Errorf("missing dedicated facts field %s", key)
		}
	}
	if err := checkDenials(s.id, s.role, s.measured, report); err != nil {
		return rawDenials{}, err
	}
	if err := s.factEnd.Close(); err != nil {
		return rawDenials{}, err
	}
	report.packet = exact
	s.factsOK = true
	return report, nil
}

func (s *pipeSession) handoff(ctx context.Context, f requestFrame) error {
	if !s.factsOK || s.send != nil {
		return errors.New("not at the single verified release boundary")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case err := <-s.fault:
		return err
	default:
	}
	_, guard, ok := bytes.Cut(f.Bytes, []byte("\n\n"))
	if !ok {
		return errors.New("release has no guard frame")
	}
	want, err := frame(s.role, guard)
	if err != nil || f.RequestSHA != want.RequestSHA || f.GuardSHA != want.GuardSHA ||
		!bytes.Equal(f.Bytes, want.Bytes) {
		return errors.New("release frame not bound to the measured role")
	}
	poll, ready, err := s.h.poll()
	if ready {
		poll.waitFault = poll.waitFault || err != nil
		s.polled = poll // never turn a raw notification into authority
	}
	if err != nil {
		return fmt.Errorf("worker poll before release: %w", err)
	}
	if ready {
		return errors.New("worker stopped before release")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.send = begin(func() error {
		return writeReleaseAtEOF(s.in, f, func() { s.releasing.Store(true) })
	})
	select {
	case <-ctx.Done():
		return errors.Join(ctx.Err(), s.in.Close())
	case err := <-s.fault:
		return errors.Join(err, s.in.Close())
	case <-s.send.done:
	}
	if err := ctx.Err(); err != nil { // EOF and cancellation can race
		return err
	}
	if err := s.send.value; err != nil {
		return err
	}
	s.sent = true
	return nil
}

func (s *pipeSession) snapshot() childExit {
	e := s.polled
	if s.waiter.ready() {
		w := s.waiter.value
		e = w.exit
		e.waitFault = e.waitFault || w.err != nil
	}
	e.boundedAndEOF = s.out.ready() && s.stderr.ready() && s.out.value.eof && s.stderr.value.eof
	if s.out.ready() {
		e.stdout = s.out.value.data
	}
	if s.stderr.ready() {
		e.stderr = s.stderr.value.data
	}
	return e
}

func (s *pipeSession) closePipes() error {
	return errors.Join(s.in.Close(), s.factEnd.Close(), s.outEnd.Close(), s.errEnd.Close())
}

func (s *pipeSession) drainJobs(ctx context.Context) error {
	return errors.Join(s.send.join(ctx), s.facts.join(ctx), s.out.join(ctx), s.stderr.join(ctx))
}

func (s *pipeSession) releaseHandle() error {
	if !s.closed {
		s.closed = true
		if s.h != nil {
			s.closeErr = s.h.release()
		}
	}
	return s.closeErr
}

func (s *pipeSession) wait(ctx context.Context) (exit childExit, err error) {
	if !s.sent || s.waited {
		return exit, errors.New("wait outside post-release state")
	}
	s.waited = true
	wctx, cancel := context.WithCancel(ctx)
	s.stopWait = cancel
	s.waiter = begin(func() handleResult {
		e, err := s.h.wait(wctx)
		return handleResult{e, err}
	})
	defer func() {
		cancel()
		exit = s.snapshot()
		if s.waiter.ready() && s.waiter.value.err == nil && originalTerminal(s.id, exit) {
			s.known = true
			// A valid handle wait does not excuse a non-EOF pipe. Dispose
			// the owned endpoints even when a read was canceled/overfull.
			clean, done := context.WithTimeout(context.Background(), cleanupLimit)
			defer done()
			err = errors.Join(err, s.closePipes(), s.drainJobs(clean), s.releaseHandle())
			exit = s.snapshot()
		}
	}()
	a, b, w := s.out.done, s.stderr.done, s.waiter.done
	for a != nil || b != nil || w != nil {
		select {
		case <-ctx.Done():
			return exit, ctx.Err()
		case err := <-s.fault:
			return exit, err
		case <-a:
			a = nil
			if s.out.value.err != nil {
				return exit, fmt.Errorf("probe stdout: %w", s.out.value.err)
			}
		case <-b:
			b = nil
			if s.stderr.value.err != nil {
				return exit, fmt.Errorf("probe stderr: %w", s.stderr.value.err)
			}
		case <-w:
			w = nil
			if h := s.waiter.value; h.err != nil || !originalTerminal(s.id, h.exit) {
				return exit, errors.Join(errors.New("wrong PID or nonterminal wait from original handle"), h.err)
			}
		}
	}
	return exit, ctx.Err()
}

func (s *pipeSession) abortAndReap(ctx context.Context) (bool, error) {
	if s.stopWait != nil {
		s.stopWait()
	}
	pipeErr := s.closePipes()
	if err := s.waiter.join(ctx); err != nil {
		// The sole waiter still owns the handle; do not race it with a
		// second wait or release the descriptor from under it. A bounded
		// signal on that very handle is still safe.
		var stopErr error
		if s.h != nil && !s.closed && !s.stopTried {
			s.stopTried = true
			stopErr = s.h.terminate()
		}
		return false, errors.Join(pipeErr, fmt.Errorf("original wait still pending: %w", err), stopErr)
	}
	if s.waiter.ready() && s.waiter.value.err == nil && originalTerminal(s.id, s.waiter.value.exit) {
		s.known = true
	}
	var lifecycleErr error
	if !s.known && s.h != nil && !s.closed {
		if noticed, ready, err := s.h.poll(); ready && err == nil && originalTerminal(s.id, noticed) {
			s.known = true // exited between cancellation and cleanup
		} else {
			if err != nil || ready {
				lifecycleErr = errors.Join(errors.New("original handle poll did not confirm reap"), err)
			}
			if !s.stopTried {
				s.stopTried = true
				lifecycleErr = errors.Join(lifecycleErr, s.h.terminate()) // no PID parameter
			}
			got, err := s.h.wait(ctx)
			s.known = err == nil && originalTerminal(s.id, got)
			if !s.known {
				lifecycleErr = errors.Join(lifecycleErr, errors.New("original handle has no confirmed terminal wait"), err)
			}
		}
	}
	return s.known, errors.Join(pipeErr, lifecycleErr, s.drainJobs(ctx), s.releaseHandle())
}
