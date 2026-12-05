package lms

import "testing"

func TestParseDaemonStatus(t *testing.T) {
	got, err := ParseDaemonStatus([]byte(`{"status":"running","pid":12345,"isDaemon":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Running || got.PID != 12345 {
		t.Fatalf("unexpected status: %+v", got)
	}
}

func TestParseModelsArray(t *testing.T) {
	input := `[
		{"identifier":"qwen/qwen3.5-4b","type":"LLM","isGenerating":true,"queuedPredictionCount":2,"contextLength":61952,"parallel":4,"size":"3.06 GB"},
		{"identifier":"text-embedding-model","type":"embedding","isGenerating":false,"queuedPredictionCount":0}
	]`
	models, err := ParseModels([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("got %d models", len(models))
	}
	m := models[0]
	if m.Identifier != "qwen/qwen3.5-4b" || !m.Generating || m.QueueDepth != 2 || m.ContextLength != 61952 || m.Parallel != 4 {
		t.Fatalf("unexpected model: %+v", m)
	}
	if m.SizeBytes < 3.05e9 || m.SizeBytes > 3.07e9 {
		t.Fatalf("unexpected size: %f", m.SizeBytes)
	}
}

func TestParseModelsWrappedSnakeCase(t *testing.T) {
	input := `{"loaded_models":[{"model_identifier":"test/model","model_type":"llm","is_generating":false,"queued_prediction_count":3,"context_length_tokens":8192}]}`
	models, err := ParseModels([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].Identifier != "test/model" || models[0].QueueDepth != 3 {
		t.Fatalf("unexpected models: %+v", models)
	}
}

func TestParseModelsObjectKeyedByIdentifier(t *testing.T) {
	input := `{"models":{"qwen/keyed-model":{"type":"LLM","status":"generating","queuedPredictionRequests":1,"loadConfig":{"contextLength":32768,"maxConcurrentPredictions":2}}}}`
	models, err := ParseModels([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 {
		t.Fatalf("got %d models", len(models))
	}
	m := models[0]
	if m.Identifier != "qwen/keyed-model" || !m.Generating || m.QueueDepth != 1 || m.ContextLength != 32768 || m.Parallel != 2 {
		t.Fatalf("unexpected model: %+v", m)
	}
}

// The identifier field must win over modelKey, otherwise a second instance
// ("x:2") collapses into the first and its series flips between polls.
func TestParseModelsPrefersIdentifierOverModelKey(t *testing.T) {
	input := `[{"modelKey":"a/model","identifier":"a/model:2","type":"llm"}]`
	for i := 0; i < 50; i++ {
		models, err := ParseModels([]byte(input))
		if err != nil {
			t.Fatal(err)
		}
		if models[0].Identifier != "a/model:2" {
			t.Fatalf("identifier = %q, want a/model:2", models[0].Identifier)
		}
	}
}
