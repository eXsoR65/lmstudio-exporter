package metrics

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/eXsoR65/lmstudio-exporter/internal/lms"
)

type Handler struct {
	Store *Store
}

func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Read-only endpoint: refuse anything that could be mistaken for a write.
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	writeMetrics(w, h.Store.Snapshot())
}

// parseErrorReasons are always exported, at 0 until seen, so that
// increase() in an alert sees the first error instead of a new series.
var parseErrorReasons = []string{lms.ParseErrorMalformed, lms.ParseErrorMissingStats, lms.ParseErrorTooLong}

func writeMetrics(w io.Writer, s Snapshot) {
	metricHeader(w, "lmstudio_exporter_build_info", "A metric with a constant '1' value labeled by exporter build information.", "gauge")
	fmt.Fprintf(w, "lmstudio_exporter_build_info{version=%s,commit=%s,build_date=%s} 1\n", label(s.Version), label(s.Commit), label(s.BuildDate))

	metricHeader(w, "lmstudio_up", "Whether the LM Studio llmster daemon reports itself as running.", "gauge")
	fmt.Fprintf(w, "lmstudio_up %d\n", boolFloat(s.DaemonUp))
	metricHeader(w, "lmstudio_daemon_pid", "PID reported by the LM Studio llmster daemon, or 0 when unavailable.", "gauge")
	fmt.Fprintf(w, "lmstudio_daemon_pid %d\n", s.DaemonPID)
	metricHeader(w, "lmstudio_exporter_poll_success", "Whether the most recent LM Studio CLI poll completed successfully.", "gauge")
	fmt.Fprintf(w, "lmstudio_exporter_poll_success %d\n", boolFloat(s.PollSuccess))
	metricHeader(w, "lmstudio_exporter_last_poll_timestamp_seconds", "Unix timestamp of the most recent LM Studio CLI poll attempt.", "gauge")
	fmt.Fprintf(w, "lmstudio_exporter_last_poll_timestamp_seconds %s\n", float(s.LastPollUnix))
	metricHeader(w, "lmstudio_exporter_log_stream_enabled", "Whether inference-stat collection from lms log stream is enabled.", "gauge")
	fmt.Fprintf(w, "lmstudio_exporter_log_stream_enabled %d\n", boolFloat(s.LogStreamEnabled))
	metricHeader(w, "lmstudio_exporter_log_stream_up", "Whether the lms log stream subprocess is currently running.", "gauge")
	fmt.Fprintf(w, "lmstudio_exporter_log_stream_up %d\n", boolFloat(s.LogStreamUp))
	metricHeader(w, "lmstudio_exporter_log_events_total", "Number of non-empty lines read from lms log stream.", "counter")
	fmt.Fprintf(w, "lmstudio_exporter_log_events_total %d\n", s.LogEventsTotal)
	metricHeader(w, "lmstudio_exporter_log_parse_errors_total", "Log stream lines that yielded no stats, by reason: malformed (not valid JSON of the expected shape), missing_stats (prediction output without stats; schema drift), too_long (line over the size limit).", "counter")
	for _, reason := range parseErrorReasons {
		fmt.Fprintf(w, "lmstudio_exporter_log_parse_errors_total{reason=%s} %d\n", label(reason), s.LogParseErrors[reason])
	}

	metricHeader(w, "lmstudio_loaded_models", "Number of models currently reported as loaded by lms ps, including LM Link remote models.", "gauge")
	fmt.Fprintf(w, "lmstudio_loaded_models %d\n", len(s.Models))

	modelMetricHeaders(w)
	for _, model := range s.Models {
		labels := fmt.Sprintf("model=%s,type=%s,remote=%s", label(model.Identifier), label(model.Type), label(strconv.FormatBool(model.Remote)))
		fmt.Fprintf(w, "lmstudio_model_loaded{%s} 1\n", labels)
		fmt.Fprintf(w, "lmstudio_model_generating{%s} %d\n", labels, boolFloat(model.Generating))
		fmt.Fprintf(w, "lmstudio_model_queue_depth{%s} %s\n", labels, float(model.QueueDepth))
		if model.ContextLength > 0 {
			fmt.Fprintf(w, "lmstudio_model_context_length_tokens{%s} %s\n", labels, float(model.ContextLength))
		}
		if model.Parallel > 0 {
			fmt.Fprintf(w, "lmstudio_model_parallelism{%s} %s\n", labels, float(model.Parallel))
		}
		if model.SizeBytes > 0 {
			fmt.Fprintf(w, "lmstudio_model_size_bytes{%s} %s\n", labels, float(model.SizeBytes))
		}
	}

	inferenceMetricHeaders(w)
	for _, model := range sortedKeys(s.Inference) {
		inf := s.Inference[model]
		labels := "model=" + label(model)
		for _, reason := range sortedKeys(inf.RequestsByStopReason) {
			fmt.Fprintf(w, "lmstudio_requests_total{%s,stop_reason=%s} %d\n", labels, label(reason), inf.RequestsByStopReason[reason])
		}
		fmt.Fprintf(w, "lmstudio_input_tokens_total{%s} %s\n", labels, float(inf.InputTokensTotal))
		fmt.Fprintf(w, "lmstudio_output_tokens_total{%s} %s\n", labels, float(inf.OutputTokensTotal))
		if inf.HasDraftTokens {
			fmt.Fprintf(w, "lmstudio_accepted_draft_tokens_total{%s} %s\n", labels, float(inf.DraftTokensTotal))
		}
		writeHistogram(w, "lmstudio_tokens_per_second", labels, inf.TPS)
		writeHistogram(w, "lmstudio_time_to_first_token_seconds", labels, inf.TTFT)
		writeHistogram(w, "lmstudio_generation_seconds", labels, inf.Generation)
		writeHistogram(w, "lmstudio_prompt_tokens", labels, inf.PromptTokens)
		writeHistogram(w, "lmstudio_context_utilization_ratio", labels, inf.ContextUtilization)
	}
}

func modelMetricHeaders(w io.Writer) {
	metricHeader(w, "lmstudio_model_loaded", "Whether a model is currently loaded.", "gauge")
	metricHeader(w, "lmstudio_model_generating", "Whether a loaded model is currently generating.", "gauge")
	metricHeader(w, "lmstudio_model_queue_depth", "Number of prediction requests queued for a loaded model.", "gauge")
	metricHeader(w, "lmstudio_model_context_length_tokens", "Configured context length for a loaded model when reported by LM Studio.", "gauge")
	metricHeader(w, "lmstudio_model_parallelism", "Configured maximum concurrent predictions for a loaded model when reported by LM Studio.", "gauge")
	metricHeader(w, "lmstudio_model_size_bytes", "Loaded model size in bytes when reported by LM Studio.", "gauge")
}

func inferenceMetricHeaders(w io.Writer) {
	metricHeader(w, "lmstudio_requests_total", "Completed predictions observed from LM Studio, by stop reason.", "counter")
	metricHeader(w, "lmstudio_input_tokens_total", "Prompt tokens observed in completed predictions.", "counter")
	metricHeader(w, "lmstudio_output_tokens_total", "Predicted tokens observed in completed predictions.", "counter")
	metricHeader(w, "lmstudio_accepted_draft_tokens_total", "Accepted speculative-decoding draft tokens. Absent until LM Studio reports the field (only with a draft model loaded).", "counter")
	metricHeader(w, "lmstudio_tokens_per_second", "Distribution of token generation speed for completed predictions.", "histogram")
	metricHeader(w, "lmstudio_time_to_first_token_seconds", "Distribution of time to first token, including prompt processing, for completed predictions.", "histogram")
	metricHeader(w, "lmstudio_generation_seconds", "Distribution of total prediction time, including prompt processing.", "histogram")
	metricHeader(w, "lmstudio_prompt_tokens", "Distribution of prompt tokens per completed prediction.", "histogram")
	metricHeader(w, "lmstudio_context_utilization_ratio", "Approximate KV-cache pressure: per prediction, (prompt + predicted tokens) / loaded context length. Not a measurement of KV-cache memory; concurrent requests sharing the window are not summed.", "histogram")
}

func metricHeader(w io.Writer, name, help, typ string) {
	fmt.Fprintf(w, "# HELP %s %s\n", name, help)
	fmt.Fprintf(w, "# TYPE %s %s\n", name, typ)
}

// writeHistogram writes a histogram even with no observations: an empty one
// is how its series reach Prometheus at 0, so the first observation shows up
// in rate() (see knownStopReasons).
func writeHistogram(w io.Writer, name, baseLabels string, h HistogramSnapshot) {
	if len(h.Buckets) == 0 {
		return
	}
	for i, upper := range h.Buckets {
		fmt.Fprintf(w, "%s_bucket{%s,le=%s} %d\n", name, baseLabels, label(float(upper)), h.Counts[i])
	}
	fmt.Fprintf(w, "%s_bucket{%s,le=%s} %d\n", name, baseLabels, label("+Inf"), h.Count)
	fmt.Fprintf(w, "%s_sum{%s} %s\n", name, baseLabels, float(h.Sum))
	fmt.Fprintf(w, "%s_count{%s} %d\n", name, baseLabels, h.Count)
}

func boolFloat(v bool) int {
	if v {
		return 1
	}
	return 0
}

func float(v float64) string {
	if math.IsNaN(v) {
		return "NaN"
	}
	if math.IsInf(v, 1) {
		return "+Inf"
	}
	if math.IsInf(v, -1) {
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func label(v string) string {
	v = strings.ReplaceAll(v, "\\", "\\\\")
	v = strings.ReplaceAll(v, "\n", "\\n")
	v = strings.ReplaceAll(v, "\"", "\\\"")
	return "\"" + v + "\""
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
