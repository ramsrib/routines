package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain lets a test run this binary as the CLI. A process of its own can be
// sent signals and has its own HOME, so such tests can run in parallel.
func TestMain(m *testing.M) {
	if os.Getenv("ROUTINES_TEST_CLI") == "1" {
		os.Exit(runCLI(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// cliFixture writes a manifest and its scripts to a temporary home and returns
// a function that prepares a CLI call there.
func cliFixture(t *testing.T, body string, scripts map[string]string) (dir string, cli func(args ...string) *exec.Cmd) {
	t.Helper()
	dir = t.TempDir()
	path := filepath.Join(dir, "jobs.toml")
	writeTestFile(t, path, strings.ReplaceAll(body, "DIR", dir))
	for name, script := range scripts {
		writeTestFile(t, filepath.Join(dir, name), script)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return dir, func(args ...string) *exec.Cmd {
		cmd := exec.Command(bin, append([]string{"--manifest", path}, args...)...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "ROUTINES_TEST_CLI=1", "ROUTINES_TEST_BIN=" + bin}
		return cmd
	}
}

func output(t *testing.T, cmd *exec.Cmd) (string, int) {
	t.Helper()
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestTickExitCodeWhenNothingCanRun(t *testing.T) {
	t.Parallel()
	const good = "[jobs.a]\nschedule='daily'\nentrypoint='job'\n"
	stateDir := filepath.Join(".local", "state", "routines")
	for _, tt := range []struct {
		name, body, blocker string // blocker: a directory where a lock file belongs, or a file for a directory
		args                []string
		want                int
	}{
		{"invalid manifest", "not toml [", "", nil, 1},
		{"unknown flag", good, "", []string{"--trigerr", "x"}, 2},
		{"help", good, "", []string{"--help"}, 0},
		{"tick lock", good, "state.lock/", nil, 1},
		{"job lock", good, "job_locks", nil, 1},
		{"switched-off job without its script", good + "[jobs.b]\nschedule='daily'\nentrypoint='gone'\nenabled=false\n", "", nil, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir, cli := cliFixture(t, tt.body, map[string]string{"job": "#!/bin/sh\ntouch ran\n"})
			if tt.blocker != "" {
				path := filepath.Join(dir, stateDir, tt.blocker)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if strings.HasSuffix(tt.blocker, "/") {
					if err := os.MkdirAll(path, 0700); err != nil {
						t.Fatal(err)
					}
				} else {
					writeTestFile(t, path, "")
				}
			}
			out, code := output(t, cli(append([]string{"tick"}, tt.args...)...))
			if code != tt.want {
				t.Errorf("exit %d, want %d:\n%s", code, tt.want, out)
			}
			if ran, want := exists(filepath.Join(dir, "ran")), tt.name == "switched-off job without its script"; ran != want {
				t.Errorf("job a ran=%v, want %v:\n%s", ran, want, out)
			}
		})
	}
}

func TestMissingScriptFailsOnlyItsJob(t *testing.T) {
	t.Parallel()
	dir, cli := cliFixture(t, `on_failure = 'echo "$ROUTINE_NAME" >> alerts'
[jobs.broken]
schedule = "daily"
entrypoint = "gone"
[jobs.guarded]
schedule = "daily"
entrypoint = "gone"
guard = "test -x ./gone"
[jobs.good]
schedule = "daily"
entrypoint = "job"
`, map[string]string{"job": "#!/bin/sh\ntouch ran\n"})
	for range 2 { // the second tick has nothing due but the manifest is still broken
		if out, code := output(t, cli("tick")); code != 1 || !strings.Contains(out, `job "broken": entrypoint `) {
			t.Errorf("exit %d, want 1 and the reason:\n%s", code, out)
		}
	}
	if !exists(filepath.Join(dir, "ran")) {
		t.Error("the other job did not run")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "alerts")); string(b) != "broken\nguarded\n" {
		t.Errorf("want one alert about each broken job, got %q", b)
	}
	if out, code := output(t, cli("run", "guarded")); code != 1 {
		t.Errorf("manual run: exit %d, want 1:\n%s", code, out)
	}
	for _, command := range []string{"list", "status"} {
		if out, code := output(t, cli(command)); code != 1 || !strings.Contains(out, "good ") {
			t.Errorf("%s: exit %d, want 1 with the jobs shown:\n%s", command, code, out)
		}
	}
}

func TestScriptOnAnUnmountedDisk(t *testing.T) {
	t.Parallel()
	const manifest = `on_failure = 'echo "$ROUTINE_STATUS $ROUTINE_MESSAGE" >> alerts'
on_recovery = 'echo recovered >> alerts'
[jobs.a]
schedule = "daily"
entrypoint = "volume/job"
`
	scripts := map[string]string{"job": "#!/bin/sh\necho ran >> runs\n"}
	t.Run("guard waits for it", func(t *testing.T) {
		t.Parallel()
		dir, cli := cliFixture(t, manifest+"guard = 'test -d volume'\n", scripts)
		for range 2 {
			if out, code := output(t, cli("tick")); code != 1 || !strings.Contains(out, "a: skip (guard)") {
				t.Errorf("exit %d, want 1 and a guard skip:\n%s", code, out)
			}
		}
		if err := os.Mkdir(filepath.Join(dir, "volume"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, "job"), filepath.Join(dir, "volume", "job")); err != nil {
			t.Fatal(err)
		}
		if out, code := output(t, cli("tick")); code != 0 || !exists(filepath.Join(dir, "runs")) {
			t.Errorf("exit %d, want the day's run once the disk is back:\n%s", code, out)
		}
		b, _ := os.ReadFile(filepath.Join(dir, "alerts"))
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "fail entrypoint ") || lines[1] != "recovered" {
			t.Errorf("want one alert and one recovery, got %q", b)
		}
	})
	t.Run("guard mounts it", func(t *testing.T) {
		t.Parallel()
		dir, cli := cliFixture(t, manifest+"guard = 'mkdir volume && mv job volume/job'\n", scripts)
		if out, code := output(t, cli("tick")); code != 0 || !exists(filepath.Join(dir, "runs")) || exists(filepath.Join(dir, "alerts")) {
			t.Errorf("exit %d, want a good run without an alert:\n%s", code, out)
		}
	})
}

func TestMisplacedHookIsReported(t *testing.T) {
	t.Parallel()
	_, cli := cliFixture(t, "[jobs.a]\nschedule='daily'\nentrypoint='job'\n\non_failure='true'\n", map[string]string{"job": "#!/bin/sh\nexit 1\n"})
	for _, command := range []string{"tick", "list"} {
		out, code := output(t, cli(command))
		if code != 0 || !strings.Contains(out, "unknown key jobs.a.on_failure is ignored; put it above the first [jobs.<name>] line") {
			t.Errorf("%s exited %d:\n%s", command, code, out)
		}
	}
}

func TestOneJobsLockErrorLeavesTheOthersRunning(t *testing.T) {
	t.Parallel()
	dir, cli := cliFixture(t, "[jobs.a]\nschedule='daily'\nentrypoint='job'\n[jobs.b]\nschedule='daily'\nentrypoint='job'\n",
		map[string]string{"job": "#!/bin/sh\ntouch ran-$ROUTINE_NAME\n"})
	// A directory where the lock file of job a belongs.
	lock := fmt.Sprintf("%x.lock", sha256.Sum256([]byte("a")))
	if err := os.MkdirAll(filepath.Join(dir, ".local", "state", "routines", "job_locks", lock), 0700); err != nil {
		t.Fatal(err)
	}
	out, code := output(t, cli("tick"))
	if code != 1 || exists(filepath.Join(dir, "ran-a")) || !exists(filepath.Join(dir, "ran-b")) {
		t.Errorf("exit %d, want 1 with only b run:\n%s", code, out)
	}
}
