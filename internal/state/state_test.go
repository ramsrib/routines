package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	for _, tt := range []struct {
		name  string
		count int
	}{
		{"without retries", 0},
		{"with retries", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "nested", "state.json")
			want := JobState{
				LastRun: "2026-07-22T10:00:00.123-07:00", LastStatus: "fail", LastExit: 1,
				LastGuardSkip: "2026-07-21T10:00:00-07:00", RetryCount: tt.count,
			}
			if tt.count > 0 {
				want.LastBlocked = "2026-07-22T11:00:00-07:00"
			}
			if err := Save(path, State{Jobs: map[string]JobState{"job": want}}); err != nil {
				t.Fatal(err)
			}
			got, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if got.Jobs["job"] != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var raw map[string]map[string]map[string]json.RawMessage
			if err := json.Unmarshal(b, &raw); err != nil {
				t.Fatal(err)
			}
			job := raw["jobs"]["job"]
			keys := []string{"last_run", "last_status", "last_exit", "last_guard_skip"}
			if tt.count > 0 {
				keys = append(keys, "retry_count", "last_blocked")
			}
			if len(raw) != 1 || len(raw["jobs"]) != 1 || len(job) != len(keys) {
				t.Fatalf("unexpected state fields: %s", b)
			}
			for _, key := range keys {
				if _, ok := job[key]; !ok {
					t.Errorf("missing key %q in %s", key, b)
				}
			}
		})
	}
}

func TestLoadLegacyState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	b := []byte(`{"jobs":{"job":{"last_run":"2026-07-22T10:00:00-07:00","last_status":"guard-skip","last_exit":124}}}`)
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	st, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := st.Jobs["job"]
	if got.LastRun != "2026-07-22T10:00:00-07:00" || got.RetryCount != 0 || !got.LastRunFailed() {
		t.Fatalf("unexpected legacy state: %+v", got)
	}
}

func TestCorruptFileReturnsEmptyStateAndWarningError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err == nil {
		t.Fatal("expected warning error")
	}
	if len(got.Jobs) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestMissingFileIsEmpty(t *testing.T) {
	got, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil || len(got.Jobs) != 0 {
		t.Fatalf("state=%+v error=%v", got, err)
	}
}
