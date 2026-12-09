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

// OnBlocked runs the manifest's on_blocked hook, if any, for a job that could
// not run because of message. The hook's output goes to stderr. An error means
// the alert did not go out, so the caller tries again on the next tick.
func OnBlocked(job manifest.Job, message string) error {
	if job.OnBlocked == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", job.OnBlocked)
	cmd.Dir = job.CWD
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), "ROUTINE_NAME="+job.Name, "ROUTINE_MESSAGE="+message)
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "job %q: on_blocked: %v\n", job.Name, err)
		return err
	}
	return nil
}

func Run(job manifest.Job, trigger, configDir, stateDir string, now time.Time) (Result, error) {
	stamp := now.Format("2006-01-02T15-04-05")
	if job.Retries > 0 {
		stamp = now.Format("2006-01-02T15-04-05.000000000")
	}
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
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_APPEND, 0600)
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
	result := Result{Status: "ok"}
	select {
	case runErr := <-done:
		if runErr != nil {
			result.Status = "fail"
			result.ExitCode = 1
			if ee, ok := runErr.(*exec.ExitError); ok {
				result.ExitCode = ee.ExitCode()
			}
		}
	case <-ctx.Done():
		terminateGroup(cmd.Process.Pid, job.Grace, done, logFile)
		result.Status, result.ExitCode = "timeout", 124
	}
	result.Completed = time.Now()
	prune(logDir, 10, false)
	prune(scratchBase, 10, true)
	return result, nil
}

func terminateGroup(pgid int, grace time.Duration, done <-chan error, log io.Writer) {
	signalGroup(pgid, syscall.SIGTERM, "SIGTERM", log)
	timer := time.NewTimer(grace)
	defer timer.Stop()

	select {
	case <-done:
		// The entrypoint can exit before its children. Check for an empty
		// group throughout the remaining grace period.
		check := time.NewTicker(25 * time.Millisecond)
		defer check.Stop()
		for syscall.Kill(-pgid, 0) != syscall.ESRCH {
			select {
			case <-check.C:
			case <-timer.C:
				signalGroup(pgid, syscall.SIGKILL, "SIGKILL", log)
				return
			}
		}
	case <-timer.C:
		signalGroup(pgid, syscall.SIGKILL, "SIGKILL", log)
		<-done
	}
}

func signalGroup(pgid int, sig syscall.Signal, name string, log io.Writer) {
	switch err := syscall.Kill(-pgid, sig); err {
	case nil:
		fmt.Fprintf(log, "\nroutines: sent %s to process group %d\n", name, pgid)
	case syscall.ESRCH:
		// The process group has already exited.
	default:
		fmt.Fprintf(log, "\nroutines: sending %s to process group %d: %v\n", name, pgid, err)
	}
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
