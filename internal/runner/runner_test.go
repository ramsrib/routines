package runner

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			entry := filepath.Join(dir, "job")
			if err := os.WriteFile(entry, []byte("#!/bin/sh\n"+tt.script), 0700); err != nil {
				t.Fatal(err)
			}
			job := manifest.Job{
				Name: "job", Entrypoint: entry, CWD: dir,
				Timeout: time.Second, // enough for a busy machine to set the traps
				Grace:   500 * time.Millisecond,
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
			elapsed := result.Completed.Sub(started)
			if (elapsed >= job.Timeout+job.Grace) != tt.wantKill {
				t.Errorf("completed in %v with timeout %v and grace %v, want SIGKILL=%v", elapsed, job.Timeout, job.Grace, tt.wantKill)
			}
		})
	}
}

func TestTerminateGroupWithChild(t *testing.T) {
	for _, tt := range []struct {
		name, trap string
		wantKill   bool
	}{
		{"child finishes cleanup after entrypoint exits", "trap 'sleep 0.1; exit 0' TERM", false},
		{"child ignores term after entrypoint exits", "trap '' TERM", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			leader, leaderDone := startGroupMember(t, "trap 'exit 0' TERM", 0)
			// The test owns and reaps the child so these assertions work
			// even when the system's init does not reap orphaned zombies.
			child, childDone := startGroupMember(t, tt.trap, leader.Pid)
			const grace = 600 * time.Millisecond
			var log bytes.Buffer
			started := time.Now()
			terminateGroup(leader.Pid, t.TempDir(), grace, leaderDone, &log)
			elapsed := time.Since(started)
			if (elapsed >= grace) != tt.wantKill {
				t.Errorf("elapsed %v with grace %v, want SIGKILL=%v", elapsed, grace, tt.wantKill)
			}
			if !strings.Contains(log.String(), "sent SIGTERM") ||
				strings.Contains(log.String(), "sent SIGKILL") != tt.wantKill {
				t.Errorf("unexpected signals in log:\n%s", &log)
			}
			select {
			case err := <-childDone:
				var exit *exec.ExitError
				if tt.wantKill {
					if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
						t.Errorf("child exited with %v, want SIGKILL", err)
					}
				} else if err != nil {
					t.Errorf("child cleanup exited with %v", err)
				}
				if err := syscall.Kill(child.Pid, 0); err != syscall.ESRCH {
					t.Errorf("reaped child PID %d still exists or could not be checked: %v", child.Pid, err)
				}
			case <-time.After(time.Second):
				t.Error("child survived timeout handling")
			}
		})
	}
}

func startGroupMember(t *testing.T, trap string, pgid int) (*os.Process, <-chan error) {
	t.Helper()
	cmd := exec.Command("sh", "-c", trap+"\nprintf 'ready\\n'\nread -r unused")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stdin.Close() })
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	ready, err := bufio.NewReader(stdout).ReadString('\n')
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if err != nil || ready != "ready\n" {
		t.Fatalf("group member did not start: %q, %v", ready, err)
	}
	return cmd.Process, done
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
				name := filepath.Join(dir, "2026-01-0"+string(rune('1'+i))+"T10-00-00.log")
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
	for _, name := range []string{"2026-01-01T10-00-00.log", "2026-01-02T10-00-00.log", "2026-01-03T10-00-00.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prune(dir, 1, false)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "2026-01-03T10-00-00.log" {
		t.Fatalf("expected only newest kept, got %v", entries)
	}
}

func TestGuardDoesNotWaitForBackgroundChildren(t *testing.T) {
	t.Parallel()
	started := time.Now()
	pass, err := Guard(manifest.Job{Guard: "sleep 3 & exit 0", CWD: t.TempDir(), Timeout: 10 * time.Second, Grace: time.Second}, t.TempDir())
	if !pass || err != nil || time.Since(started) > 2*time.Second {
		t.Errorf("Guard()=(%v, %v) after %v, want an immediate pass", pass, err, time.Since(started))
	}
}

func TestPruneLeavesTheJobsOwnFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := []string{"2026-01-01T10-00-00.log", "2026-01-01T11-00-00.000000001.log", "report-1.txt", "2026-01-01-report.log", "2026-01-01.log"}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	prune(dir, 2, false)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(files) {
		t.Fatalf("two run logs are within the limit and the rest belongs to the job, got %v", entries)
	}
}

// Going west, a new run's local time is earlier than that of the runs before it.
func TestPruneKeepsTheLatestRunWhenLocalTimeGoesBack(t *testing.T) {
	t.Parallel()
	for _, dirs := range []bool{false, true} {
		dir := t.TempDir()
		written := time.Now().Add(-time.Hour)
		names := []string{"2026-01-01T17-00-00.log", "2026-01-01T17-15-00.log", "2026-01-01T14-30-00.log"}
		for i, name := range names {
			path := filepath.Join(dir, name)
			var err error
			if dirs {
				err = os.Mkdir(path, 0700)
			} else {
				err = os.WriteFile(path, nil, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			at := written.Add(time.Duration(i) * 15 * time.Minute)
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
		}
		prune(dir, 2, dirs)
		for i, name := range names {
			if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != (i > 0) {
				t.Errorf("dirs=%v: %s kept=%v, want only the oldest run removed", dirs, name, err == nil)
			}
		}
	}
}
