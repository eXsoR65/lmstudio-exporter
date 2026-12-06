package metrics

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eXsoR65/lmstudio-exporter/internal/lms"
)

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

func TestMetricsOutput(t *testing.T) {
	store := NewStore("0.1.0", "abc123", "2026-08-17T00:00:00Z")
	store.SetLogStreamEnabled(true)
	store.SetPoll(lms.DaemonStatus{Running: true, PID: 42}, []lms.Model{{Identifier: "qwen/test", Type: "llm", Generating: true, QueueDepth: 2, ContextLength: 40960}}, true)
	store.ObservePrediction(realStats)
	eos := realStats
	eos.StopReason = "eosFound"
	store.ObservePrediction(eos)

	out := render(store)
	mustContain(t, out,
		"lmstudio_up 1",
		"lmstudio_exporter_log_stream_enabled 1",
		`lmstudio_model_generating{model="qwen/test",type="llm",remote="false"} 1`,
		`lmstudio_model_queue_depth{model="qwen/test",type="llm",remote="false"} 2`,
		`lmstudio_requests_total{model="qwen/test",stop_reason="eosFound"} 1`,
		`lmstudio_requests_total{model="qwen/test",stop_reason="toolCalls"} 1`,
		`lmstudio_input_tokens_total{model="qwen/test"} 48486`,
		`lmstudio_time_to_first_token_seconds_bucket{model="qwen/test",le="10"} 0`,
		`lmstudio_time_to_first_token_seconds_bucket{model="qwen/test",le="20"} 2`,
		`lmstudio_prompt_tokens_bucket{model="qwen/test",le="16384"} 0`,
		`lmstudio_prompt_tokens_bucket{model="qwen/test",le="32768"} 2`,
		// (24243+252)/40960 = 0.598
		`lmstudio_context_utilization_ratio_bucket{model="qwen/test",le="0.5"} 0`,
		`lmstudio_context_utilization_ratio_bucket{model="qwen/test",le="0.75"} 2`,
		`lmstudio_tokens_per_second_count{model="qwen/test"} 2`,
	)
	// Removed: *_last gauges were sampled at scrape time, froze after
	// unload, and duplicated the histograms. Reasoning tokens and model load
	// time have no field in LM Studio's stats.
	mustNotContain(t, out, "_tokens_last", "_ratio_last", "_per_second_last", "lmstudio_reasoning_tokens", "lmstudio_model_load_seconds")
	assertValidExposition(t, out)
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

// A loaded local LLM's inference series start at 0, before its first
// prediction. Prometheus sees an increase only between two samples, so a
// series first scraped at 1 loses that request from rate() and increase();
// live, that hid 5 of 7 requests.
func TestLoadedLLMExportsInferenceSeriesAtZero(t *testing.T) {
	store := NewStore("", "", "")
	store.SetLogStreamEnabled(true)
	store.SetPoll(lms.DaemonStatus{Running: true}, []lms.Model{{Identifier: "qwen/test", Type: "llm", ContextLength: 40960}}, true)
	out := render(store)
	for _, reason := range knownStopReasons {
		mustContain(t, out, fmt.Sprintf(`lmstudio_requests_total{model="qwen/test",stop_reason=%q} 0`, reason))
	}
	mustContain(t, out,
		`lmstudio_input_tokens_total{model="qwen/test"} 0`,
		`lmstudio_output_tokens_total{model="qwen/test"} 0`,
		`lmstudio_tokens_per_second_bucket{model="qwen/test",le="+Inf"} 0`,
		`lmstudio_tokens_per_second_count{model="qwen/test"} 0`,
		`lmstudio_time_to_first_token_seconds_count{model="qwen/test"} 0`,
		`lmstudio_generation_seconds_count{model="qwen/test"} 0`,
		`lmstudio_prompt_tokens_count{model="qwen/test"} 0`,
		`lmstudio_context_utilization_ratio_count{model="qwen/test"} 0`,
	)
	// Draft tokens stay absent: a constant 0 would read as "all rejected".
	mustNotContain(t, out, "lmstudio_accepted_draft_tokens_total{")
	assertValidExposition(t, out)

	// The first prediction moves the series that were already scraped at 0.
	store.ObservePrediction(realStats)
	mustContain(t, render(store),
		`lmstudio_requests_total{model="qwen/test",stop_reason="toolCalls"} 1`,
		`lmstudio_requests_total{model="qwen/test",stop_reason="eosFound"} 0`,
		`lmstudio_tokens_per_second_count{model="qwen/test"} 1`,
	)
}

func TestLLMTypeCaseExportsInferenceSeriesAtZero(t *testing.T) {
	for _, modelType := range []string{"LLM", "LlM"} {
		t.Run(modelType, func(t *testing.T) {
			models, err := lms.ParseModels([]byte(fmt.Sprintf(`[{"identifier":"qwen/test","type":%q}]`, modelType)))
			if err != nil {
				t.Fatal(err)
			}
			store := NewStore("", "", "")
			store.SetLogStreamEnabled(true)
			store.SetPoll(lms.DaemonStatus{Running: true}, models, true)
			out := render(store)
			mustContain(t, out,
				fmt.Sprintf(`lmstudio_model_loaded{model="qwen/test",type=%q,remote="false"} 1`, modelType),
				`lmstudio_requests_total{model="qwen/test",stop_reason="eosFound"} 0`,
				`lmstudio_input_tokens_total{model="qwen/test"} 0`,
				`lmstudio_output_tokens_total{model="qwen/test"} 0`,
				`lmstudio_tokens_per_second_count{model="qwen/test"} 0`,
			)
			assertValidExposition(t, out)
		})
	}
}

func TestDisabledLogStreamOmitsInferenceSeries(t *testing.T) {
	store := NewStore("", "", "")
	store.SetLogStreamEnabled(false)
	store.SetPoll(lms.DaemonStatus{Running: true}, []lms.Model{
		{Identifier: "qwen/test", Type: "llm", Generating: true},
	}, true)
	out := render(store)
	mustContain(t, out,
		"lmstudio_exporter_log_stream_enabled 0",
		"lmstudio_loaded_models 1",
		`lmstudio_model_generating{model="qwen/test",type="llm",remote="false"} 1`,
	)
	mustNotContain(t, out,
		"lmstudio_requests_total{",
		"lmstudio_input_tokens_total{",
		"lmstudio_output_tokens_total{",
		"lmstudio_accepted_draft_tokens_total{",
	)
	for _, name := range []string{
		"lmstudio_tokens_per_second",
		"lmstudio_time_to_first_token_seconds",
		"lmstudio_generation_seconds",
		"lmstudio_prompt_tokens",
		"lmstudio_context_utilization_ratio",
	} {
		mustNotContain(t, out, name+"_bucket{", name+"_sum{", name+"_count{")
	}
	if len(store.Snapshot().Inference) != 0 {
		t.Fatal("disabled collection created inference state")
	}
	assertValidExposition(t, out)
}

// Only a local LLM gets inference series from lms ps. The log stream
// reports this machine's predictions, so an embedding or LM Link model's
// series would never move; a model lms ps gives no type, or a failed poll,
// keeps the old behavior of series created by the first prediction.
func TestOnlyLocalLLMsGetInferenceSeriesOnLoad(t *testing.T) {
	store := NewStore("", "", "")
	store.SetLogStreamEnabled(true)
	status := lms.DaemonStatus{Running: true}
	store.SetPoll(status, []lms.Model{{Identifier: "failed/poll", Type: "llm"}}, false)
	store.SetPoll(status, []lms.Model{
		{Identifier: "text-embedding", Type: "embedding"},
		{Identifier: "remote/llm", Type: "llm", Remote: true},
		{Identifier: "untyped/model", Type: "unknown"},
	}, true)
	out := render(store)
	mustContain(t, out, "lmstudio_loaded_models 3")
	mustNotContain(t, out, "lmstudio_requests_total{", "lmstudio_input_tokens_total{", "lmstudio_tokens_per_second_bucket{")
}

// Reloading a model must not recreate its inference state: a drop back to 0
// reads as a counter reset, and increase() would count the history again.
func TestReloadKeepsInferenceCounters(t *testing.T) {
	store := NewStore("", "", "")
	store.SetLogStreamEnabled(true)
	status := lms.DaemonStatus{Running: true}
	llm := []lms.Model{{Identifier: "qwen/test", Type: "llm"}}
	store.SetPoll(status, llm, true)
	store.ObservePrediction(realStats)
	store.SetPoll(status, nil, true)
	store.SetPoll(status, llm, true)
	mustContain(t, render(store),
		`lmstudio_requests_total{model="qwen/test",stop_reason="toolCalls"} 1`,
		`lmstudio_input_tokens_total{model="qwen/test"} 24243`,
	)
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
	mustContain(t, render(store), `lmstudio_context_utilization_ratio_bucket{model="google/gemma",le="0.5"} 1`)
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

func TestHandlerRejectsWrites(t *testing.T) {
	h := Handler{Store: NewStore("", "", "")}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, "/metrics", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: status %d, want 405", method, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "lmstudio_up") {
		t.Fatalf("GET: status %d", rec.Code)
	}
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
