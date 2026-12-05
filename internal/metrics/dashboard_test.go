package metrics

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/eXsoR65/lmstudio-exporter/internal/lms"
)

// The example Grafana dashboard queries metrics by name. A renamed or
// removed metric leaves its panels silently empty instead of failing
// anything, so every lmstudio_* name in the dashboard must be one the
// exporter actually emits.
func TestDashboardReferencesOnlyExportedMetrics(t *testing.T) {
	raw, err := os.ReadFile("../../examples/grafana-dashboard.json")
	if err != nil {
		t.Fatal(err)
	}
	referenced := map[string]bool{}
	for _, name := range regexp.MustCompile(`lmstudio_[a-z_]+`).FindAllString(string(raw), -1) {
		referenced[name] = true
	}
	// Guards the regexp itself: matching nothing would pass vacuously.
	if len(referenced) < 10 {
		t.Fatalf("found only %d metric names in the dashboard; pattern broken?", len(referenced))
	}

	exported := exportedSampleNames(fullyPopulatedStore())
	var missing []string
	for name := range referenced {
		if !exported[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("dashboard references metrics the exporter does not emit: %v", missing)
	}
}

// fullyPopulatedStore sets every optional field so conditionally emitted
// series (draft tokens, parallelism, size, histograms) are present.
func fullyPopulatedStore() *Store {
	store := NewStore("0.1.0", "abc123", "2026-12-05T00:00:00Z")
	store.SetLogStreamEnabled(true)
	store.SetPoll(lms.DaemonStatus{Running: true, PID: 42}, []lms.Model{{
		Identifier: "qwen/test", Type: "llm", Generating: true, QueueDepth: 1,
		ContextLength: 40960, Parallel: 4, SizeBytes: 1 << 30,
	}}, true)
	stats := realStats
	stats.AcceptedDraftTokens, stats.HasDraftTokens = 40, true
	store.ObservePrediction(stats)
	return store
}

func exportedSampleNames(s *Store) map[string]bool {
	names := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(render(s)), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		name := line[:strings.LastIndex(line, " ")]
		if i := strings.IndexByte(name, '{'); i >= 0 {
			name = name[:i]
		}
		names[name] = true
	}
	return names
}
