package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ramsrib/routines/internal/manifest"
	"github.com/ramsrib/routines/internal/runner"
	"github.com/ramsrib/routines/internal/schedule"
	"github.com/ramsrib/routines/internal/state"
)

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestTickRechecksAfterGuard(t *testing.T) {
	for _, tt := range []struct {
		name, spec, window string
		retries            int
		wantRun            bool
	}{
		{"retry crosses regular boundary", "every:1h", "", 1, true},
		{"window closes during retry guard", "every:1h", "10:00-11:00", 1, false},
		{"window closes during zero-retry guard", "every:30m", "10:00-11:00", 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_STATE_HOME", dir)
			statePath := filepath.Join(dir, "routines", "state.json")
			path := filepath.Join(dir, "jobs.toml")
			writeTestFile(t, path, fmt.Sprintf(`[jobs.example]
schedule = %q
entrypoint = "job"
guard = "touch guard-finished"
retries = %d
retry_after = "30m"
window = %q
`, tt.spec, tt.retries, tt.window))
			writeTestFile(t, filepath.Join(dir, "job"), "#!/bin/sh\nexit 1\n")
			last := time.Date(2026, time.July, 20, 10, 0, 0, 0, time.UTC)
			initial := state.JobState{LastRun: last.Format(time.RFC3339), LastStatus: "fail", LastExit: 1}
			if err := state.Save(statePath, state.State{Jobs: map[string]state.JobState{"example": initial}}); err != nil {
				t.Fatal(err)
			}
			clock := func() time.Time {
				if _, err := os.Stat(filepath.Join(dir, "guard-finished")); err == nil {
					return last.Add(65 * time.Minute)
				}
				return last.Add(45 * time.Minute)
			}
			if code := tick(path, dir, nil, clock); code != 0 {
				t.Fatalf("tick exited %d", code)
			}
			st, err := state.Load(statePath)
			if err != nil {
				t.Fatal(err)
			}
			got := st.Jobs["example"]
			if tt.wantRun {
				if got.LastRun == initial.LastRun || got.LastStatus != "fail" || got.RetryCount != 0 {
					t.Errorf("expected a failed regular attempt with a fresh budget, got %+v", got)
				}
			} else if got != initial {
				t.Errorf("state changed after the window closed: %+v", got)
			}
		})
	}
}

func TestTickJobCanRunAnotherJob(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "routines")
	if output, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build routines: %v\n%s", err, output)
	}
	stateBase := filepath.Join(dir, "state")
	t.Setenv("XDG_STATE_HOME", stateBase)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("ROUTINES_TEST_BIN", bin)
	path := filepath.Join(dir, "jobs.toml")
	writeTestFile(t, path, `[jobs.a_parent]
schedule = "daily"
entrypoint = "parent"
timeout = "5s"

[jobs.child]
schedule = "daily"
entrypoint = "child"
`)
	writeTestFile(t, filepath.Join(dir, "parent"), "#!/bin/sh\nexec \"$ROUTINES_TEST_BIN\" --manifest jobs.toml run child\n")
	writeTestFile(t, filepath.Join(dir, "child"), "#!/bin/sh\nprintf '%s\\n' \"$ROUTINE_TRIGGER\" >> child_runs\n")

	output, err := exec.Command(bin, "--manifest", path, "tick", "--trigger", "launchd").CombinedOutput()
	if err != nil {
		t.Fatalf("tick: %v\n%s", err, output)
	}
	st, err := state.Load(filepath.Join(stateBase, "routines", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Jobs["a_parent"].LastStatus != "ok" || st.Jobs["child"].LastStatus != "ok" {
		t.Errorf("both parent and nested child should succeed, got %+v\n%s", st, output)
	}
	runs, err := os.ReadFile(filepath.Join(dir, "child_runs"))
	if err != nil || string(runs) != "manual\n" {
		t.Errorf("child should run once from its parent, got %q (%v)", runs, err)
	}
}

func TestStateWritersAcrossManifests(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	statePath := filepath.Join(dir, "routines", "state.json")
	retryPath := filepath.Join(dir, "retry.toml")
	manualPath := filepath.Join(dir, "manual.toml")
	writeTestFile(t, filepath.Join(dir, "fail"), "#!/bin/sh\nexit 1\n")
	writeTestFile(t, filepath.Join(dir, "ok"), "#!/bin/sh\nexit 0\n")
	writeTestFile(t, retryPath, `[jobs.retry]
schedule = "every:24h"
entrypoint = "fail"
retries = 1
`)
	writeTestFile(t, manualPath, `[jobs.manual]
schedule = "daily"
entrypoint = "ok"

[jobs.retry]
schedule = "daily"
entrypoint = "ok"
`)
	now := time.Now()
	initial := state.JobState{LastRun: now.Add(-2 * time.Hour).Format(time.RFC3339), LastStatus: "fail", LastExit: 1}
	if err := state.Save(statePath, state.State{Jobs: map[string]state.JobState{"retry": initial}}); err != nil {
		t.Fatal(err)
	}
	tickReady, releaseTick := make(chan struct{}), make(chan struct{})
	tickDone := make(chan int, 1)
	clockCalls := 0
	clock := func() time.Time {
		clockCalls++
		if clockCalls == 2 {
			// The tick has read the old state and holds the execution lock
			// for retry, but has yet to start the job.
			close(tickReady)
			<-releaseTick
		}
		return now
	}
	go func() { tickDone <- tick(retryPath, dir, nil, clock) }()
	select {
	case <-tickReady:
	case code := <-tickDone:
		t.Fatalf("tick exited %d before taking the lock", code)
	case <-time.After(5 * time.Second):
		t.Fatal("tick did not take the dispatcher lock")
	}
	anotherTickStarted := false
	tick(retryPath, dir, nil, func() time.Time {
		anotherTickStarted = true
		return now
	})
	sameJobCode := runOne(manualPath, dir, []string{"retry"})
	manualCode := runOne(manualPath, dir, []string{"manual"})
	close(releaseTick)
	if code := <-tickDone; code != 0 {
		t.Fatalf("tick exited %d", code)
	}
	read := func() state.State {
		t.Helper()
		st, err := state.Load(statePath)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	if anotherTickStarted {
		t.Error("a second tick started before the first tick finished")
	}
	if sameJobCode != 1 || manualCode != 0 {
		t.Errorf("manual exit codes while ticking: same job=%d, different job=%d, want 1 and 0", sameJobCode, manualCode)
	}
	if final := read(); final.Jobs["manual"].LastStatus != "ok" || final.Jobs["retry"].RetryCount != 1 {
		t.Errorf("wanted both manual and tick state, got %+v", final)
	}
}

func TestDispatchInitialStateRead(t *testing.T) {
	for _, tt := range []struct {
		name, state, events string
		args                []string
		calls, exit         int
	}{
		{"tick with unreadable state", "unreadable", "", []string{"tick"}, 2, 1},
		{"manual run with invalid state", "invalid", "", []string{"run", "a"}, 1, 1},
		{"tick with missing state", "", "guard a\nrun a\nguard b\nrun b\n", []string{"tick"}, 1, 0},
		{"manual run with missing state", "", "guard a\nrun a\n", []string{"run", "a"}, 1, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.state == "unreadable" && os.Geteuid() == 0 {
				t.Skip("root can read files without permission bits")
			}
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
			t.Setenv("XDG_STATE_HOME", dir)
			stateDir := filepath.Join(dir, "routines")
			if err := os.MkdirAll(stateDir, 0700); err != nil {
				t.Fatal(err)
			}
			statePath := filepath.Join(stateDir, "state.json")
			switch tt.state {
			case "unreadable":
				contents := `{"jobs":{"a":{"last_run":"` + time.Now().Format(time.RFC3339) + `","last_status":"ok","last_exit":0}}}`
				if err := os.WriteFile(statePath, []byte(contents), 0000); err != nil {
					t.Fatal(err)
				}
			case "invalid":
				writeTestFile(t, statePath, "invalid JSON")
			}
			path := filepath.Join(dir, "jobs.toml")
			writeTestFile(t, path, `[jobs.a]
schedule = "daily"
guard = "echo guard a >> events"
entrypoint = "job"

[jobs.b]
schedule = "daily"
guard = "echo guard b >> events"
entrypoint = "job"
`)
			writeTestFile(t, filepath.Join(dir, "job"), "#!/bin/sh\nprintf 'run %s\\n' \"$ROUTINE_NAME\" >> events\n")
			for range tt.calls {
				if code := runCLI(append([]string{"--manifest", path}, tt.args...)); code != tt.exit {
					t.Errorf("dispatch exited %d, want %d", code, tt.exit)
				}
			}
			events, err := os.ReadFile(filepath.Join(dir, "events"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if string(events) != tt.events {
				t.Errorf("dispatch performed %q, want %q", events, tt.events)
			}
		})
	}
}

func TestStateMergeReadFailure(t *testing.T) {
	for _, tt := range []struct {
		name, command string
		unreadable    bool
		guardSkip     bool
	}{
		{"manual run with unreadable state", "run", true, false},
		{"tick with invalid state", "tick", false, false},
		{"manual guard skip with invalid state", "run", false, true},
		{"tick guard skip with invalid state", "tick", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.unreadable && os.Geteuid() == 0 {
				t.Skip("root can read files without permission bits")
			}
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
			t.Setenv("XDG_STATE_HOME", dir)
			stateDir := filepath.Join(dir, "routines")
			statePath := filepath.Join(stateDir, "state.json")
			t.Setenv("ROUTINES_TEST_STATE", statePath)
			if err := os.MkdirAll(stateDir, 0700); err != nil {
				t.Fatal(err)
			}
			original := []byte(`{"jobs":{"other":{"last_run":"2026-07-20T10:00:00Z","last_status":"ok","last_exit":0}}}`)
			if err := os.WriteFile(statePath, original, 0600); err != nil {
				t.Fatal(err)
			}
			want := original
			change := "chmod 000 \"$ROUTINES_TEST_STATE\""
			if !tt.unreadable {
				want = append([]byte("invalid "), original...)
				change = "{ printf 'invalid '; cat \"$ROUTINES_TEST_STATE\"; } > changed_state\nmv changed_state \"$ROUTINES_TEST_STATE\""
			}
			path := filepath.Join(dir, "jobs.toml")
			body := "[jobs.example]\nschedule = 'daily'\nentrypoint = 'job'\n"
			script := "#!/bin/sh\nset -e\n" + change + "\n"
			if tt.guardSkip {
				body += "guard = './change_state'\n"
				writeTestFile(t, filepath.Join(dir, "change_state"), script+"exit 1\n")
				script = "#!/bin/sh\nexit 0\n"
			}
			writeTestFile(t, path, body)
			writeTestFile(t, filepath.Join(dir, "job"), script)
			args := []string{"--manifest", path, tt.command}
			if tt.command == "run" {
				args = append(args, "example")
			}
			if code := runCLI(args); code == 0 {
				t.Error("dispatch succeeded despite a read failure during state merge")
			}
			if tt.unreadable {
				info, err := os.Stat(statePath)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0 {
					t.Errorf("state file was replaced with mode %o", info.Mode().Perm())
				}
				if err := os.Chmod(statePath, 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("state changed during a failed merge: got %q, want %q", got, want)
			}
		})
	}
}

func TestRetryLifecycle(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	stateBase := filepath.Join(dir, "state")
	t.Setenv("XDG_STATE_HOME", stateBase)
	statePath := filepath.Join(stateBase, "routines", "state.json")
	path := filepath.Join(dir, "jobs.toml")
	writeTestFile(t, path, `[jobs.example]
schedule = "every:24h"
entrypoint = "job"
guard = "test -f allowed"
retries = 1
retry_after = "1h"
`)
	writeTestFile(t, filepath.Join(dir, "job"), "#!/bin/sh\ntest -f succeed\n")
	allowed := filepath.Join(dir, "allowed")
	writeTestFile(t, allowed, "")

	tickAndLoad := func() state.JobState {
		t.Helper()
		if code := runCLI([]string{"--manifest", path, "tick"}); code != 0 {
			t.Fatalf("tick exited %d", code)
		}
		st, err := state.Load(statePath)
		if err != nil {
			t.Fatal(err)
		}
		return st.Jobs["example"]
	}
	initial := tickAndLoad()
	if initial.LastStatus != "fail" || initial.RetryCount != 0 {
		t.Fatalf("unexpected initial state: %+v", initial)
	}
	if got := tickAndLoad(); got != initial {
		t.Fatalf("retry ran before its delay elapsed: %+v", got)
	}
	last, err := time.Parse(time.RFC3339, initial.LastRun)
	if err != nil {
		t.Fatal(err)
	}
	wantNext := last.Local().Add(time.Hour).Format("2006-01-02 15:04:05 MST") + " (retry)"
	for _, tt := range []struct {
		name string
		show func(string, io.Writer) int
	}{{"list", list}, {"status", status}} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if code := tt.show(path, &out); code != 0 || !strings.Contains(out.String(), wantNext) {
				t.Fatalf("exit %d, output %q, want pending retry %q", code, out.String(), wantNext)
			}
		})
	}
	age := func(js state.JobState, d time.Duration) state.JobState {
		t.Helper()
		js.LastRun = time.Now().Add(-d).Format(time.RFC3339Nano)
		if err := state.Save(statePath, state.State{Jobs: map[string]state.JobState{"example": js}}); err != nil {
			t.Fatal(err)
		}
		return js
	}
	pending := age(initial, 2*time.Hour)
	if err := os.Remove(allowed); err != nil {
		t.Fatal(err)
	}
	skipped := tickAndLoad()
	if skipped.LastStatus != "guard-skip" || skipped.LastRun != pending.LastRun ||
		skipped.LastExit != pending.LastExit || skipped.RetryCount != pending.RetryCount {
		t.Fatalf("guard skip changed the last attempt or retry budget: %+v", skipped)
	}
	writeTestFile(t, allowed, "")
	retried := tickAndLoad()
	if retried.LastStatus != "fail" || retried.RetryCount != 1 || retried.LastRun == skipped.LastRun {
		t.Fatalf("retry after guard skip did not consume one slot: %+v", retried)
	}
	exhausted := age(retried, 2*time.Hour)
	if got := tickAndLoad(); got != exhausted {
		t.Fatalf("retried after exhausting the budget: %+v", got)
	}
	age(retried, 25*time.Hour)
	if got := tickAndLoad(); got.LastStatus != "fail" || got.RetryCount != 0 {
		t.Fatalf("new period did not reset the count: %+v", got)
	}
	age(retried, 2*time.Hour)
	writeTestFile(t, filepath.Join(dir, "succeed"), "")
	if code := runCLI([]string{"--manifest", path, "run", "example"}); code != 0 {
		t.Fatalf("manual run exited %d", code)
	}
	if got := tickAndLoad(); got.LastStatus != "ok" || got.RetryCount != 0 {
		t.Fatalf("manual success did not reset the count: %+v", got)
	}
	if err := os.Remove(filepath.Join(dir, "succeed")); err != nil {
		t.Fatal(err)
	}
	beforeManual := age(initial, 30*time.Minute)
	manual := []string{"--manifest", path, "run", "example"}
	if code := runCLI(manual); code != 1 {
		t.Fatalf("failed manual run exited %d, want 1", code)
	}
	afterManual := tickAndLoad()
	if afterManual.LastStatus != "fail" || afterManual.RetryCount != 1 || afterManual.LastRun == beforeManual.LastRun {
		t.Fatalf("failed manual run did not consume a retry slot: %+v", afterManual)
	}

	pending = age(afterManual, 25*time.Hour)
	lock, acquired, err := state.TryJobLock(filepath.Dir(statePath), "example")
	if err != nil || !acquired {
		t.Fatalf("could not take job lock: acquired=%v error=%v", acquired, err)
	}
	defer lock.Close()
	busyCode := runCLI(manual)
	if got := tickAndLoad(); busyCode != 1 || got != pending {
		t.Fatalf("manual run under lock exited %d with state %+v, want exit 1 and unchanged state", busyCode, got)
	}
}

func TestRecordRunPeriodBoundary(t *testing.T) {
	last := time.Date(2026, 7, 26, 23, 30, 0, 0, time.UTC) // Sunday
	for _, tt := range []struct {
		name, spec string
		start      time.Duration
		completion time.Duration
		want       int
	}{
		{"daily before boundary", "daily", 15 * time.Minute, 25 * time.Minute, 2},
		{"daily completes in new period", "daily", 15 * time.Minute, 30 * time.Minute, 0},
		{"weekly starts in new period", "weekly:monday", 30 * time.Minute, time.Hour, 0},
		{"weekly stays in period", "weekly:saturday", 30 * time.Minute, time.Hour, 2},
		{"every starts before boundary", "every:30m", 15 * time.Minute, time.Hour, 2},
		{"every starts at boundary", "every:30m", 30 * time.Minute, time.Hour, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, err := schedule.Parse(tt.spec)
			if err != nil {
				t.Fatal(err)
			}
			j := manifest.Job{Schedule: s, Retries: 2}
			js := state.JobState{LastStatus: "fail", LastExit: 1, RetryCount: 1}
			result := runner.Result{Status: "timeout", ExitCode: 124, Completed: last.Add(tt.completion)}
			got := recordRun(j, js, result, last.Add(tt.start), &last)
			if got.RetryCount != tt.want || got.LastStatus != result.Status || got.LastExit != result.ExitCode {
				t.Fatalf("recordRun()=%+v, want timeout and retry_count=%d", got, tt.want)
			}
		})
	}
}

func TestTickBlocksJobMissingFullDiskAccess(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	statePath := filepath.Join(dir, "routines", "state.json")
	path := filepath.Join(dir, "jobs.toml")
	writeTestFile(t, path, `on_blocked = 'printf "%s|%s\n" "$ROUTINE_NAME" "$ROUTINE_MESSAGE" >> notified'
[jobs.example]
schedule = "every:15m"
entrypoint = "job"
guard = "touch guard-ran"
requires = ["keychain", "full_disk_access"]
`)
	writeTestFile(t, filepath.Join(dir, "job"), "#!/bin/sh\ntouch ran\n")
	refused := filepath.Join(dir, "refused")
	if err := os.WriteFile(refused, nil, 0); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root opens mode-0 files")
	}
	orig := runner.FullDiskAccessProbe
	t.Cleanup(func() { runner.FullDiskAccessProbe = orig })
	runner.FullDiskAccessProbe = func() string { return refused }

	now := time.Date(2026, time.December, 8, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 2; i++ {
		at := now.Add(time.Duration(i) * 15 * time.Minute)
		if code := tick(path, dir, nil, func() time.Time { return at }); code != 0 {
			t.Fatalf("tick exited %d", code)
		}
	}
	for _, f := range []string{"ran", "guard-ran"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Fatalf("blocked job left %s: neither the guard nor the job may run", f)
		}
	}
	notified, err := os.ReadFile(filepath.Join(dir, "notified"))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(notified)), "\n"); len(lines) != 1 ||
		!strings.HasPrefix(lines[0], "example|needs full_disk_access") {
		t.Fatalf("on_blocked should fire once per episode with the reason, got %q", notified)
	}
	st, err := state.Load(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Jobs["example"]; got.LastStatus != "blocked" || got.LastRun != "" || got.LastBlocked != now.Format(time.RFC3339) {
		t.Fatalf("want blocked since the first tick and never run, got %+v", got)
	}

	// Once granted, the next tick runs the job and ends the episode.
	runner.FullDiskAccessProbe = func() string { return "" }
	at := now.Add(30 * time.Minute)
	if code := tick(path, dir, nil, func() time.Time { return at }); code != 0 {
		t.Fatalf("tick exited %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err != nil {
		t.Fatal("job did not run after the grant")
	}
	st, err = state.Load(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Jobs["example"]; got.LastStatus != "ok" || got.LastBlocked != "" {
		t.Fatalf("want ok with the block cleared, got %+v", got)
	}
}

func TestTickRetriesFailedOnBlockedHook(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	path := filepath.Join(dir, "jobs.toml")
	writeTestFile(t, path, `on_blocked = 'echo attempt >> notified; exit 1'
[jobs.example]
schedule = "every:15m"
entrypoint = "job"
requires = ["full_disk_access"]
`)
	writeTestFile(t, filepath.Join(dir, "job"), "#!/bin/sh\n")
	refused := filepath.Join(dir, "refused")
	if err := os.WriteFile(refused, nil, 0); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root opens mode-0 files")
	}
	orig := runner.FullDiskAccessProbe
	t.Cleanup(func() { runner.FullDiskAccessProbe = orig })
	runner.FullDiskAccessProbe = func() string { return refused }
	now := time.Date(2026, time.December, 8, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 2; i++ {
		at := now.Add(time.Duration(i) * 15 * time.Minute)
		if code := tick(path, dir, nil, func() time.Time { return at }); code != 0 {
			t.Fatalf("tick exited %d", code)
		}
	}
	notified, _ := os.ReadFile(filepath.Join(dir, "notified"))
	if n := strings.Count(string(notified), "attempt"); n != 2 {
		t.Fatalf("a failed alert should be retried each tick, got %d attempts", n)
	}
	st, err := state.Load(filepath.Join(dir, "routines", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Jobs["example"]; got.LastStatus != "blocked" || got.LastBlocked != "" {
		t.Fatalf("want blocked and not yet announced, got %+v", got)
	}
}

// failureFixture is a job whose exit code comes from the file "code", with
// hooks that log to "hooks" and fail while "hook-down" exists.
func failureFixture(t *testing.T, extra string) (dir string, run func(minutes int, code string) state.JobState) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	path := filepath.Join(dir, "jobs.toml")
	writeTestFile(t, path, `on_failure = 'echo "failure|$ROUTINE_NAME|$ROUTINE_STATUS|$ROUTINE_MESSAGE" >> hooks; test ! -e hook-down'
on_recovery = 'echo "recovery|$ROUTINE_NAME|$ROUTINE_STATUS" >> hooks; test ! -e hook-down'
[jobs.example]
schedule = "every:15m"
entrypoint = "job"
`+extra)
	writeTestFile(t, filepath.Join(dir, "job"), "#!/bin/sh\necho ran >> runs\nc=$(cat code)\n[ \"$c\" = hang ] && exec sleep 30\nexit $c\n")
	start := time.Now().Add(-24 * time.Hour)
	return dir, func(minutes int, code string) state.JobState {
		t.Helper()
		writeTestFile(t, filepath.Join(dir, "code"), code)
		// Runs record their real completion time, so age the last one to
		// make the job due (or not) as the test asks.
		sp := filepath.Join(dir, "routines", "state.json")
		st, err := state.Load(sp)
		if err != nil {
			t.Fatal(err)
		}
		at := start.Add(time.Duration(minutes) * time.Minute)
		if js, ok := st.Jobs["example"]; ok {
			js.LastRun = at.Add(-15 * time.Minute).Format(time.RFC3339)
			if code == "not-due" {
				js.LastRun = at.Format(time.RFC3339)
			}
			st.Jobs["example"] = js
			if err := state.Save(sp, st); err != nil {
				t.Fatal(err)
			}
		}
		if rc := tick(path, dir, nil, func() time.Time { return at }); rc != 0 {
			t.Fatalf("tick exited %d", rc)
		}
		if st, err = state.Load(sp); err != nil {
			t.Fatal(err)
		}
		return st.Jobs["example"]
	}
}

func hookLines(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "hooks"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestFailureHookFiresOncePerEpisodeAndRecovers(t *testing.T) {
	dir, run := failureFixture(t, "")
	if js := run(0, "0"); js.LastStatus != "ok" || hookLines(t, dir) != nil {
		t.Fatalf("a good run must not alert: %+v %q", js, hookLines(t, dir))
	}
	run(15, "127")
	js := run(30, "1")
	if js.LastStatus != "fail" || js.LastFailed == "" || js.FailureAlert != "" {
		t.Fatalf("want an announced failure, got %+v", js)
	}
	got := hookLines(t, dir)
	if len(got) != 1 || !strings.HasPrefix(got[0], "failure|example|fail|failed with exit 127; log: "+dir) {
		t.Fatalf("on_failure should fire once with the reason and log, got %q", got)
	}
	js = run(45, "0")
	if js.LastFailed != "" {
		t.Fatalf("recovery should clear the episode, got %+v", js)
	}
	run(60, "0")
	if got = hookLines(t, dir); len(got) != 2 || got[1] != "recovery|example|ok" {
		t.Fatalf("on_recovery should fire once, got %q", got)
	}
	run(75, "1")
	if got = hookLines(t, dir); len(got) != 3 {
		t.Fatalf("a new episode should alert again, got %q", got)
	}
}

func TestTimeoutRunsFailureHook(t *testing.T) {
	dir, run := failureFixture(t, "timeout = \"200ms\"\ngrace = \"200ms\"\n")
	js := run(0, "hang")
	got := hookLines(t, dir)
	if js.LastStatus != "timeout" || len(got) != 1 || !strings.HasPrefix(got[0], "failure|example|timeout|was stopped at its 200ms timeout; log: ") {
		t.Fatalf("a timeout must alert, got %+v %q", js, got)
	}
}

func TestReportedExitIsNotAFailure(t *testing.T) {
	dir, run := failureFixture(t, "retries = 2\nretry_after = \"1m\"\n")
	js := run(0, "10")
	if js.LastStatus != "reported" || js.LastExit != 10 || js.LastRunFailed() || hookLines(t, dir) != nil {
		t.Fatalf("exit 10 is a finding: no alert, no retry; got %+v %q", js, hookLines(t, dir))
	}
	js.LastStatus = "guard-skip"
	if js.LastRunFailed() {
		t.Fatal("a guard skip after a reported run must not look failed")
	}
	run(15, "1")
	js = run(30, "10")
	if got := hookLines(t, dir); js.LastFailed != "" || len(got) != 2 || got[1] != "recovery|example|reported" {
		t.Fatalf("a job that can report again has recovered, got %+v %q", js, got)
	}
}

func TestFailedAlertIsRetriedNextTickEvenWhenNotDue(t *testing.T) {
	dir, run := failureFixture(t, "")
	writeTestFile(t, filepath.Join(dir, "hook-down"), "")
	if js := run(0, "3"); js.FailureAlert == "" || js.LastFailed != "" {
		t.Fatalf("want a pending alert, got %+v", js)
	}
	if err := os.Remove(filepath.Join(dir, "hook-down")); err != nil {
		t.Fatal(err)
	}
	js := run(5, "not-due")
	got := hookLines(t, dir)
	if js.FailureAlert != "" || js.LastFailed == "" || len(got) != 2 || !strings.Contains(got[1], "failed with exit 3") {
		t.Fatalf("the pending alert should go out on the next tick, got %+v %q", js, got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "runs")); strings.Count(string(b), "ran") != 1 {
		t.Fatalf("retrying the alert must not rerun the job, runs=%q", b)
	}
}

func TestPendingAlertIsDroppedWhenTheJobRecovers(t *testing.T) {
	dir, run := failureFixture(t, "")
	writeTestFile(t, filepath.Join(dir, "hook-down"), "")
	run(0, "1")
	run(15, "1")
	if got := hookLines(t, dir); len(got) != 2 {
		t.Fatalf("a due tick should try the alert once, got %q", got)
	}
	if err := os.Remove(filepath.Join(dir, "hook-down")); err != nil {
		t.Fatal(err)
	}
	js := run(30, "0")
	if got := hookLines(t, dir); js.FailureAlert != "" || js.LastFailed != "" || len(got) != 2 {
		t.Fatalf("a recovered job needs no late alert, got %+v %q", js, got)
	}
}

func TestPendingTimeoutAlertKeepsItsStatus(t *testing.T) {
	dir, run := failureFixture(t, "timeout = \"200ms\"\ngrace = \"200ms\"\n")
	writeTestFile(t, filepath.Join(dir, "hook-down"), "")
	run(0, "hang")
	run(5, "not-due")
	if got := hookLines(t, dir); len(got) != 2 || !strings.HasPrefix(got[1], "failure|example|timeout|was stopped") {
		t.Fatalf("want the retried alert to say timeout, got %q", got)
	}
}

// The state file of any version holds only the message and the exit code.
func TestPendingAlertStatusComesFromItsMessage(t *testing.T) {
	for message, want := range map[string]string{
		"failed with exit 124; log: x":           "fail",
		"was stopped at its 10m timeout; log: x": "timeout",
	} {
		t.Run(want, func(t *testing.T) {
			dir, run := failureFixture(t, "")
			pending := state.JobState{LastRun: time.Now().Format(time.RFC3339), LastStatus: want, LastExit: 124, FailureAlert: message}
			if err := state.Save(filepath.Join(dir, "routines", "state.json"), state.State{Jobs: map[string]state.JobState{"example": pending}}); err != nil {
				t.Fatal(err)
			}
			run(5, "not-due")
			if got := hookLines(t, dir); len(got) != 1 || got[0] != "failure|example|"+want+"|"+message {
				t.Fatalf("want one alert with status %s, got %q", want, got)
			}
		})
	}
}

func TestShortDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second: "30s", 10 * time.Minute: "10m", 90 * time.Second: "1m30s",
		time.Hour: "1h", 90 * time.Minute: "1h30m", 20 * time.Hour: "20h",
	} {
		if got := shortDuration(d); got != want {
			t.Errorf("shortDuration(%v) = %q, want %q", d, got, want)
		}
	}
}
