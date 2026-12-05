package metrics

import (
	"bytes"
	"strings"
	"testing"

	"github.com/eXsoR65/lmstudio-exporter/internal/lms"
)

func TestMetricsOutput(t *testing.T) {
	store := NewStore("0.1.0", "abc123", "2026-08-17T00:00:00Z")
	store.SetLogStreamEnabled(true)
	store.SetPoll(lms.DaemonStatus{Running: true, PID: 42}, []lms.Model{{Identifier: "qwen/test", Type: "LLM", Generating: true, QueueDepth: 2, ContextLength: 1000}}, true)
	store.ObservePrediction(lms.PredictionStats{
		Model:              "qwen/test",
		StopReason:         "eosFound",
		InputTokens:        100,
		HasInputTokens:     true,
		OutputTokens:       20,
		HasOutputTokens:    true,
		TokensPerSecond:    25,
		HasTokensPerSecond: true,
		TimeToFirstToken:   0.5,
		HasTTFT:            true,
	})

	var buf bytes.Buffer
	writeMetrics(&buf, store.Snapshot())
	out := buf.String()
	for _, want := range []string{
		"lmstudio_up 1",
		"lmstudio_exporter_log_stream_enabled 1",
		`lmstudio_model_generating{model="qwen/test",type="LLM",remote="false"} 1`,
		`lmstudio_model_queue_depth{model="qwen/test",type="LLM",remote="false"} 2`,
		`lmstudio_requests_total{model="qwen/test",stop_reason="eosFound"} 1`,
		`lmstudio_input_tokens_total{model="qwen/test"} 100`,
		`lmstudio_input_tokens_last{model="qwen/test"} 100`,
		`lmstudio_output_tokens_last{model="qwen/test"} 20`,
		`lmstudio_context_tokens_last{model="qwen/test"} 120`,
		`lmstudio_context_utilization_ratio_last{model="qwen/test"} 0.12`,
		`lmstudio_tokens_per_second_last{model="qwen/test"} 25`,
		`lmstudio_time_to_first_token_seconds_count{model="qwen/test"} 1`,
		`lmstudio_time_to_first_token_seconds_bucket{model="qwen/test",le="0.05"} 0`,
		`lmstudio_time_to_first_token_seconds_bucket{model="qwen/test",le="120"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in metrics:\n%s", want, out)
		}
	}
}

func render(s *Store) string {
	var buf bytes.Buffer
	writeMetrics(&buf, s.Snapshot())
	return buf.String()
}

func mustContain(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in metrics:\n%s", want, out)
		}
	}
}

func mustNotContain(t *testing.T, out string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(out, u) {
			t.Fatalf("unexpected %q in metrics:\n%s", u, out)
		}
	}
}

// realStats matches the toolCalls line captured on 2026-12-05.
var realStats = lms.PredictionStats{
	Model: "qwen/test", StopReason: "toolCalls",
	InputTokens: 24243, HasInputTokens: true,
	OutputTokens: 252, HasOutputTokens: true,
	TokensPerSecond: 61.42, HasTokensPerSecond: true,
	TimeToFirstToken: 11.85, HasTTFT: true,
	GenerationTime: 15.94, HasGenerationTime: true,
}

// LM Studio reports acceptedDraftTokensCount only with a draft model loaded.
// Until then the series must be absent, not 0.
func TestDraftTokensAbsentUntilReported(t *testing.T) {
	store := NewStore("", "", "")
	store.ObservePrediction(realStats)
	mustNotContain(t, render(store), "lmstudio_accepted_draft_tokens_total{")

	withDraft := realStats
	withDraft.AcceptedDraftTokens, withDraft.HasDraftTokens = 40, true
	store.ObservePrediction(withDraft)
	mustContain(t, render(store), `lmstudio_accepted_draft_tokens_total{model="qwen/test"} 40`)
}

// An unloaded model's state series disappear; its counters stay.
func TestUnloadedModelDropsStateSeries(t *testing.T) {
	store := NewStore("", "", "")
	status := lms.DaemonStatus{Running: true}
	store.SetPoll(status, []lms.Model{
		{Identifier: "qwen/test", Type: "llm", ContextLength: 40960},
		{Identifier: "other/model", Type: "llm", Generating: true, ContextLength: 8192},
	}, true)
	store.ObservePrediction(lms.PredictionStats{Model: "other/model", StopReason: "eosFound"})
	mustContain(t, render(store), `lmstudio_model_generating{model="other/model"`, "lmstudio_loaded_models 2")

	store.SetPoll(status, []lms.Model{{Identifier: "qwen/test", Type: "llm", ContextLength: 40960}}, true)
	out := render(store)
	mustNotContain(t, out, `lmstudio_model_loaded{model="other/model"`, `lmstudio_model_generating{model="other/model"`, `lmstudio_model_context_length_tokens{model="other/model"`)
	mustContain(t, out, "lmstudio_loaded_models 1", `lmstudio_requests_total{model="other/model",stop_reason="eosFound"} 1`)
}

// LM Link can list a remote model with the same identifier as a local one.
// They must stay two series; merging them would hide one, and identical
// label sets would make Prometheus reject the scrape.
func TestRemoteAndLocalModelsAreDistinct(t *testing.T) {
	store := NewStore("", "", "")
	store.SetPoll(lms.DaemonStatus{Running: true}, []lms.Model{
		{Identifier: "google/gemma", Type: "llm", ContextLength: 16384, Remote: true},
		{Identifier: "google/gemma", Type: "llm", ContextLength: 8192},
	}, true)
	out := render(store)
	mustContain(t, out,
		`lmstudio_model_context_length_tokens{model="google/gemma",type="llm",remote="false"} 8192`,
		`lmstudio_model_context_length_tokens{model="google/gemma",type="llm",remote="true"} 16384`,
		"lmstudio_loaded_models 2",
	)
	assertValidExposition(t, out)

	// The log stream reports local predictions: the ratio uses the local
	// model's window. 4096/8192 = 0.5.
	store.ObservePrediction(lms.PredictionStats{Model: "google/gemma", StopReason: "eosFound", InputTokens: 4096, HasInputTokens: true})
	mustContain(t, render(store), `lmstudio_context_utilization_ratio_last{model="google/gemma"} 0.5`)
}

// assertValidExposition checks the two text-format mistakes that make
// Prometheus reject a whole scrape: a sample without a TYPE, and a duplicate
// series.
func assertValidExposition(t *testing.T, out string) {
	t.Helper()
	typed := map[string]string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.HasPrefix(line, "# TYPE ") {
			f := strings.Fields(line)
			typed[f[2]] = f[3]
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		series := line[:strings.LastIndex(line, " ")]
		if seen[series] {
			t.Fatalf("duplicate series %s", series)
		}
		seen[series] = true
		name := series
		if i := strings.IndexByte(name, '{'); i >= 0 {
			name = name[:i]
		}
		base := name
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			if b, ok := strings.CutSuffix(name, suffix); ok && typed[b] == "histogram" {
				base = b
			}
		}
		if typed[base] == "" {
			t.Fatalf("sample %s has no TYPE", name)
		}
	}
}

// Every reason is exported from the start so increase() sees the first error.
func TestParseErrorReasonsExportedAtZero(t *testing.T) {
	store := NewStore("", "", "")
	out := render(store)
	mustContain(t, out,
		`lmstudio_exporter_log_parse_errors_total{reason="malformed"} 0`,
		`lmstudio_exporter_log_parse_errors_total{reason="missing_stats"} 0`,
		`lmstudio_exporter_log_parse_errors_total{reason="too_long"} 0`,
	)
	store.IncLogParseError(lms.ParseErrorTooLong)
	mustContain(t, render(store), `lmstudio_exporter_log_parse_errors_total{reason="too_long"} 1`)
}
