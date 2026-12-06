package metrics

import (
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/eXsoR65/lmstudio-exporter/internal/lms"
)

// Histogram buckets sized for local LLMs on Apple Silicon. Changing a bucket
// set changes every *_bucket series, so dashboards' histogram_quantile
// windows straddling the change are briefly wrong.
var (
	// Small models on M-series reach 100-150 tok/s; large dense ones fall to
	// single digits.
	tpsBuckets = []float64{2.5, 5, 10, 15, 20, 30, 40, 50, 60, 80, 100, 150, 200}
	// TTFT includes prompt processing: 11.9s was observed for a 24K-token
	// prompt, so the range must reach minutes for 100K+ prompts.
	ttftBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 30, 60, 120}
	// Total request time, from a one-line reply to a long agentic turn.
	generationBuckets = []float64{0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600}
	// Powers of two from 128 to 256Ki tokens: chat turns sit at the bottom,
	// Cline-style agent prompts (system prompt + tool definitions + history)
	// at 16K-128K.
	promptTokenBuckets = []float64{128, 256, 512, 1024, 2048, 4096, 8192, 16384, 32768, 65536, 131072, 262144}
	// Fraction of the loaded context window one request used.
	contextRatioBuckets = []float64{0.1, 0.25, 0.5, 0.75, 0.9, 0.95, 1}
)

// ModelKey identifies a loaded model. Remote is part of the key because LM
// Link can list a remote model with the same identifier as a local one;
// keying by identifier alone would merge them, and two series with the same
// labels would make Prometheus reject the whole scrape.
type ModelKey struct {
	Identifier string
	Remote     bool
}

type ModelState struct {
	Identifier    string
	Type          string
	Remote        bool
	Generating    bool
	QueueDepth    float64
	ContextLength float64
	Parallel      float64
	SizeBytes     float64
}

// InferenceState accumulates per-model counters and histograms from the log
// stream. Unlike ModelState it is never dropped when a model unloads:
// dropping a counter and re-creating it on the next load reads as a reset,
// and rate() over an idle counter is already 0. Nothing in it is a
// point-in-time value that could go stale.
type InferenceState struct {
	// RequestsByStopReason counts completed predictions by sanitized
	// stopReason (see lms.PredictionStats.StopReason).
	RequestsByStopReason map[string]uint64
	InputTokensTotal     float64
	OutputTokensTotal    float64
	// DraftTokensTotal is exported only once HasDraftTokens is set: LM Studio
	// reports acceptedDraftTokensCount only with a draft model loaded, and a
	// constant 0 would read as "speculative decoding accepts nothing".
	DraftTokensTotal   float64
	HasDraftTokens     bool
	TPS                *histogram
	TTFT               *histogram
	Generation         *histogram
	PromptTokens       *histogram
	ContextUtilization *histogram
}

// knownStopReasons are exported at 0 for every model with inference series.
// Prometheus only sees an increase between two samples, so a series that is
// created already at 1 loses its first count from rate() and increase(): on
// a low-traffic local LLM that hid 5 of 7 requests. A stop reason missing
// from this list still works; only its first occurrence goes uncounted.
var knownStopReasons = []string{"eosFound", "maxPredictedTokensReached", "toolCalls", "userStopped"}

func newInferenceState() *InferenceState {
	state := &InferenceState{
		RequestsByStopReason: make(map[string]uint64, len(knownStopReasons)),
		TPS:                  newHistogram(tpsBuckets),
		TTFT:                 newHistogram(ttftBuckets),
		Generation:           newHistogram(generationBuckets),
		PromptTokens:         newHistogram(promptTokenBuckets),
		ContextUtilization:   newHistogram(contextRatioBuckets),
	}
	for _, reason := range knownStopReasons {
		state.RequestsByStopReason[reason] = 0
	}
	return state
}

type Store struct {
	mu sync.RWMutex

	Version   string
	Commit    string
	BuildDate string

	DaemonUp         bool
	DaemonPID        int
	PollSuccess      bool
	LastPollUnix     float64
	LogStreamEnabled bool
	LogStreamUp      bool
	LogEventsTotal   uint64
	LogParseErrors   map[string]uint64
	Models           map[ModelKey]ModelState
	Inference        map[string]*InferenceState
}

func NewStore(version, commit, buildDate string) *Store {
	return &Store{
		Version:        version,
		Commit:         commit,
		BuildDate:      buildDate,
		LogParseErrors: make(map[string]uint64),
		Models:         make(map[ModelKey]ModelState),
		Inference:      make(map[string]*InferenceState),
	}
}

// SetPoll replaces the loaded-model set. Models missing from the new set
// (unloaded) disappear from /metrics rather than keeping their last values.
func (s *Store) SetPoll(status lms.DaemonStatus, models []lms.Model, success bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.DaemonUp = status.Running
	s.DaemonPID = status.PID
	s.PollSuccess = success
	s.LastPollUnix = float64(time.Now().Unix())

	if !success {
		return
	}
	newModels := make(map[ModelKey]ModelState, len(models))
	for _, m := range models {
		// When collection is enabled, create the inference series at 0 as
		// soon as a local LLM loads, so Prometheus scrapes them at 0 before
		// its first prediction (see knownStopReasons). Only local LLMs: the
		// log stream reports this machine's predictions, so an embedding or
		// LM Link model would get series that never move.
		if s.LogStreamEnabled && strings.EqualFold(m.Type, "llm") && !m.Remote {
			s.inferenceFor(m.Identifier)
		}
		newModels[ModelKey{Identifier: m.Identifier, Remote: m.Remote}] = ModelState{
			Identifier:    m.Identifier,
			Type:          m.Type,
			Remote:        m.Remote,
			Generating:    m.Generating,
			QueueDepth:    m.QueueDepth,
			ContextLength: m.ContextLength,
			Parallel:      m.Parallel,
			SizeBytes:     m.SizeBytes,
		}
	}
	s.Models = newModels
}

func (s *Store) SetDaemonOnly(status lms.DaemonStatus, success bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.DaemonUp = status.Running
	s.DaemonPID = status.PID
	s.PollSuccess = success
	s.LastPollUnix = float64(time.Now().Unix())
	if success && !status.Running {
		s.Models = make(map[ModelKey]ModelState)
	}
}

func (s *Store) SetLogStreamEnabled(enabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LogStreamEnabled = enabled
}

func (s *Store) SetLogStreamUp(up bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LogStreamUp = up
}

func (s *Store) IncLogEvent() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LogEventsTotal++
}

// IncLogParseError counts one unusable line. reason is one of the
// lms.ParseError* constants, a fixed set, so it is safe as a label.
func (s *Store) IncLogParseError(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LogParseErrors[reason]++
}

func (s *Store) ObservePrediction(stats lms.PredictionStats) {
	s.mu.Lock()
	defer s.mu.Unlock()

	state := s.inferenceFor(stats.Model)
	state.RequestsByStopReason[stats.StopReason]++
	if stats.HasInputTokens {
		state.InputTokensTotal += stats.InputTokens
		state.PromptTokens.Observe(stats.InputTokens)
		contextTokens := stats.InputTokens
		if stats.HasOutputTokens {
			contextTokens += stats.OutputTokens
		}
		// Approximates KV-cache pressure only: the window is shared by up to
		// `parallel` concurrent requests, and this sees one at a time.
		if ctxLen := s.localContextLength(stats.Model); ctxLen > 0 {
			state.ContextUtilization.Observe(contextTokens / ctxLen)
		}
	}
	if stats.HasOutputTokens {
		state.OutputTokensTotal += stats.OutputTokens
	}
	if stats.HasDraftTokens {
		state.DraftTokensTotal += stats.AcceptedDraftTokens
		state.HasDraftTokens = true
	}
	if stats.HasTokensPerSecond {
		state.TPS.Observe(stats.TokensPerSecond)
	}
	if stats.HasTTFT {
		state.TTFT.Observe(stats.TimeToFirstToken)
	}
	if stats.HasGenerationTime {
		state.Generation.Observe(stats.GenerationTime)
	}
}

// inferenceFor returns the model's inference state, creating it if needed.
// It never replaces existing state: counters must survive unload and reload.
// The caller holds s.mu.
func (s *Store) inferenceFor(model string) *InferenceState {
	state := s.Inference[model]
	if state == nil {
		state = newInferenceState()
		s.Inference[model] = state
	}
	return state
}

// localContextLength prefers the local model: the log stream reports
// predictions run by this machine's LM Studio.
func (s *Store) localContextLength(identifier string) float64 {
	if m, ok := s.Models[ModelKey{Identifier: identifier}]; ok {
		return m.ContextLength
	}
	return s.Models[ModelKey{Identifier: identifier, Remote: true}].ContextLength
}

func (s *Store) Ready() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.PollSuccess && s.DaemonUp
}

type Snapshot struct {
	Version, Commit, BuildDate string
	DaemonUp                   bool
	DaemonPID                  int
	PollSuccess                bool
	LastPollUnix               float64
	LogStreamEnabled           bool
	LogStreamUp                bool
	LogEventsTotal             uint64
	LogParseErrors             map[string]uint64
	Models                     []ModelState
	Inference                  map[string]InferenceSnapshot
}

type HistogramSnapshot struct {
	Buckets []float64
	Counts  []uint64
	Count   uint64
	Sum     float64
}

type InferenceSnapshot struct {
	RequestsByStopReason                                    map[string]uint64
	InputTokensTotal                                        float64
	OutputTokensTotal                                       float64
	DraftTokensTotal                                        float64
	HasDraftTokens                                          bool
	TPS, TTFT, Generation, PromptTokens, ContextUtilization HistogramSnapshot
}

func (s *Store) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()

	snap := Snapshot{
		Version:          s.Version,
		Commit:           s.Commit,
		BuildDate:        s.BuildDate,
		DaemonUp:         s.DaemonUp,
		DaemonPID:        s.DaemonPID,
		PollSuccess:      s.PollSuccess,
		LastPollUnix:     s.LastPollUnix,
		LogStreamEnabled: s.LogStreamEnabled,
		LogStreamUp:      s.LogStreamUp,
		LogEventsTotal:   s.LogEventsTotal,
		LogParseErrors:   copyCounts(s.LogParseErrors),
		Inference:        make(map[string]InferenceSnapshot, len(s.Inference)),
	}
	for _, model := range s.Models {
		snap.Models = append(snap.Models, model)
	}
	sort.Slice(snap.Models, func(i, j int) bool {
		a, b := snap.Models[i], snap.Models[j]
		if a.Identifier != b.Identifier {
			return a.Identifier < b.Identifier
		}
		return !a.Remote && b.Remote
	})
	for model, inf := range s.Inference {
		snap.Inference[model] = InferenceSnapshot{
			RequestsByStopReason: copyCounts(inf.RequestsByStopReason),
			InputTokensTotal:     inf.InputTokensTotal,
			OutputTokensTotal:    inf.OutputTokensTotal,
			DraftTokensTotal:     inf.DraftTokensTotal,
			HasDraftTokens:       inf.HasDraftTokens,
			TPS:                  snapshotHistogram(inf.TPS),
			TTFT:                 snapshotHistogram(inf.TTFT),
			Generation:           snapshotHistogram(inf.Generation),
			PromptTokens:         snapshotHistogram(inf.PromptTokens),
			ContextUtilization:   snapshotHistogram(inf.ContextUtilization),
		}
	}
	return snap
}

func copyCounts(m map[string]uint64) map[string]uint64 {
	out := make(map[string]uint64, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func snapshotHistogram(h *histogram) HistogramSnapshot {
	if h == nil {
		return HistogramSnapshot{}
	}
	return HistogramSnapshot{
		Buckets: append([]float64(nil), h.buckets...),
		Counts:  append([]uint64(nil), h.counts...),
		Count:   h.count,
		Sum:     h.sum,
	}
}
