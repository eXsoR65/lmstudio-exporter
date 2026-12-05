package lms

import (
	"errors"
	"strings"
	"testing"
)

// Lines captured from `lms log stream --source model --filter output --stats
// --json` on LM Studio 0.4.x (2026-12-05), reply text replaced.
const (
	realLineEOS   = `{"timestamp":1796483212458,"data":{"type":"llm.prediction.output","output":"<reply text>","stats":{"stopReason":"eosFound","tokensPerSecond":51.85,"timeToFirstTokenSec":0.5845,"totalTimeSec":1.0281,"promptTokensCount":26,"predictedTokensCount":24,"totalTokensCount":50},"modelIdentifier":"qwen/qwen4-35b-a3b"}}`
	realLineTools = `{"timestamp":1796483215132,"data":{"type":"llm.prediction.output","output":"<reply text>","stats":{"stopReason":"toolCalls","tokensPerSecond":61.42,"timeToFirstTokenSec":11.85,"totalTimeSec":15.94,"promptTokensCount":24243,"predictedTokensCount":252,"totalTokensCount":24495},"modelIdentifier":"qwen/qwen4-35b-a3b"}}`
)

func TestParsePredictionStats(t *testing.T) {
	tests := []struct {
		name    string
		line    string
		wantOK  bool
		wantErr error
		want    PredictionStats
	}{
		{
			name:   "real eosFound line",
			line:   realLineEOS,
			wantOK: true,
			want: PredictionStats{
				Model: "qwen/qwen4-35b-a3b", StopReason: "eosFound",
				InputTokens: 26, HasInputTokens: true,
				OutputTokens: 24, HasOutputTokens: true,
				TokensPerSecond: 51.85, HasTokensPerSecond: true,
				TimeToFirstToken: 0.5845, HasTTFT: true,
				GenerationTime: 1.0281, HasGenerationTime: true,
			},
		},
		{
			name:   "real toolCalls line with 24K prompt",
			line:   realLineTools,
			wantOK: true,
			want: PredictionStats{
				Model: "qwen/qwen4-35b-a3b", StopReason: "toolCalls",
				InputTokens: 24243, HasInputTokens: true,
				OutputTokens: 252, HasOutputTokens: true,
				TokensPerSecond: 61.42, HasTokensPerSecond: true,
				TimeToFirstToken: 11.85, HasTTFT: true,
				GenerationTime: 15.94, HasGenerationTime: true,
			},
		},
		{
			// Draft tokens are reported only with a draft model loaded; the
			// real lines above must leave HasDraftTokens false.
			name:   "accepted draft tokens when present",
			line:   `{"data":{"type":"llm.prediction.output","modelIdentifier":"m","stats":{"stopReason":"eosFound","acceptedDraftTokensCount":17}}}`,
			wantOK: true,
			want:   PredictionStats{Model: "m", StopReason: "eosFound", AcceptedDraftTokens: 17, HasDraftTokens: true},
		},
		{
			// The set of stop reasons is LM Studio's to extend; new values
			// pass through unchanged.
			name:   "unknown but well-formed stopReason passes through",
			line:   `{"data":{"type":"llm.prediction.output","modelIdentifier":"m","stats":{"stopReason":"maxPredictedTokensReached"}}}`,
			wantOK: true,
			want:   PredictionStats{Model: "m", StopReason: "maxPredictedTokensReached"},
		},
		{
			name:   "stopReason with spaces becomes other",
			line:   `{"data":{"type":"llm.prediction.output","modelIdentifier":"m","stats":{"stopReason":"stopped by user"}}}`,
			wantOK: true,
			want:   PredictionStats{Model: "m", StopReason: "other"},
		},
		{
			name:   "missing stopReason becomes unknown",
			line:   `{"data":{"type":"llm.prediction.output","modelIdentifier":"m","stats":{"promptTokensCount":5}}}`,
			wantOK: true,
			want:   PredictionStats{Model: "m", StopReason: "unknown", InputTokens: 5, HasInputTokens: true},
		},
		{
			name:   "missing modelIdentifier becomes unknown",
			line:   `{"data":{"type":"llm.prediction.output","stats":{"stopReason":"eosFound"}}}`,
			wantOK: true,
			want:   PredictionStats{Model: "unknown", StopReason: "eosFound"},
		},
		{
			// A negative add would make a counter go down.
			name:   "negative counts are dropped",
			line:   `{"data":{"type":"llm.prediction.output","modelIdentifier":"m","stats":{"stopReason":"eosFound","promptTokensCount":-3,"predictedTokensCount":4}}}`,
			wantOK: true,
			want:   PredictionStats{Model: "m", StopReason: "eosFound", OutputTokens: 4, HasOutputTokens: true},
		},
		{
			name:   "unwrapped event still parses",
			line:   `{"type":"llm.prediction.output","modelIdentifier":"m","stats":{"stopReason":"eosFound","tokensPerSecond":9}}`,
			wantOK: true,
			want:   PredictionStats{Model: "m", StopReason: "eosFound", TokensPerSecond: 9, HasTokensPerSecond: true},
		},
		{
			// Seen when the stream runs without --filter output.
			name: "prompt input event is ignored",
			line: `{"timestamp":1,"data":{"type":"llm.prediction.input","input":"<prompt text>","modelIdentifier":"m"}}`,
		},
		{
			name: "unknown event type is ignored even with stats",
			line: `{"data":{"type":"llm.something.new","modelIdentifier":"m","stats":{"promptTokensCount":1}}}`,
		},
		{
			name: "object without type is ignored",
			line: `{"timestamp":1}`,
		},
		{
			name:    "output event without stats",
			line:    `{"data":{"type":"llm.prediction.output","output":"<reply text>","modelIdentifier":"m"}}`,
			wantErr: ErrMissingStats,
		},
		{
			name:    "truncated line",
			line:    realLineEOS[:len(realLineEOS)/2],
			wantErr: ErrMalformedEvent,
		},
		{
			name:    "two events on one line",
			line:    realLineEOS + realLineTools,
			wantErr: ErrMalformedEvent,
		},
		{
			name:    "stat with wrong type",
			line:    `{"data":{"type":"llm.prediction.output","stats":{"promptTokensCount":"26"}}}`,
			wantErr: ErrMalformedEvent,
		},
		{
			name:    "array instead of object",
			line:    `[1,2,3]`,
			wantErr: ErrMalformedEvent,
		},
		{
			name:    "not JSON",
			line:    `lms: connection refused`,
			wantErr: ErrMalformedEvent,
		},
		{
			name:    "empty",
			line:    ``,
			wantErr: ErrMalformedEvent,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok, err := ParsePredictionStats([]byte(tt.line))
			if !errors.Is(err, tt.wantErr) || (err != nil) != (tt.wantErr != nil) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if got != tt.want {
				t.Fatalf("stats:\n got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

// A reply longer than bufio.Scanner's 64 KiB default must parse normally.
func TestParsePredictionStatsLongReply(t *testing.T) {
	line := strings.Replace(realLineEOS, "<reply text>", strings.Repeat("x", 512*1024), 1)
	got, ok, err := ParsePredictionStats([]byte(line))
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got.InputTokens != 26 || got.OutputTokens != 24 {
		t.Fatalf("unexpected stats: %+v", got)
	}
}

const canary = "CANARY-7f3e-do-not-leak"

// Parse errors are logged by nothing today, but they must stay safe to log:
// encoding/json's errors can quote the input, so they are replaced.
func TestParseErrorsNeverContainInput(t *testing.T) {
	lines := []string{
		canary,
		`{"data":{"type":"llm.prediction.output","output":"` + canary,
		`{"data":{"type":"llm.prediction.output","stats":{"promptTokensCount":"` + canary + `"}}}`,
		`{"data":{"type":"llm.prediction.output","stats":{"promptTokensCount":1}}}` + canary,
		`{"data":{"type":"llm.prediction.output","output":"` + canary + `"}}`,
	}
	for _, line := range lines {
		_, _, err := ParsePredictionStats([]byte(line))
		if err == nil {
			t.Fatalf("expected an error for %q", line)
		}
		if strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), "CANARY") {
			t.Fatalf("error leaks input: %v", err)
		}
	}
}

// The stop_reason label must not carry free text from the line.
func TestStopReasonNeverCarriesFreeText(t *testing.T) {
	line := `{"data":{"type":"llm.prediction.output","stats":{"stopReason":"` + canary + ` and more"}}}`
	got, ok, err := ParsePredictionStats([]byte(line))
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got.StopReason != "other" {
		t.Fatalf("StopReason = %q, want other", got.StopReason)
	}
	long := strings.Repeat("a", maxStopReasonLen+1)
	if r := sanitizeStopReason(long); r != "other" {
		t.Fatalf("over-long stop reason = %q, want other", r)
	}
}
