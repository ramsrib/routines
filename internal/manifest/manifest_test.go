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
		{"missing entrypoint", "schedule='daily'\nentrypoint='absent'"},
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
