package lms

type DaemonStatus struct {
	Running bool
	PID     int
}

type Model struct {
	Identifier    string
	Type          string
	Generating    bool
	QueueDepth    float64
	ContextLength float64
	Parallel      float64
	SizeBytes     float64
	Architecture  string
	// Remote is true for models served by another machine through LM Link.
	// lms ps lists them alongside local models; they carry a non-null
	// deviceIdentifier.
	Remote bool
}

// PredictionStats holds the numeric fields of one completed prediction. It
// deliberately has no field for prompt or reply text.
type PredictionStats struct {
	Model string
	// StopReason is LM Studio's stopReason, reduced to a label-safe token by
	// sanitizeStopReason ("unknown" when absent, "other" when unusable).
	StopReason          string
	InputTokens         float64
	OutputTokens        float64
	AcceptedDraftTokens float64
	TokensPerSecond     float64
	TimeToFirstToken    float64
	GenerationTime      float64
	HasInputTokens      bool
	HasOutputTokens     bool
	HasDraftTokens      bool
	HasTokensPerSecond  bool
	HasTTFT             bool
	HasGenerationTime   bool
}
