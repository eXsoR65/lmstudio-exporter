//go:build !windows

package lms_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/eXsoR65/lmstudio-exporter/internal/lms"
	"github.com/eXsoR65/lmstudio-exporter/internal/metrics"
)

const (
	canary  = "CANARY-7f3e-do-not-leak"
	eosLine = `{"timestamp":1796483212458,"data":{"type":"llm.prediction.output","output":"<reply text>","stats":{"stopReason":"eosFound","tokensPerSecond":51.85,"timeToFirstTokenSec":0.5845,"totalTimeSec":1.0281,"promptTokensCount":26,"predictedTokensCount":24,"totalTokensCount":50},"modelIdentifier":"qwen/qwen4-35b-a3b"}}`
)

// fakeLMS writes an executable shell script standing in for lms. The script
// can find its own directory as $D for fixtures and state files.
func fakeLMS(t *testing.T, body string) (path, dir string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "lms")
	script := "#!/bin/sh\nD=\"$(dirname \"$0\")\"\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func scrape(t *testing.T, store *metrics.Store) string {
	t.Helper()
	rec := httptest.NewRecorder()
	metrics.Handler{Store: store}.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return rec.Body.String()
}

func metricValue(t *testing.T, body, series string) float64 {
	t.Helper()
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(series) + ` (\S+)$`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("series %s not found in:\n%s", series, body)
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type stateLog struct {
	mu     sync.Mutex
	states []bool
}

func (s *stateLog) record(up bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states = append(s.states, up)
}

func (s *stateLog) snapshot() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bool(nil), s.states...)
}

func newStreamer(path string, store *metrics.Store, states *stateLog, logger *slog.Logger) lms.LogStreamer {
	return lms.LogStreamer{
		Path:       path,
		Logger:     logger,
		MinBackoff: 10 * time.Millisecond,
		MaxBackoff: 20 * time.Millisecond,
		Callbacks: lms.LogStreamCallbacks{
			OnStats: store.ObservePrediction,
			OnState: func(up bool) {
				store.SetLogStreamUp(up)
				if states != nil {
					states.record(up)
				}
			},
			OnParseError: store.IncLogParseError,
			OnEvent:      store.IncLogEvent,
		},
	}
}

func run(t *testing.T, s lms.LogStreamer) (cancel func()) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Run(ctx)
		close(done)
	}()
	return func() {
		stop()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("LogStreamer.Run did not return after cancel")
		}
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

// Each fake lms process emits one prediction and exits, as when LM Studio
// restarts. Counters must accumulate across processes: never reset to the
// new process's count, never count a line twice.
func TestLogStreamReconnectKeepsCounters(t *testing.T) {
	path, dir := fakeLMS(t, `echo run >> "$D/runs"; cat "$D/stream.jsonl"`)
	if err := os.WriteFile(filepath.Join(dir, "stream.jsonl"), []byte(eosLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := metrics.NewStore("test", "", "")
	states := &stateLog{}
	stop := run(t, newStreamer(path, store, states, nil))

	series := `lmstudio_requests_total{model="qwen/qwen4-35b-a3b",stop_reason="eosFound"}`
	waitFor(t, 10*time.Second, "three reconnects", func() bool {
		return strings.Contains(scrape(t, store), series+" 3")
	})
	stop()

	runs := countLines(t, filepath.Join(dir, "runs"))
	got := metricValue(t, scrape(t, store), series)
	// The last process may have been killed before its line was read, so
	// requests is runs or runs-1, never more (double count) and never 1
	// (reset).
	if got < 3 || got > float64(runs) || got < float64(runs-1) {
		t.Fatalf("requests_total = %v after %d lms runs", got, runs)
	}
	if v := metricValue(t, scrape(t, store), `lmstudio_input_tokens_total{model="qwen/qwen4-35b-a3b"}`); v != got*26 {
		t.Fatalf("input_tokens_total = %v, want %v", v, got*26)
	}

	st := states.snapshot()
	if len(st) < 6 {
		t.Fatalf("expected up/down for each of 3+ runs, got %v", st)
	}
	for i, up := range st {
		if up != (i%2 == 0) {
			t.Fatalf("log_stream_up sequence not alternating up/down: %v", st)
		}
	}
	if metricValue(t, scrape(t, store), "lmstudio_exporter_log_stream_up") != 0 {
		t.Fatal("log_stream_up should be 0 after Run returns")
	}
}

// lms missing entirely: Run keeps retrying, reports down, and still stops
// on cancel.
func TestLogStreamMissingBinary(t *testing.T) {
	store := metrics.NewStore("test", "", "")
	var logs bytes.Buffer
	var logMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(lockedWriter{&logMu, &logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	stop := run(t, newStreamer(filepath.Join(t.TempDir(), "no-such-lms"), store, nil, logger))
	waitFor(t, 5*time.Second, "a restart attempt", func() bool {
		logMu.Lock()
		defer logMu.Unlock()
		return strings.Count(logs.String(), "restarting") >= 2
	})
	stop()
	if metricValue(t, scrape(t, store), "lmstudio_exporter_log_stream_up") != 0 {
		t.Fatal("log_stream_up should be 0 when lms cannot start")
	}
}

// Shutdown must kill and reap lms even when a descendant keeps the stdout
// pipe open: Run returns promptly and the lms process is gone.
func TestLogStreamShutdownReapsChild(t *testing.T) {
	path, dir := fakeLMS(t, `echo $$ > "$D/pid"
sleep 300 &
echo $! > "$D/grandchild"
wait`)
	t.Cleanup(func() {
		if data, err := os.ReadFile(filepath.Join(dir, "grandchild")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	store := metrics.NewStore("test", "", "")
	stop := run(t, newStreamer(path, store, nil, nil))
	waitFor(t, 5*time.Second, "fake lms to start", func() bool {
		_, err := os.Stat(filepath.Join(dir, "grandchild"))
		return err == nil
	})
	data, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	stop() // fails the test if Run does not return within 10s
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Run took %v to return", elapsed)
	}
	// Reaped means no zombie either: signal 0 to a reaped pid fails.
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("lms pid %d still exists after Run returned", pid)
	}
}

// One oversized line must not stop the stream: it is counted and the next
// line still produces a request.
func TestLogStreamSurvivesLongLines(t *testing.T) {
	path, dir := fakeLMS(t, `cat "$D/stream.jsonl"; exec sleep 300`)
	long := strings.Replace(eosLine, "<reply text>", strings.Repeat("x", 256*1024), 1) // > 64 KiB, under the limit
	stream := long + "\n" + eosLine + "\n"
	if err := os.WriteFile(filepath.Join(dir, "stream.jsonl"), []byte(stream), 0o644); err != nil {
		t.Fatal(err)
	}
	store := metrics.NewStore("test", "", "")
	stop := run(t, newStreamer(path, store, nil, nil))
	series := `lmstudio_requests_total{model="qwen/qwen4-35b-a3b",stop_reason="eosFound"}`
	waitFor(t, 5*time.Second, "both requests", func() bool {
		return strings.Contains(scrape(t, store), series+" 2")
	})
	stop()
}

// Privacy guard: malformed lines carrying text, and lms writing text to
// stderr and failing, must leave no trace in exporter logs (at debug level)
// or in /metrics.
func TestCanaryNeverReachesLogsOrMetrics(t *testing.T) {
	lines := []string{
		canary,
		`{"data":{"type":"llm.prediction.output","output":"` + canary,
		`{"data":{"type":"llm.prediction.output","output":"` + canary + `"}}`,
		`{"data":{"type":"llm.prediction.output","output":"` + canary + `","stats":{"promptTokensCount":"` + canary + `"}}}`,
		`{"data":{"type":"llm.prediction.output","output":"` + canary + `","modelIdentifier":"m","stats":{"stopReason":"` + canary + ` x"}}}`,
		`{"data":{"type":"llm.prediction.input","input":"` + canary + `","modelIdentifier":"m"}}`,
		strings.Repeat(canary, 2_000_000), // ~46 MiB: over the line limit
	}
	// The first log-stream run emits the lines, writes to stderr and fails
	// (exercising the restart log line); later runs idle so counts are exact.
	path, dir := fakeLMS(t, `case "$1" in
log) [ -f "$D/ran" ] && exec sleep 300; touch "$D/ran"
     cat "$D/stream.jsonl"; echo "`+canary+` on stderr" >&2; exit 3;;
*) echo "`+canary+` on stderr" >&2; echo "`+canary+` on stdout"; exit 1;;
esac`)
	if err := os.WriteFile(filepath.Join(dir, "stream.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	var logMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(lockedWriter{&logMu, &logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	store := metrics.NewStore("test", "", "")
	stop := run(t, newStreamer(path, store, nil, logger))
	waitFor(t, 20*time.Second, "all lines processed and the failed run logged", func() bool {
		logMu.Lock()
		restarted := strings.Contains(logs.String(), "restarting")
		logMu.Unlock()
		return restarted && strings.Contains(scrape(t, store), `lmstudio_exporter_log_parse_errors_total{reason="too_long"} 1`)
	})
	stop()

	// The poll path: lms ps / daemon status failing with text on stderr
	// and stdout. Their errors are what main logs.
	runner := lms.Runner{Path: path, Timeout: 5 * time.Second}
	_, psErr := runner.Models(context.Background())
	_, dsErr := runner.DaemonStatus(context.Background())
	for _, err := range []error{psErr, dsErr} {
		if err == nil {
			t.Fatal("expected the fake lms to fail")
		}
		logger.Debug("poll failed", "error", err)
	}

	body := scrape(t, store)
	logMu.Lock()
	logged := logs.String()
	logMu.Unlock()
	for name, text := range map[string]string{"logs": logged, "metrics": body} {
		if strings.Contains(text, "CANARY") {
			t.Fatalf("canary leaked into %s:\n%.2000s", name, text)
		}
	}
	// And the lines really were seen, so the absence above means something.
	if v := metricValue(t, body, `lmstudio_exporter_log_parse_errors_total{reason="malformed"}`); v != 3 {
		t.Fatalf("malformed = %v, want 3", v)
	}
	if v := metricValue(t, body, `lmstudio_exporter_log_parse_errors_total{reason="missing_stats"}`); v != 1 {
		t.Fatalf("missing_stats = %v, want 1", v)
	}
	if !strings.Contains(body, `stop_reason="other"`) {
		t.Fatalf("free-text stopReason should be reported as other:\n%s", body)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
