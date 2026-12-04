package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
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
		{"window closes during regular guard", "every:30m", "10:00-11:00", 0, false},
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
`)
	now := time.Now()
	initial := state.JobState{LastRun: now.Add(-2 * time.Hour).Format(time.RFC3339), LastStatus: "fail", LastExit: 1}
	if err := state.Save(statePath, state.State{Jobs: map[string]state.JobState{"retry": initial}}); err != nil {
		t.Fatal(err)
	}
	tickReady, releaseTick := make(chan struct{}), make(chan struct{})
	tickDone := make(chan int, 1)
	clock := func() time.Time {
		select {
		case <-tickReady:
		default:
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
	busyCode := runOne(manualPath, dir, []string{"manual"})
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
	afterTick := read()
	if busyCode != 1 {
		t.Errorf("manual run under another manifest's lock exited %d, want 1; saved manual record: %+v", busyCode, afterTick.Jobs["manual"])
	}
	if got := afterTick.Jobs["retry"]; got.RetryCount != 1 {
		t.Errorf("retry ran without consuming a slot: %+v", got)
	}
	if code := runOne(manualPath, dir, []string{"manual"}); code != 0 {
		t.Fatalf("manual run after lock release exited %d", code)
	}
	final := read()
	if final.Jobs["manual"].LastStatus != "ok" || final.Jobs["retry"] != afterTick.Jobs["retry"] {
		t.Errorf("wanted both manual and tick state, got %+v", final)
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

	lock, acquired, err := state.TryLock(filepath.Dir(statePath))
	if err != nil || !acquired {
		t.Fatalf("could not take state lock: acquired=%v error=%v", acquired, err)
	}
	busyCode := runCLI(manual)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if got := tickAndLoad(); busyCode != 1 || got != afterManual {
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
