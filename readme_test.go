package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ramsrib/routines/internal/manifest"
)

// launchd kills an agent 5 seconds after asking it to stop unless its plist
// says otherwise. Killed within a job's grace, routines leaves the job running.
func TestREADMEPlistOutlastsTheDefaultGrace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs.toml")
	writeTestFile(t, filepath.Join(dir, "job"), "#!/bin/sh\n")
	writeTestFile(t, path, "[jobs.a]\nschedule='daily'\nentrypoint='job'\n")
	m, err := manifest.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	limit := 5 * time.Second
	if found := regexp.MustCompile(`<key>ExitTimeOut</key><integer>(\d+)</integer>`).FindSubmatch(readme); found != nil {
		if limit, err = time.ParseDuration(string(found[1]) + "s"); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(string(readme), "**Upgrading:** an agent set up before the README had `ExitTimeOut`") {
		t.Error("the README should tell owners of an older agent to add ExitTimeOut")
	}
	if grace := m.Jobs["a"].Grace; limit <= grace {
		t.Errorf("the README's agent is killed after %v, within the default grace of %v", limit, grace)
	}
}
