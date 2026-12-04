package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ramsrib/routines/internal/manifest"
)

func TestTimeoutGrace(t *testing.T) {
	tests := []struct {
		name, script string
		wantLog      []string
		wantKill     bool
	}{
		{
			name: "traps run and exit within grace",
			script: `trap 'echo term-trap; exit 0' TERM
trap 'echo exit-trap' EXIT
while :; do sleep 1; done
`,
			wantLog: []string{"term-trap", "exit-trap"},
		},
		{
			name: "entrypoint ignores term",
			script: `trap '' TERM
echo ignoring-term
while :; do sleep 1; done
`,
			wantLog:  []string{"ignoring-term"},
			wantKill: true,
		},
		{
			name: "child ignores term after entrypoint exits",
			script: `trap 'echo parent-exited; exit 0' TERM
(trap '' TERM; echo child-ready; while :; do sleep 1; done) &
wait
`,
			wantLog:  []string{"child-ready", "parent-exited"},
			wantKill: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			entry := filepath.Join(dir, "job")
			if err := os.WriteFile(entry, []byte("#!/bin/sh\n"+tt.script), 0700); err != nil {
				t.Fatal(err)
			}
			job := manifest.Job{
				Name: "job", Entrypoint: entry, CWD: dir,
				Timeout: 300 * time.Millisecond, Grace: 150 * time.Millisecond,
			}
			started := time.Now()
			result, err := Run(job, "manual", dir, dir, started)
			if err != nil || result.Status != "timeout" || result.ExitCode != 124 {
				t.Fatalf("Run()=(%+v, %v), want timeout and exit 124", result, err)
			}
			b, err := os.ReadFile(filepath.Join(dir, "logs", job.Name, started.Format("2006-01-02T15-04-05")+".log"))
			if err != nil {
				t.Fatal(err)
			}
			log := string(b)
			term, kill := strings.Index(log, "sent SIGTERM"), strings.Index(log, "sent SIGKILL")
			if term < 0 || (kill >= 0) != tt.wantKill || (tt.wantKill && kill < term) {
				t.Fatalf("unexpected signals in log:\n%s", log)
			}
			for _, msg := range tt.wantLog {
				if !strings.Contains(log, msg) {
					t.Errorf("log missing %q:\n%s", msg, log)
				}
			}
			if tt.wantKill && result.Completed.Sub(started) < job.Timeout+job.Grace {
				t.Errorf("killed process group before grace elapsed: %v", result.Completed.Sub(started))
			}
		})
	}
}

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
