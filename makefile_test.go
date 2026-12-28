package main

import (
	"bytes"
	"fmt"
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
	for code, wantOK := range map[string]bool{"package x\n": true, "package   x\n": false} {
		t.Run(fmt.Sprintf("formatted=%v", wantOK), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, "Makefile"), string(makefile))
			writeTestFile(t, filepath.Join(dir, "x.go"), code)
			// Stand-ins for the toolchain and the binary it would build.
			writeTestFile(t, filepath.Join(dir, "go"), "#!/bin/sh\n")
			writeTestFile(t, filepath.Join(dir, "routines"), "#!/bin/sh\n")
			cmd := exec.Command("make", "check", "VERSION=test")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Run(); (err == nil) != wantOK || strings.Contains(out.String(), "not gofmt-formatted: x.go") == wantOK {
				t.Errorf("make check: %v\n%s", err, &out)
			}
		})
	}
}
