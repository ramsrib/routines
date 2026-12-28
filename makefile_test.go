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
