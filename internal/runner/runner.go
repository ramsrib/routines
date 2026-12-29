package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ramsrib/routines/internal/manifest"
	"github.com/ramsrib/routines/internal/state"
)

type Result struct {
	Status    string
	ExitCode  int
	Completed time.Time
	Log       string // path of the captured output
}

// Broken reports whether the job failed or timed out. A job that ran and
// reported a finding (exit 10) is not broken.
func (r Result) Broken() bool { return r.Status == "fail" || r.Status == "timeout" }

// Interrupted means the dispatcher was told to stop while a guard or job ran.
// The guard or job has been stopped too.
type Interrupted struct{ Signal syscall.Signal }

func (e Interrupted) Error() string { return "interrupted: " + e.Signal.String() }

// Guard reports whether the job's guard lets it run. An error means the guard
// gave no answer: it could not start, ended on a command that can't run, ran into
// the job's timeout, or was Interrupted.
func Guard(job manifest.Job, stateDir string) (bool, error) {
	if job.Guard == "" {
		return true, nil
	}
	// Stdout goes to the null device and stderr to a file. A pipe would make Wait
	// block until every background child of the guard has closed it.
	cmd := exec.Command("sh", "-c", job.Guard)
	cmd.Dir = job.CWD
	stderr, err := guardStderr(job, stateDir)
	if err != nil {
		return false, err
	}
	defer stderr.Close()
	cmd.Stderr = stderr
	exitErr, timedOut, err := runGroup(cmd, stateDir, job.Timeout, job.Grace, io.Discard)
	if err != nil {
		return false, err
	}
	if timedOut {
		return false, fmt.Errorf("stopped at the job's %s timeout", job.Timeout)
	}
	var exit *exec.ExitError
	if errors.As(exitErr, &exit) && (exit.ExitCode() == 126 || exit.ExitCode() == 127) {
		// A shell that can't run a command says so. `command -v` for a missing
		// tool exits 127 as well in some shells, silently: that is a no.
		if message := lastLine(stderr); message != "" {
			return false, fmt.Errorf("exit %d, %s", exit.ExitCode(), message)
		}
	}
	return exitErr == nil, nil
}

// guardStderr opens the file that receives the guard's stderr. Each run starts
// it afresh, so something the guard leaves running can't fill the disk.
func guardStderr(job manifest.Job, stateDir string) (*os.File, error) {
	path := filepath.Join(stateDir, "guards", job.Name+".stderr")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_TRUNC|os.O_APPEND, 0600)
}

func lastLine(f *os.File) string {
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	tail := make([]byte, min(info.Size(), 1024))
	n, _ := f.ReadAt(tail, info.Size()-int64(len(tail)))
	lines := strings.Split(strings.TrimSpace(string(tail[:n])), "\n")
	return lines[len(lines)-1]
}

// OnBlocked runs the manifest's on_blocked hook, if any, for a job that could
// not run because of message. The hook's output goes to stderr. An error means
// the alert did not go out, so the caller tries again on the next tick.
func OnBlocked(job manifest.Job, message string) error {
	return hook(job, "on_blocked", job.OnBlocked, "blocked", message)
}

// OnFailure runs the manifest's on_failure hook for a job that failed or timed
// out. Errors mean the same as for OnBlocked.
func OnFailure(job manifest.Job, status, message string) error {
	return hook(job, "on_failure", job.OnFailure, status, message)
}

// OnRecovery runs the manifest's on_recovery hook for a job that works again.
func OnRecovery(job manifest.Job, status string) error {
	return hook(job, "on_recovery", job.OnRecovery, status, "works again")
}

func hook(job manifest.Job, name, command, status, message string) error {
	if command == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = job.CWD
	// An unusable cwd breaks the job; it must not also silence the alert.
	if enterable(cmd.Dir) != nil {
		cmd.Dir = job.Dir
	}
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), "ROUTINE_NAME="+job.Name, "ROUTINE_STATUS="+status, "ROUTINE_MESSAGE="+message)
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "job %q: %s: %v\n", job.Name, name, err)
		return err
	}
	return nil
}

func Run(job manifest.Job, trigger, configDir, stateDir string, now time.Time) (Result, error) {
	logDir := filepath.Join(configDir, "logs", job.Name)
	scratchBase := filepath.Join(stateDir, "scratch", job.Name)
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(scratchBase, 0700); err != nil {
		return Result{}, err
	}
	scratch, err := claim(scratchBase, "", now, func(path string) error { return os.Mkdir(path, 0700) })
	if err != nil {
		return Result{}, err
	}
	defer prune(scratchBase, "", true)
	var logFile *os.File
	logPath, err := claim(logDir, logSuffix, now, func(path string) (err error) {
		logFile, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0600)
		return err
	})
	if err != nil {
		return Result{}, err
	}
	defer prune(logDir, logSuffix, false)
	defer logFile.Close()
	cmd := exec.Command(job.Entrypoint)
	cmd.Dir = job.CWD
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(os.Environ(), "ROUTINE_NAME="+job.Name, "ROUTINE_TRIGGER="+trigger, "ROUTINE_SCRATCH="+scratch, "ROUTINE_LOG_DIR="+logDir)
	exitErr, timedOut, err := runGroup(cmd, stateDir, job.Timeout, job.Grace, logFile)
	if err != nil {
		fmt.Fprintf(logFile, "\nroutines: %v\n", err)
		return Result{Status: "fail", ExitCode: 1, Completed: time.Now(), Log: logPath}, err
	}
	result := Result{Status: "ok", Log: logPath}
	if timedOut {
		result.Status, result.ExitCode = "timeout", 124
	} else if exitErr != nil {
		result.Status = "fail"
		result.ExitCode = 1
		if ee, ok := exitErr.(*exec.ExitError); ok {
			result.ExitCode = ee.ExitCode()
		}
		if result.ExitCode == state.ReportedExit {
			result.Status = "reported"
		}
	}
	result.Completed = time.Now()
	return result, nil
}

// runGroup runs cmd in its own process group and stops the whole group at the
// timeout. A signal meant for the dispatcher (Ctrl-C, launchd unloading the
// agent) does not reach that group, so runGroup stops it then as well and
// returns Interrupted. Any other err means cmd did not start.
func runGroup(cmd *exec.Cmd, stateDir string, timeout, grace time.Duration, log io.Writer) (exitErr error, timedOut bool, err error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stop := make(chan os.Signal, 1)
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(sig) { // stay deaf to SIGHUP under nohup
			signal.Notify(stop, sig)
		}
	}
	defer signal.Stop(stop)
	groups := groupsDir(stateDir)
	cmd.Env = append(cmd.Environ(), groupsEnv+"="+groups)
	if err := cmd.Start(); err != nil {
		// The start error blames the program when the directory is the problem.
		if dirErr := enterable(cmd.Dir); dirErr != nil {
			err = fmt.Errorf("cwd: %w", dirErr)
		}
		return nil, false, err
	}
	release, err := registerGroup(groups, cmd.Process.Pid)
	if err != nil {
		// Only a dispatcher around this one needs it; the job itself is fine.
		fmt.Fprintf(os.Stderr, "warning: process group not registered: %v\n", err)
		release = func() {}
	}
	defer release()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case exitErr := <-done:
		return exitErr, false, nil
	case <-timer.C:
		terminateGroup(cmd.Process.Pid, groups, grace, done, log)
		select {
		case sig := <-stop: // it came during the cleanup
			return nil, false, Interrupted{Signal: sig.(syscall.Signal)}
		default:
			return nil, true, nil
		}
	case sig := <-stop:
		terminateGroup(cmd.Process.Pid, groups, grace, done, log)
		return nil, false, Interrupted{Signal: sig.(syscall.Signal)}
	}
}

// enterable reports why a process can't start in dir. The trailing "/." makes
// Stat need the same search permission that entering the directory does.
func enterable(dir string) error {
	if dir == "" {
		return nil
	}
	_, err := os.Stat(dir + "/.")
	return err
}

func terminateGroup(pgid int, groups string, grace time.Duration, done <-chan error, log io.Writer) {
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
				killGroups(pgid, groups, log)
				return
			}
		}
	case <-timer.C:
		killGroups(pgid, groups, log)
		<-done
	}
}

// killGroups kills pgid and the groups of the jobs started inside it with
// `routines run`: their dispatchers die here and can't stop them any more.
func killGroups(pgid int, groups string, log io.Writer) {
	nested := nestedGroups(groups, pgid)
	signalGroup(pgid, syscall.SIGKILL, "SIGKILL", log)
	for _, group := range nested {
		signalGroup(group, syscall.SIGKILL, "SIGKILL", log)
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

// A run's log and scratch directory are named after its start and numbered:
// <timestamp>.<number>.run.log. Only the number orders them. The clock can be
// set back, local time moves with the machine, and a job can change any file
// time. Jobs may keep files of their own in the log directory, so names of this
// form are reserved for the logs captured here.
const (
	logSuffix = ".run.log"
	keepRuns  = 10
)

var runName = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d-\d\d-\d\d\.(\d+)$`)

// runNumber returns the number in the name of a log or scratch directory, or 0
// for any other name.
func runNumber(name, suffix string) int {
	stem, ok := strings.CutSuffix(name, suffix)
	match := runName.FindStringSubmatch(stem)
	if !ok || match == nil {
		return 0
	}
	number, err := strconv.Atoi(match[1])
	if err != nil {
		return 0
	}
	return number
}

// claim creates the path of a new run in dir, numbered one higher than the
// latest there. create must fail if the path exists.
func claim(dir, suffix string, start time.Time, create func(path string) error) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	number := 1
	for _, e := range entries {
		number = max(number, runNumber(e.Name(), suffix)+1)
	}
	for ; ; number++ {
		path := filepath.Join(dir, fmt.Sprintf("%s.%d%s", start.Format("2006-01-02T15-04-05"), number, suffix))
		if err := create(path); !errors.Is(err, os.ErrExist) {
			return path, err
		}
	}
}

// prune removes all but the latest keepRuns run logs, or scratch directories.
func prune(dir, suffix string, dirs bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var runs []string
	for _, e := range entries {
		// Scratch directories are all ours. Those from older versions have no
		// number and count as the oldest.
		if e.IsDir() == dirs && (dirs || runNumber(e.Name(), suffix) > 0) {
			runs = append(runs, e.Name())
		}
	}
	sort.Slice(runs, func(a, b int) bool {
		if na, nb := runNumber(runs[a], suffix), runNumber(runs[b], suffix); na != nb {
			return na > nb
		}
		return runs[a] > runs[b]
	})
	for i, name := range runs {
		if i >= keepRuns {
			_ = os.RemoveAll(filepath.Join(dir, name))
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
