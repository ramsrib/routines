package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFixture(t *testing.T, dir, body string) string {
	t.Helper()
	script := filepath.Join(dir, "job")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "jobs.toml")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadDefaults(t *testing.T) {
	dir := t.TempDir()
	path := writeFixture(t, dir, "[jobs.example]\nschedule='daily'\nentrypoint='job'\n")
	m, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	j := m.Jobs["example"]
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !j.Enabled || j.Timeout != 10*time.Minute || j.Isolation != "host" || j.CWD != realDir || j.Entrypoint != filepath.Join(realDir, "job") {
		t.Fatalf("unexpected defaults: %+v", j)
	}
	if j.Grace != 10*time.Second || j.Retries != 0 || j.RetryAfter != time.Hour {
		t.Fatalf("unexpected grace or retry defaults: %+v", j)
	}
}

func TestLoadGraceAndRetries(t *testing.T) {
	tests := []struct {
		name, fields string
		grace        time.Duration
		retries      int
		after        time.Duration
		wantError    string
	}{
		{"explicit", "grace='5s'\nretries=2\nretry_after='20m'", 5 * time.Second, 2, 20 * time.Minute, ""},
		{"zero retries", "retries=0", 10 * time.Second, 0, time.Hour, ""},
		{"bad grace", "grace='later'", 0, 0, 0, "grace"},
		{"empty grace", "grace=''", 0, 0, 0, "grace"},
		{"zero grace", "grace='0s'", 0, 0, 0, "grace"},
		{"negative grace", "grace='-5s'", 0, 0, 0, "grace"},
		{"numeric grace", "grace=5", 0, 0, 0, "grace"},
		{"negative retries", "retries=-1", 0, 0, 0, "retries"},
		{"fractional retries", "retries=1.5", 0, 0, 0, "retries"},
		{"bad retry delay", "retry_after='later'", 0, 0, 0, "retry_after"},
		{"empty retry delay", "retry_after=''", 0, 0, 0, "retry_after"},
		{"zero retry delay", "retry_after='0s'", 0, 0, 0, "retry_after"},
		{"negative retry delay", "retry_after='-5s'", 0, 0, 0, "retry_after"},
		{"numeric retry delay", "retry_after=5", 0, 0, 0, "retry_after"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeFixture(t, t.TempDir(), "[jobs.example]\nschedule='daily'\nentrypoint='job'\n"+tt.fields+"\n")
			m, err := Load(path)
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("error=%v, want error about %s", err, tt.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			j := m.Jobs["example"]
			if j.Grace != tt.grace || j.Retries != tt.retries || j.RetryAfter != tt.after {
				t.Fatalf("unexpected grace or retry settings: %+v", j)
			}
		})
	}
}

func TestOwnerPassthrough(t *testing.T) {
	dir := t.TempDir()
	path := writeFixture(t, dir, "[jobs.example]\nowner='ops'\nschedule='daily'\nentrypoint='job'\n")
	m, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Jobs["example"].Owner; got != "ops" {
		t.Fatalf("owner=%q, want %q", got, "ops")
	}
}

func TestLoadValidation(t *testing.T) {
	tests := []struct{ name, extra string }{
		{"bad schedule", "schedule='sometimes'\nentrypoint='job'"},
		{"bad window", "schedule='daily'\nwindow='25:00-26:00'\nentrypoint='job'"},
		{"bad timeout", "schedule='daily'\ntimeout='later'\nentrypoint='job'"},
		{"bad isolation", "schedule='daily'\nisolation='vm'\nentrypoint='job'"},
		{"no entrypoint", "schedule='daily'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeFixture(t, dir, "[jobs.broken]\n"+tt.extra+"\n")
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), `job "broken"`) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestMissingEntrypointBreaksOnlyItsJob(t *testing.T) {
	path := writeFixture(t, t.TempDir(), "[jobs.broken]\nschedule='daily'\nentrypoint='absent'\n[jobs.good]\nschedule='daily'\nentrypoint='job'\n[jobs.off]\nschedule='daily'\nentrypoint='absent'\nenabled=false\n")
	m, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, broken := range map[string]bool{"broken": true, "good": false, "off": true} {
		if err := m.Jobs[name].EntrypointErr(); (err != nil) != broken {
			t.Errorf("%s: EntrypointErr=%v, want an error: %v", name, err, broken)
		}
	}
}

func TestRelativeEntrypointUsesResolvedManifestDirectory(t *testing.T) {
	root := t.TempDir()
	targetDir := filepath.Join(root, "target")
	linkDir := filepath.Join(root, "config")
	if err := os.MkdirAll(targetDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(linkDir, 0700); err != nil {
		t.Fatal(err)
	}
	target := writeFixture(t, targetDir, "[jobs.example]\nschedule='daily'\nentrypoint='job'\n")
	link := filepath.Join(linkDir, "jobs.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	m, err := Load(link)
	if err != nil {
		t.Fatal(err)
	}
	realTargetDir, err := filepath.EvalSymlinks(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Jobs["example"].Entrypoint; got != filepath.Join(realTargetDir, "job") {
		t.Fatalf("entrypoint=%q", got)
	}
}
