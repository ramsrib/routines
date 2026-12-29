package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ramsrib/routines/internal/manifest"
)

// Runs that all start in the same instant, by a job that gives its
// scratch directory and log an old date, as `rsync -a` does.
func TestRetentionKeepsTheLatestRuns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entry := filepath.Join(dir, "job")
	script := "#!/bin/sh\necho \"$ROUTINE_SCRATCH\"\ntouch -t 200001010000 \"$ROUTINE_SCRATCH\" \"$ROUTINE_LOG_DIR\"/*T*\n"
	if err := os.WriteFile(entry, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	logs, scratch := filepath.Join(dir, "logs", "job"), filepath.Join(dir, "scratch", "job")
	own := []string{"2026-01-01.log", "2026-01-01T10-00-00.log", "2026-01-01T10-00-00.000000001.log", "2026-01-01T10-00-00.run.log", "report.run.log", "report.7.run.log"}
	for _, d := range []string{logs, filepath.Join(scratch, "2026-01-01T10-00-00-123")} { // the latter from an older version
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range own {
		if err := os.WriteFile(filepath.Join(logs, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	job := manifest.Job{Name: "job", Entrypoint: entry, CWD: dir, Timeout: 10 * time.Second, Grace: time.Second}
	now := time.Now()
	var results []Result
	for range keepRuns + 2 {
		result, err := Run(job, "manual", dir, dir, now)
		if err != nil || result.Status != "ok" {
			t.Fatalf("Run()=(%+v, %v)", result, err)
		}
		b, err := os.ReadFile(result.Log)
		if err != nil {
			t.Fatalf("the log of the run that just finished is gone: %v", err)
		}
		if _, err := os.Stat(strings.TrimSpace(string(b))); err != nil {
			t.Fatalf("its scratch directory is gone: %v", err)
		}
		results = append(results, result)
	}
	for i, r := range results {
		if _, err := os.Stat(r.Log); (err == nil) != (i >= 2) {
			t.Errorf("log of run %d kept=%v, want the last %d", i, err == nil, keepRuns)
		}
	}
	for _, name := range own {
		if _, err := os.Stat(filepath.Join(logs, name)); err != nil {
			t.Errorf("the job's own file is gone: %v", err)
		}
	}
	if left, err := os.ReadDir(scratch); err != nil || len(left) != keepRuns {
		t.Errorf("%d scratch directories left (%v), want %d", len(left), err, keepRuns)
	}
}

func TestRetentionWhenTheClockGoesBack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entry := filepath.Join(dir, "job")
	if err := os.WriteFile(entry, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	job := manifest.Job{Name: "job", Entrypoint: entry, CWD: dir, Timeout: 10 * time.Second, Grace: time.Second}
	east, west := time.FixedZone("east", 3*3600), time.FixedZone("west", -8*3600)
	start := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	var logs []string
	run := func(at time.Time) {
		t.Helper()
		result, err := Run(job, "manual", dir, dir, at)
		if err != nil {
			t.Fatal(err)
		}
		logs = append(logs, result.Log)
	}
	kept := func(i int) bool {
		_, err := os.Stat(logs[i])
		return err == nil
	}
	for i := range keepRuns {
		run(start.Add(time.Duration(i) * time.Minute).In(east))
	}
	run(start.Add(time.Hour).In(west)) // later, though its local time is earlier
	if kept(0) || !kept(1) || !kept(keepRuns) {
		t.Errorf("after travelling west only the oldest run should go: %v %v %v", kept(0), kept(1), kept(keepRuns))
	}
	for range 3 { // the clock itself was set back
		run(start.Add(-24 * time.Hour))
	}
	for i := range logs {
		if want := i >= len(logs)-keepRuns; kept(i) != want {
			t.Errorf("after the clock went back: log of run %d kept=%v, want the last %d", i, kept(i), keepRuns)
		}
	}
	if left, err := os.ReadDir(filepath.Join(dir, "scratch", "job")); err != nil || len(left) != keepRuns || !strings.HasSuffix(left[0].Name(), ".12") {
		t.Errorf("scratch directories should follow the same order, got %v (%v)", left, err)
	}
}

func TestFailedStartsArePrunedToo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	job := manifest.Job{Name: "job", Entrypoint: filepath.Join(dir, "gone"), CWD: dir, Timeout: time.Second, Grace: time.Second}
	for range keepRuns + 2 {
		if _, err := Run(job, "manual", dir, dir, time.Now()); err == nil {
			t.Fatal("a missing entrypoint should fail")
		}
	}
	for _, sub := range []string{"logs", "scratch"} {
		if left, err := os.ReadDir(filepath.Join(dir, sub, "job")); err != nil || len(left) != keepRuns {
			t.Errorf("%s: %d left (%v), want %d", sub, len(left), err, keepRuns)
		}
	}
}

// Job names may contain a slash, so "backup/daily" keeps its scratch and logs
// inside the directories of "backup".
func TestPruneLeavesOtherJobsAlone(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "daily", "2026-01-01T00-00-00.1")
	old := filepath.Join(dir, "2026-01-01T00-00-00-123456789")
	for _, path := range []string{nested, old} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= keepRuns; i++ {
		if err := os.Mkdir(filepath.Join(dir, fmt.Sprintf("2026-01-02T00-00-00.%d", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	prune(dir, "", true)
	if _, err := os.Stat(nested); err != nil {
		t.Errorf("another job's scratch directory was deleted: %v", err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("the scratch directory of an older version was kept past the limit")
	}
}
