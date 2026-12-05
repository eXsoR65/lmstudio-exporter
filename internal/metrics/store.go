package metrics

import (
	"sort"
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

type InferenceState struct {
	// RequestsByStopReason counts completed predictions by sanitized
	// stopReason (see lms.PredictionStats.StopReason).
	RequestsByStopReason map[string]uint64
	InputTokensTotal     float64
	OutputTokensTotal    float64
	// DraftTokensTotal is exported only once HasDraftTokens is set: LM Studio
	// reports acceptedDraftTokensCount only with a draft model loaded, and a
	// constant 0 would read as "speculative decoding accepts nothing".
	DraftTokensTotal            float64
	HasDraftTokens              bool
	LastInputTokens             float64
	HasLastInputTokens          bool
	LastOutputTokens            float64
	HasLastOutputTokens         bool
	LastContextTokens           float64
	HasLastContextTokens        bool
	LastContextUtilizationRatio float64
	HasLastContextUtilization   bool
	LastTokensPerSecond         float64
	HasLastTPS                  bool
	TPS                         *histogram
	TTFT                        *histogram
	Generation                  *histogram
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

	state := s.Inference[stats.Model]
	if state == nil {
		state = &InferenceState{
			RequestsByStopReason: make(map[string]uint64),
			TPS:                  newHistogram(tpsBuckets),
			TTFT:                 newHistogram(ttftBuckets),
			Generation:           newHistogram(generationBuckets),
		}
		s.Inference[stats.Model] = state
	}
	state.RequestsByStopReason[stats.StopReason]++
	if stats.HasInputTokens {
		state.InputTokensTotal += stats.InputTokens
		state.LastInputTokens = stats.InputTokens
		state.HasLastInputTokens = true

		contextTokens := stats.InputTokens
		if stats.HasOutputTokens {
			contextTokens += stats.OutputTokens
		}
		if ctxLen := s.localContextLength(stats.Model); ctxLen > 0 {
			state.LastContextTokens = contextTokens
			state.HasLastContextTokens = true
			state.LastContextUtilizationRatio = contextTokens / ctxLen
			state.HasLastContextUtilization = true
		}
	}
	if stats.HasOutputTokens {
		state.OutputTokensTotal += stats.OutputTokens
		state.LastOutputTokens = stats.OutputTokens
		state.HasLastOutputTokens = true
	}
	if stats.HasDraftTokens {
		state.DraftTokensTotal += stats.AcceptedDraftTokens
		state.HasDraftTokens = true
	}
	if stats.HasTokensPerSecond {
		state.LastTokensPerSecond = stats.TokensPerSecond
		state.HasLastTPS = true
		state.TPS.Observe(stats.TokensPerSecond)
	}
	if stats.HasTTFT {
		state.TTFT.Observe(stats.TimeToFirstToken)
	}
	if stats.HasGenerationTime {
		state.Generation.Observe(stats.GenerationTime)
	}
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
	RequestsByStopReason        map[string]uint64
	InputTokensTotal            float64
	OutputTokensTotal           float64
	DraftTokensTotal            float64
	HasDraftTokens              bool
	LastInputTokens             float64
	HasLastInputTokens          bool
	LastOutputTokens            float64
	HasLastOutputTokens         bool
	LastContextTokens           float64
	HasLastContextTokens        bool
	LastContextUtilizationRatio float64
	HasLastContextUtilization   bool
	LastTokensPerSecond         float64
	HasLastTPS                  bool
	TPS, TTFT, Generation       HistogramSnapshot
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
			RequestsByStopReason:        copyCounts(inf.RequestsByStopReason),
			InputTokensTotal:            inf.InputTokensTotal,
			OutputTokensTotal:           inf.OutputTokensTotal,
			DraftTokensTotal:            inf.DraftTokensTotal,
			HasDraftTokens:              inf.HasDraftTokens,
			LastInputTokens:             inf.LastInputTokens,
			HasLastInputTokens:          inf.HasLastInputTokens,
			LastOutputTokens:            inf.LastOutputTokens,
			HasLastOutputTokens:         inf.HasLastOutputTokens,
			LastContextTokens:           inf.LastContextTokens,
			HasLastContextTokens:        inf.HasLastContextTokens,
			LastContextUtilizationRatio: inf.LastContextUtilizationRatio,
			HasLastContextUtilization:   inf.HasLastContextUtilization,
			LastTokensPerSecond:         inf.LastTokensPerSecond,
			HasLastTPS:                  inf.HasLastTPS,
			TPS:                         snapshotHistogram(inf.TPS),
			TTFT:                        snapshotHistogram(inf.TTFT),
			Generation:                  snapshotHistogram(inf.Generation),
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
