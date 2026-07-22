package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	want := State{Jobs: map[string]JobState{"job": {LastRun: "2026-07-22T10:00:00-07:00", LastStatus: "ok", LastExit: 0, LastGuardSkip: "2026-07-21T10:00:00-07:00"}}}
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Jobs["job"] != want.Jobs["job"] {
		t.Fatalf("got %+v, want %+v", got, want)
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
