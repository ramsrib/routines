package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrune(t *testing.T) {
	tests := []struct {
		name  string
		files int
		keep  int
		want  int
	}{
		{"fewer than keep", 1, 10, 1}, // regression: panicked with names[keep:]
		{"exactly keep", 3, 3, 3},
		{"more than keep", 5, 2, 2},
		{"empty dir", 0, 10, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for i := 0; i < tt.files; i++ {
				name := filepath.Join(dir, "2026-01-0"+string(rune('1'+i))+".log")
				if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			prune(dir, tt.keep, false)
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != tt.want {
				t.Fatalf("got %d entries, want %d", len(entries), tt.want)
			}
		})
	}
}

func TestPruneKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"2026-01-01.log", "2026-01-02.log", "2026-01-03.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prune(dir, 1, false)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "2026-01-03.log" {
		t.Fatalf("expected only newest kept, got %v", entries)
	}
}
