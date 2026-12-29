package main

import (
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ramsrib/routines/internal/manifest"
	"github.com/ramsrib/routines/internal/state"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestInterruptStopsTheJob(t *testing.T) {
	t.Parallel()
	const hang = "#!/bin/sh\necho $$ > pid.new\nmv pid.new pid\nexec sleep 20\n"
	// Names its pid only once the timeout has stopped it.
	const cleanup = "#!/bin/sh\ntrap 'echo $$ > pid.new; mv pid.new pid; sleep 1; exit 0' TERM\nwhile :; do sleep 0.05; done\n"
	const outer = "#!/bin/sh\nexec \"$ROUTINES_TEST_BIN\" --manifest jobs.toml run b\n"
	const stubborn = "#!/bin/sh\ntrap '' TERM\necho $$ > pid.new\nmv pid.new pid\nexec sleep 20\n"
	for _, tt := range []struct {
		name, body string
		args       []string
		sig        syscall.Signal
	}{
		{"manual run", "[jobs.a]\nschedule='daily'\nentrypoint='hang'\n", []string{"run", "a"}, syscall.SIGINT},
		{"tick", "[jobs.a]\nschedule='daily'\nentrypoint='hang'\n[jobs.b]\nschedule='daily'\nentrypoint='mark'\n", []string{"tick"}, syscall.SIGTERM},
		{"guard", "[jobs.a]\nschedule='daily'\nentrypoint='mark'\nguard='exec ./hang'\n", []string{"tick"}, syscall.SIGTERM},
		{"nested run with a longer grace", "[jobs.a]\nschedule='daily'\nentrypoint='outer'\ngrace='500ms'\n[jobs.b]\nschedule='daily'\nentrypoint='stubborn'\ngrace='20s'\nenabled=false\n", []string{"tick"}, syscall.SIGTERM},
		{"nested run with its own state", "[jobs.a]\nschedule='daily'\nentrypoint='outer-elsewhere'\ngrace='500ms'\n[jobs.b]\nschedule='daily'\nentrypoint='stubborn'\ngrace='20s'\nenabled=false\n", []string{"tick"}, syscall.SIGTERM},
		{"cleanup after a timeout", "[jobs.a]\nschedule='daily'\nentrypoint='cleanup'\ntimeout='1s'\n[jobs.b]\nschedule='daily'\nentrypoint='mark'\n", []string{"tick"}, syscall.SIGTERM},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir, cli := cliFixture(t, tt.body, map[string]string{"hang": hang, "outer": outer, "outer-elsewhere": strings.Replace(outer, "exec", "XDG_STATE_HOME=$PWD/inner exec", 1), "stubborn": stubborn, "cleanup": cleanup, "mark": "#!/bin/sh\ntouch marked\n"})
			cmd := cli(tt.args...)
			// A shell's background job ignores SIGINT and passes that on. A
			// signal this process handles is back to its default in the child.
			handled := make(chan os.Signal, 1)
			signal.Notify(handled, tt.sig)
			err := cmd.Start()
			signal.Stop(handled)
			if err != nil {
				t.Fatal(err)
			}
			pidFile := filepath.Join(dir, "pid")
			waitFor(t, "the job to start", func() bool { return exists(pidFile) })
			b, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			if err := cmd.Process.Signal(tt.sig); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			if got, want := cmd.ProcessState.ExitCode(), 128+int(tt.sig); got != want {
				t.Errorf("exit %d, want %d", got, want)
			}
			waitFor(t, "the job to stop", func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH })
			if exists(filepath.Join(dir, "marked")) {
				t.Error("another job ran after the interrupt")
			}
			st, err := state.Load(filepath.Join(dir, ".local", "state", "routines", "state.json"))
			if err != nil || len(st.Jobs) != 0 {
				t.Errorf("an interrupted job should stay due, got %+v (%v)", st, err)
			}
		})
	}
}

func TestStuckGuardDoesNotStopOtherJobs(t *testing.T) {
	t.Parallel()
	dir, cli := cliFixture(t, `[jobs.a]
schedule = "daily"
entrypoint = "job"
guard = "sleep 20"
timeout = "200ms"
[jobs.b]
schedule = "daily"
entrypoint = "job"
`, map[string]string{"job": "#!/bin/sh\ntouch ran-$ROUTINE_NAME\n"})
	started := time.Now()
	out, code := output(t, cli("tick"))
	if code != 0 || time.Since(started) > 10*time.Second || !strings.Contains(out, "a: skip (guard: stopped at the job's 200ms timeout)") {
		t.Errorf("exit %d after %v, output:\n%s", code, time.Since(started), out)
	}
	if exists(filepath.Join(dir, "ran-a")) || !exists(filepath.Join(dir, "ran-b")) {
		t.Errorf("only b should run, output:\n%s", out)
	}
}

func TestUnusableCWDIsReported(t *testing.T) {
	t.Parallel()
	t.Run("missing", func(t *testing.T) { testUnusableCWD(t, func(string) {}) })
	t.Run("can't be entered", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can enter any directory")
		}
		testUnusableCWD(t, func(cwd string) {
			if err := os.Mkdir(cwd, 0600); err != nil {
				t.Fatal(err)
			}
		})
	})
}

func testUnusableCWD(t *testing.T, prepare func(cwd string)) {
	t.Parallel()
	dir, cli := cliFixture(t, `on_failure = 'echo "$ROUTINE_MESSAGE" > alert'
[jobs.a]
schedule = "daily"
entrypoint = "job"
cwd = "gone"
[jobs.guarded]
schedule = "daily"
entrypoint = "job"
cwd = "gone"
guard = "true"
`, map[string]string{"job": "#!/bin/sh\n"})
	prepare(filepath.Join(dir, "gone"))
	out, _ := output(t, cli("tick"))
	alert, err := os.ReadFile(filepath.Join(dir, "alert"))
	if err != nil {
		t.Fatalf("on_failure did not run: %v\n%s", err, out)
	}
	_, log, _ := strings.Cut(strings.TrimSpace(string(alert)), "log: ")
	b, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(b), "cwd: ") {
		t.Errorf("the log should say why the job did not start, got %q (%v)", b, err)
	}
	if !strings.Contains(out, "guarded: skip (guard: cwd: ") {
		t.Errorf("a guard that can't start should say why:\n%s", out)
	}
}

func TestWindowIsCheckedWhenTheJobsTurnComes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	path := filepath.Join(dir, "jobs.toml")
	writeTestFile(t, path, `[jobs.a_slow]
schedule = "daily"
entrypoint = "slow"
[jobs.b]
schedule = "daily"
window = "05:00-06:00"
entrypoint = "job"
`)
	writeTestFile(t, filepath.Join(dir, "slow"), "#!/bin/sh\ntouch slow-done\n")
	writeTestFile(t, filepath.Join(dir, "job"), "#!/bin/sh\ntouch ran\n")
	start := time.Date(2026, time.July, 20, 5, 50, 0, 0, time.UTC)
	clock := func() time.Time {
		if exists(filepath.Join(dir, "slow-done")) {
			return start.Add(3 * time.Hour)
		}
		return start
	}
	if code := tick(path, dir, nil, clock); code != 0 {
		t.Fatalf("tick exited %d", code)
	}
	if exists(filepath.Join(dir, "ran")) {
		t.Error("the job ran at 08:50, outside its 05:00-06:00 window")
	}
}

func TestGuardWithoutAnAnswerFailsAManualRun(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, fields string
		want         int
		reason       string // "" for a plain skip
	}{
		{"declines", "guard='exit 1'", 0, ""},
		{"says no after printing", "guard='set -x; echo checking >&2; ./missing 2>/dev/null || exit 1'", 0, ""},
		// A no too: in dash `command -v missing` exits 127. A job under `set -e` may
		// call `routines run` and go on after the skip.
		{"exits 127", "guard='exit 127'", 0, "guard: exit 127"},
		{"calls a missing command", "guard='exec ./missing 2>/dev/null'", 0, "guard: exit 12"},
		{"calls something not executable", "guard='exec /'", 0, "guard: exit 126"},
		{"times out", "guard='sleep 20'\ntimeout='150ms'", 1, "guard: stopped"},
		{"can't start", "guard='true'\ncwd='gone'", 1, "guard: "},
		{"lost script", "guard='test -x ./gone'\nentrypoint='gone'", 1, `job "a": entrypoint `},
		{"lost script of a switched-off job", "guard='test -x ./gone'\nentrypoint='gone'\nenabled=false", 1, `job "a": entrypoint `},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			entry := "[jobs.a]\nschedule='daily'\n"
			if !strings.Contains(tt.fields, "entrypoint") {
				entry += "entrypoint='job'\n"
			}
			dir, cli := cliFixture(t, entry+tt.fields+"\n", map[string]string{"job": "#!/bin/sh\ntouch ran\n"})
			out, code := output(t, cli("run", "a"))
			if code != tt.want || !strings.Contains(out, "a: skip (guard") || exists(filepath.Join(dir, "ran")) {
				t.Errorf("exit %d, want %d and a skip:\n%s", code, tt.want, out)
			}
			if tt.reason == "" && !strings.Contains(out, "a: skip (guard)") || !strings.Contains(out, tt.reason) {
				t.Errorf("want reason %q:\n%s", tt.reason, out)
			}
		})
	}
}

// What a guard prints can be a secret, and a helper it leaves behind can go on
// printing after the dispatcher is gone.
func TestGuardOutputIsDiscarded(t *testing.T) {
	t.Parallel()
	dir, cli := cliFixture(t, `[jobs.a]
schedule = "daily"
entrypoint = "job"
guard = "{ sleep 0.3; echo fake-token >&2; touch helper-done; } & echo fake-token; echo fake-token >&2; exit 127"
`, map[string]string{"job": "#!/bin/sh\n"})
	out, _ := output(t, cli("tick"))
	if !strings.Contains(out, "a: skip (guard: exit 127: ") || strings.Contains(out, "fake-token") {
		t.Errorf("want the exit code and nothing the guard printed:\n%s", out)
	}
	waitFor(t, "the helper", func() bool { return exists(filepath.Join(dir, "helper-done")) })
	err := filepath.WalkDir(filepath.Join(dir, ".local"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), "fake-token") {
			t.Errorf("guard output was kept in %s", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSwitchedOffJobsAreNotLookedAt(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	path := filepath.Join(dir, "jobs.toml")
	writeTestFile(t, path, "[jobs.off]\nschedule='daily'\nentrypoint='gone'\nenabled=false\n[jobs.on]\nschedule='daily'\nentrypoint='job'\n")
	writeTestFile(t, filepath.Join(dir, "job"), "#!/bin/sh\n")
	// Stands in for a lookup on a stalled disk, which would hang.
	t.Cleanup(func() { entrypointErr = manifest.Job.EntrypointErr })
	var looked []string
	entrypointErr = func(j manifest.Job) error {
		looked = append(looked, j.Name)
		return nil
	}
	for name, command := range map[string]func() int{
		"tick":   func() int { return tick(path, dir, nil, time.Now) },
		"list":   func() int { return list(path, io.Discard) },
		"status": func() int { return status(path, io.Discard) },
	} {
		looked = nil
		if code := command(); code != 0 || len(looked) != 1 || looked[0] != "on" {
			t.Errorf("%s: exit %d, looked at %v, want only the job that is on", name, code, looked)
		}
	}
}
