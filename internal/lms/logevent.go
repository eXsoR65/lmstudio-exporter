package lms

import (
	"encoding/json"
	"errors"
)

// Parse failures carry no input bytes. encoding/json's own errors can quote
// part of the line (a SyntaxError names the offending character, an
// UnmarshalTypeError a number literal), and a log line holds the model's
// reply, so the decoder error is dropped rather than wrapped.
var (
	// ErrMalformedEvent: the line is not one well-formed JSON object of the
	// expected shape (truncated, concatenated, or a field has the wrong type).
	ErrMalformedEvent = errors.New("malformed log event")
	// ErrMissingStats: an llm.prediction.output event arrived without a stats
	// object. The stream runs with --stats, so this signals schema drift.
	ErrMissingStats = errors.New("prediction output event without stats")
)

// predictionOutputType is the only event type that carries completed
// prediction stats. Other types (llm.prediction.input when the stream runs
// without --filter output, or types LM Studio adds later) are ignored.
const predictionOutputType = "llm.prediction.output"

// logLine mirrors one line of
//
//	lms log stream --source model --filter output --stats --json
//
// as captured from LM Studio 0.4.x on 2026-12-05:
//
//	{"timestamp":1796483212458,"data":{"type":"llm.prediction.output",
//	 "output":"<reply>","stats":{...},"modelIdentifier":"qwen/qwen4-35b-a3b"}}
//
// It has no field for "output" (nor for the prompt in llm.prediction.input):
// encoding/json skips keys with no matching field without allocating them,
// so reply and prompt text are never copied into a Go value. Do not add a
// catch-all (map[string]any, json.RawMessage) here.
//
// The embedded logEvent accepts the same fields at the top level when "data"
// is absent, so an LM Studio build that does not wrap events still parses.
type logLine struct {
	Data *logEvent `json:"data"`
	logEvent
}

type logEvent struct {
	Type            string    `json:"type"`
	ModelIdentifier string    `json:"modelIdentifier"`
	Stats           *logStats `json:"stats"`
}

// logStats lists only fields LM Studio defines for prediction stats. Pointers
// distinguish "absent" from 0 so absent fields never become a misleading 0.
type logStats struct {
	StopReason           string   `json:"stopReason"`
	TokensPerSecond      *float64 `json:"tokensPerSecond"`
	TimeToFirstTokenSec  *float64 `json:"timeToFirstTokenSec"`
	TotalTimeSec         *float64 `json:"totalTimeSec"`
	PromptTokensCount    *float64 `json:"promptTokensCount"`
	PredictedTokensCount *float64 `json:"predictedTokensCount"`
	// Part of LM Studio's prediction-stats schema, but filled only when a
	// draft model is loaded for speculative decoding. It was absent from the
	// 2026-12-05 capture (no draft model loaded).
	AcceptedDraftTokensCount *float64 `json:"acceptedDraftTokensCount"`
}

// ParsePredictionStats decodes one log-stream line. ok is false, with a nil
// error, for well-formed events that carry no prediction stats (another event
// type). Errors are ErrMalformedEvent or ErrMissingStats and never include
// any part of data.
func ParsePredictionStats(data []byte) (stats PredictionStats, ok bool, err error) {
	var line logLine
	if json.Unmarshal(data, &line) != nil {
		return PredictionStats{}, false, ErrMalformedEvent
	}
	ev := &line.logEvent
	if line.Data != nil {
		ev = line.Data
	}
	if ev.Type != predictionOutputType {
		return PredictionStats{}, false, nil
	}
	if ev.Stats == nil {
		return PredictionStats{}, false, ErrMissingStats
	}

	st := ev.Stats
	stats = PredictionStats{
		Model:      ev.ModelIdentifier,
		StopReason: sanitizeStopReason(st.StopReason),
	}
	if stats.Model == "" {
		stats.Model = "unknown"
	}
	stats.InputTokens, stats.HasInputTokens = nonNegative(st.PromptTokensCount)
	stats.OutputTokens, stats.HasOutputTokens = nonNegative(st.PredictedTokensCount)
	stats.AcceptedDraftTokens, stats.HasDraftTokens = nonNegative(st.AcceptedDraftTokensCount)
	stats.TokensPerSecond, stats.HasTokensPerSecond = nonNegative(st.TokensPerSecond)
	stats.TimeToFirstToken, stats.HasTTFT = nonNegative(st.TimeToFirstTokenSec)
	stats.GenerationTime, stats.HasGenerationTime = nonNegative(st.TotalTimeSec)
	return stats, true, nil
}

// nonNegative drops negative values: they feed counters, and a negative add
// would make a counter go down, which Prometheus reads as a reset.
func nonNegative(p *float64) (float64, bool) {
	if p == nil || *p < 0 {
		return 0, false
	}
	return *p, true
}

// maxStopReasonLen bounds the stop_reason label. LM Studio's values are short
// camelCase words (eosFound, toolCalls, maxPredictedTokensReached).
const maxStopReasonLen = 48

// sanitizeStopReason turns stopReason into a label value without hard-coding
// LM Studio's set, which grows over releases. Anything that does not look
// like an identifier becomes "other", so a malformed or hostile value cannot
// create unbounded series or carry arbitrary text into /metrics.
func sanitizeStopReason(s string) string {
	if s == "" {
		return "unknown"
	}
	if len(s) > maxStopReasonLen {
		return "other"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return "other"
		}
	}
	return s
}
