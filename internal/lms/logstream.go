package lms

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"time"
)

const (
	// maxLineBytes caps one log-stream line. With --filter output a line is
	// one reply plus stats; without the filter, llm.prediction.input lines
	// hold the whole rendered prompt (20K+ tokens). Longer lines are drained
	// and counted, not fatal (see readLine).
	maxLineBytes = 32 << 20
	// retainBufferBytes: a line buffer grown past this is dropped after use
	// so one huge reply does not pin tens of MiB for the life of the process.
	retainBufferBytes = 1 << 20

	defaultMinBackoff = time.Second
	defaultMaxBackoff = 30 * time.Second
	// healthyRunDuration: a stream that stayed up this long counts as a fresh
	// start, so the next disconnect retries after MinBackoff instead of the
	// maximum reached by failures hours earlier.
	healthyRunDuration = time.Minute
	// streamWaitDelay bounds Wait after the child is killed; see runOnce.
	streamWaitDelay = 2 * time.Second
)

// Parse-error reasons passed to OnParseError, used as a metric label.
const (
	ParseErrorMalformed    = "malformed"
	ParseErrorMissingStats = "missing_stats"
	ParseErrorTooLong      = "too_long"
)

// ErrLineTooLong reports a line longer than the reader's limit. It carries no
// line content.
var ErrLineTooLong = errors.New("log line exceeds size limit")

var logStreamArgs = []string{
	"log", "stream",
	"--source", "model",
	"--filter", "output",
	"--stats",
	"--json",
}

type LogStreamCallbacks struct {
	OnStats      func(PredictionStats)
	OnState      func(bool)
	OnParseError func(reason string)
	OnEvent      func()
}

type LogStreamer struct {
	Path      string
	Logger    *slog.Logger
	Callbacks LogStreamCallbacks
	// MinBackoff and MaxBackoff bound the restart delay; zero means 1s and
	// 30s. Tests shorten them.
	MinBackoff time.Duration
	MaxBackoff time.Duration
}

// Run keeps one `lms log stream` child running until ctx is done, restarting
// it with exponential backoff. It returns only after the current child has
// been killed and reaped, so a caller that waits for Run on shutdown leaves
// no orphaned lms process behind.
//
// Counters live in the callbacks' owner (metrics.Store), not here, so a
// restart neither resets nor replays them.
func (s LogStreamer) Run(ctx context.Context) {
	minBackoff, maxBackoff := s.MinBackoff, s.MaxBackoff
	if minBackoff <= 0 {
		minBackoff = defaultMinBackoff
	}
	if maxBackoff < minBackoff {
		maxBackoff = max(defaultMaxBackoff, minBackoff)
	}
	backoff := minBackoff
	for ctx.Err() == nil {
		started := time.Now()
		err := s.runOnce(ctx)
		s.setState(false)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= healthyRunDuration {
			backoff = minBackoff
		}
		if s.Logger != nil {
			// err never holds line content: it comes from exec (path, exit
			// status) or the pipe read, never from parsing.
			s.Logger.Warn("lms log stream exited; restarting", "error", err, "restart_in", backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (s LogStreamer) runOnce(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(runCtx, s.Path, logStreamArgs...)
	// Stderr goes to /dev/null, never to the exporter log: LM Studio may echo
	// request content there.
	cmd.Stderr = nil
	// After a kill, Wait still waits for the stdout pipe to close. If lms left
	// a descendant holding it, Wait would block forever and the reconnect
	// loop (and shutdown) would stall. WaitDelay force-closes it.
	cmd.WaitDelay = streamWaitDelay
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start lms log stream: %w", err)
	}
	s.setState(true)

	// WaitDelay only acts inside Wait, and Wait is not reached while consume
	// is blocked reading. If the killed lms left a descendant holding the
	// pipe, that read would never return, so close our end ourselves.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-runCtx.Done():
		case <-done:
			return
		}
		select {
		case <-time.After(streamWaitDelay):
			_ = stdout.Close()
		case <-done:
		}
	}()

	readErr := s.consume(stdout)
	if readErr != nil {
		// Reading stopped while lms may still be running and blocked on a
		// full pipe. Kill it first, or Wait never returns and the child leaks.
		cancel()
	}
	waitErr := cmd.Wait()
	switch {
	case readErr != nil:
		return fmt.Errorf("read lms log stream: %w", readErr)
	case ctx.Err() != nil:
		return nil
	case waitErr != nil:
		return waitErr
	default:
		return errors.New("lms log stream ended")
	}
}

// consume reads lines until EOF. It returns nil at EOF and an I/O error
// otherwise; oversized and unparseable lines are counted, not fatal.
func (s LogStreamer) consume(r io.Reader) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var buf []byte
	for {
		line, err := readLine(br, buf, maxLineBytes)
		switch {
		case errors.Is(err, ErrLineTooLong):
			s.event()
			s.parseError(ParseErrorTooLong)
		case err != nil:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		case len(line) > 0:
			s.handleLine(line)
		}
		// Zero the reply text so it does not sit in the reused buffer until
		// the next line overwrites it. (bufio.Reader's own 64 KiB window is
		// not cleared; nothing reads it back.)
		clear(line)
		buf = line[:0]
		if cap(buf) > retainBufferBytes {
			buf = nil
		}
	}
}

func (s LogStreamer) handleLine(line []byte) {
	s.event()
	stats, ok, err := ParsePredictionStats(line)
	switch {
	case errors.Is(err, ErrMissingStats):
		s.parseError(ParseErrorMissingStats)
	case err != nil:
		s.parseError(ParseErrorMalformed)
	case ok && s.Callbacks.OnStats != nil:
		s.Callbacks.OnStats(stats)
	}
}

func (s LogStreamer) event() {
	if s.Callbacks.OnEvent != nil {
		s.Callbacks.OnEvent()
	}
}

func (s LogStreamer) parseError(reason string) {
	if s.Callbacks.OnParseError != nil {
		s.Callbacks.OnParseError(reason)
	}
}

func (s LogStreamer) setState(up bool) {
	if s.Callbacks.OnState != nil {
		s.Callbacks.OnState(up)
	}
}

// readLine returns the next line without its line ending, reusing buf's
// storage. A line longer than limit is drained to its newline and reported as
// ErrLineTooLong, so one oversized event costs one parse error instead of
// stopping the stream (bufio.Scanner stops for good at its limit). A final
// line without a newline, as when lms dies mid-write, is returned as a line;
// the next call reports io.EOF.
func readLine(r *bufio.Reader, buf []byte, limit int) ([]byte, error) {
	buf = buf[:0]
	tooLong := false
	for {
		frag, err := r.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(frag) > limit+1 { // +1: the newline itself
				clear(buf)
				buf = buf[:0]
				tooLong = true
			} else {
				buf = append(buf, frag...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if tooLong {
			if err == nil || errors.Is(err, io.EOF) {
				return buf, ErrLineTooLong
			}
			return buf, err
		}
		if err == nil || (errors.Is(err, io.EOF) && len(buf) > 0) {
			return trimEOL(buf), nil
		}
		return buf, err
	}
}

func trimEOL(b []byte) []byte {
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	if n := len(b); n > 0 && b[n-1] == '\r' {
		b = b[:n-1]
	}
	return b
}
