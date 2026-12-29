package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMakeCheckRejectsUnformattedCode(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"make", "gofmt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	makefile, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, code, want string }{
		{"formatted", "package x\n", ""},
		{"unformatted", "package   x\n", "not gofmt-formatted: x.go"},
		{"syntax error", "package\n", "x.go:1:"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, "Makefile"), string(makefile))
			writeTestFile(t, filepath.Join(dir, "x.go"), tt.code)
			// Stand-ins for the toolchain and the binary it would build.
			writeTestFile(t, filepath.Join(dir, "go"), "#!/bin/sh\n")
			writeTestFile(t, filepath.Join(dir, "routines"), "#!/bin/sh\n")
			cmd := exec.Command("make", "check", "VERSION=test")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Run(); (err == nil) != (tt.want == "") || !strings.Contains(out.String(), tt.want) {
				t.Errorf("make check: %v\n%s", err, &out)
			}
		})
	}
}

func TestInstallPathWithASpace(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"Makefile", "scripts/install.sh"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, name), string(b))
	}
	// Stand-ins for the toolchain and the binary it would build.
	writeTestFile(t, filepath.Join(dir, "go"), "#!/bin/sh\n")
	writeTestFile(t, filepath.Join(dir, "routines"), "#!/bin/sh\n")
	// What an unquoted uninstall would remove.
	bystander := filepath.Join(dir, "Space", "bin", "routines")
	if err := os.MkdirAll(filepath.Dir(bystander), 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, bystander, "")
	installed := filepath.Join(dir, "Install Space", "bin", "routines")
	for _, tt := range []struct {
		target string
		want   bool
	}{{"install", true}, {"uninstall", false}} {
		cmd := exec.Command("make", tt.target, "VERSION=test", "PREFIX="+filepath.Join(dir, "Install Space"))
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")} // no signing identity
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("make %s: %v\n%s", tt.target, err, out)
		}
		if exists(installed) != tt.want || !exists(bystander) {
			t.Errorf("after make %s: installed=%v, want %v; other file kept=%v", tt.target, exists(installed), tt.want, exists(bystander))
		}
	}
}

func TestReleaseNeedsEveryPlatform(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip(err)
	}
	script, err := filepath.Abs("scripts/release.sh")
	if err != nil {
		t.Fatal(err)
	}
	// Every tool that could reach the network, a keychain or a repository fails.
	fakes := t.TempDir()
	for _, tool := range []string{"gh", "git", "go", "security", "codesign", "xcrun"} {
		writeTestFile(t, filepath.Join(fakes, tool), "#!/bin/sh\nexit 1\n")
	}
	const refusal = "PLATFORMS lacks darwin/arm64"
	for _, tt := range []struct {
		name, platforms, verify string
		refused                 bool
	}{
		{"subset", "linux/amd64", "", true},
		{"subset to verify", "linux/amd64", "1", false},
		{"default", "", "", false},
	} {
		cmd := exec.Command("bash", script)
		cmd.Env = []string{"HOME=" + fakes, "PATH=" + fakes + ":/usr/bin:/bin", "BINARY=routines", "BUMP=patch", "PLATFORMS=" + tt.platforms, "VERIFY=" + tt.verify}
		out, err := cmd.CombinedOutput()
		if err == nil || strings.Contains(string(out), refusal) != tt.refused {
			t.Errorf("%s: %v, want refused=%v:\n%s", tt.name, err, tt.refused, out)
		}
	}
}
