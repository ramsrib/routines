package main

import (
	"bytes"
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

func TestRetryLifecycle(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	stateBase := filepath.Join(dir, "state")
	t.Setenv("XDG_STATE_HOME", stateBase)
	statePath := filepath.Join(stateBase, "routines", "state.json")
	path := filepath.Join(dir, "jobs.toml")
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(path, `[jobs.example]
schedule = "every:24h"
entrypoint = "job"
guard = "test -f allowed"
retries = 1
retry_after = "1h"
`)
	write(filepath.Join(dir, "job"), "#!/bin/sh\ntest -f succeed\n")
	allowed := filepath.Join(dir, "allowed")
	write(allowed, "")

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
	wantNext := last.Local().Add(time.Hour).Format(retryTimeFormat) + " (retry)"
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
	write(allowed, "")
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
	write(filepath.Join(dir, "succeed"), "")
	if code := runCLI([]string{"--manifest", path, "run", "example"}); code != 0 {
		t.Fatalf("manual run exited %d", code)
	}
	if got := tickAndLoad(); got.LastStatus != "ok" || got.RetryCount != 0 {
		t.Fatalf("manual success did not reset the count: %+v", got)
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
