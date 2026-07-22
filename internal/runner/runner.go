package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"github.com/ramsrib/routines/internal/manifest"
)

type Result struct {
	Status    string
	ExitCode  int
	Completed time.Time
}

func Guard(job manifest.Job) bool {
	if job.Guard == "" {
		return true
	}
	cmd := exec.Command("sh", "-c", job.Guard)
	cmd.Dir = job.CWD
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run() == nil
}

func Run(job manifest.Job, trigger, configDir, stateDir string, now time.Time) (Result, error) {
	stamp := now.Format("2006-01-02T15-04-05")
	logDir := filepath.Join(configDir, "logs", job.Name)
	scratchBase := filepath.Join(stateDir, "scratch", job.Name)
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(scratchBase, 0700); err != nil {
		return Result{}, err
	}
	scratch, err := os.MkdirTemp(scratchBase, stamp+"-")
	if err != nil {
		return Result{}, err
	}
	logPath := filepath.Join(logDir, stamp+".log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return Result{}, err
	}
	defer logFile.Close()
	ctx, cancel := context.WithTimeout(context.Background(), job.Timeout)
	defer cancel()
	cmd := exec.Command(job.Entrypoint)
	cmd.Dir = job.CWD
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(os.Environ(), "ROUTINE_NAME="+job.Name, "ROUTINE_TRIGGER="+trigger, "ROUTINE_SCRATCH="+scratch, "ROUTINE_LOG_DIR="+logDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return Result{Status: "fail", ExitCode: 1, Completed: time.Now()}, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var runErr error
	select {
	case runErr = <-done:
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		prune(logDir, 10, false)
		prune(scratchBase, 10, true)
		return Result{Status: "timeout", ExitCode: 124, Completed: time.Now()}, nil
	}
	result := Result{Status: "ok", ExitCode: 0, Completed: time.Now()}
	if runErr != nil {
		result.Status = "fail"
		result.ExitCode = 1
		if ee, ok := runErr.(*exec.ExitError); ok {
			result.ExitCode = ee.ExitCode()
		}
	}
	prune(logDir, 10, false)
	prune(scratchBase, 10, true)
	return result, nil
}

func prune(dir string, keep int, dirs bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() == dirs {
			names = append(names, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	if len(names) <= keep {
		return
	}
	for _, name := range names[keep:] {
		path := filepath.Join(dir, name)
		if dirs {
			_ = os.RemoveAll(path)
		} else {
			_ = os.Remove(path)
		}
	}
}

func ConfigDir() (string, error) {
	if base := os.Getenv("XDG_CONFIG_HOME"); base != "" {
		return filepath.Join(base, "routines"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("home directory: %w", err)
	}
	return filepath.Join(home, ".config", "routines"), nil
}
