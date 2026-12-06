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

// The first element is the `lms ps --json` element captured on LM Studio
// 0.4.x (2026-12-05). The other two are built from that shape: a second
// local instance of the same model, and an LM Link model (hex
// deviceIdentifier, "<device>:<path>" indexedModelIdentifier).
const realPS = `[
 {"type":"llm","modelKey":"qwen/qwen4-35b-a3b","identifier":"qwen/qwen4-35b-a3b","format":"gguf","engine":"llama.cpp","architecture":"qwen4exp","quantization":{"name":"Q4_K_M","bits":4},"sizeBytes":36981193077,"deviceIdentifier":null,"maxContextLength":1048576,"contextLength":40960,"status":"generating","queued":0,"parallel":4,"ttlMs":null,"lastUsedTime":null},
 {"type":"llm","modelKey":"qwen/qwen4-35b-a3b","identifier":"qwen/qwen4-35b-a3b:2","format":"gguf","engine":"llama.cpp","architecture":"qwen4exp","quantization":{"name":"Q4_K_M","bits":4},"sizeBytes":36981193077,"deviceIdentifier":null,"maxContextLength":1048576,"contextLength":8192,"status":"idle","queued":2,"parallel":1,"ttlMs":null,"lastUsedTime":null},
 {"type":"llm","modelKey":"google/gemma-5-12b","identifier":"google/gemma-5-12b","indexedModelIdentifier":"a1b2c3d4:google/gemma-5-12b","format":"gguf","engine":"llama.cpp","architecture":"gemma5","quantization":{"name":"Q8_0","bits":8},"sizeBytes":13000000000,"deviceIdentifier":"a1b2c3d4e5f6","maxContextLength":131072,"contextLength":16384,"status":"idle","queued":0,"parallel":4,"ttlMs":null,"lastUsedTime":null}
]`

func TestParseModelsRealShape(t *testing.T) {
	// Run several times: the identifier bug this guards against came from
	// map-iteration order, so a single pass could pass by luck.
	for i := 0; i < 50; i++ {
		models, err := ParseModels([]byte(realPS))
		if err != nil {
			t.Fatal(err)
		}
		if len(models) != 3 {
			t.Fatalf("got %d models", len(models))
		}
		want := []Model{
			{Identifier: "qwen/qwen4-35b-a3b", Type: "llm", Architecture: "qwen4exp", Generating: true, QueueDepth: 0, ContextLength: 40960, Parallel: 4, SizeBytes: 36981193077},
			{Identifier: "qwen/qwen4-35b-a3b:2", Type: "llm", Architecture: "qwen4exp", Generating: false, QueueDepth: 2, ContextLength: 8192, Parallel: 1, SizeBytes: 36981193077},
			{Identifier: "google/gemma-5-12b", Type: "llm", Architecture: "gemma5", ContextLength: 16384, Parallel: 4, SizeBytes: 13000000000, Remote: true},
		}
		for j := range want {
			if models[j] != want[j] {
				t.Fatalf("model %d:\n got %+v\nwant %+v", j, models[j], want[j])
			}
		}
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
