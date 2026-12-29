package state

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

type JobState struct {
	LastRun       string `json:"last_run,omitempty"`
	LastStatus    string `json:"last_status,omitempty"`
	LastExit      int    `json:"last_exit"`
	LastGuardSkip string `json:"last_guard_skip,omitempty"`
	LastBlocked   string `json:"last_blocked,omitempty"`         // when on_blocked announced the current blocked episode; a run clears it
	LastFailed    string `json:"last_failed,omitempty"`          // when on_failure announced the current broken episode; on_recovery clears it
	FailureAlert  string `json:"failure_alert,omitempty"`        // on_failure message that has not gone out yet; the next tick retries it
	AlertStatus   string `json:"failure_alert_status,omitempty"` // the run's status that goes with FailureAlert
	RetryCount    int    `json:"retry_count,omitempty"`
}

// ReportedExit is the exit code of a job that ran to its end and has already
// told its owner about whatever it found. It is not a failure.
const ReportedExit = 10

func (s JobState) LastRunFailed() bool {
	// A guard skip or a block replaces the displayed status while preserving
	// the last attempt's exit code. This also works for state written by older versions.
	return s.LastStatus == "fail" || s.LastStatus == "timeout" ||
		((s.LastStatus == "guard-skip" || s.LastStatus == "blocked") && s.LastExit != 0 && s.LastExit != ReportedExit)
}

type State struct {
	Jobs map[string]JobState `json:"jobs"`
}

func Dir() (string, error) {
	if base := os.Getenv("XDG_STATE_HOME"); base != "" {
		return filepath.Join(base, "routines"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "routines"), nil
}
func Load(path string) (State, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return State{Jobs: map[string]JobState{}}, nil
	}
	if err != nil {
		return State{Jobs: map[string]JobState{}}, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return State{Jobs: map[string]JobState{}}, err
	}
	if s.Jobs == nil {
		s.Jobs = map[string]JobState{}
	}
	return s, nil
}
func Save(path string, s State) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	f, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		f.Close()
		if !ok {
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0600); err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	d, err := os.Open(filepath.Dir(path))
	if err == nil {
		defer d.Close()
		_ = d.Sync()
	}
	return nil
}

type Lock struct{ file *os.File }

func TryTickLock(dir string) (*Lock, bool, error) {
	// Keep the existing lock path so ticks from older versions serialize too.
	return lockFile(filepath.Join(dir, "state.lock"), syscall.LOCK_EX|syscall.LOCK_NB)
}

func TryJobLock(dir, name string) (*Lock, bool, error) {
	key := fmt.Sprintf("%x.lock", sha256.Sum256([]byte(name)))
	return lockFile(filepath.Join(dir, "job_locks", key), syscall.LOCK_EX|syscall.LOCK_NB)
}

func LockUpdate(dir string) (*Lock, error) {
	lock, _, err := lockFile(filepath.Join(dir, "state_update.lock"), syscall.LOCK_EX)
	return lock, err
}

func lockFile(path string, how int) (*Lock, bool, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, false, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if how&syscall.LOCK_NB != 0 && errors.Is(err, syscall.EWOULDBLOCK) {
		f.Close()
		return nil, false, nil
	}
	if err != nil {
		f.Close()
		return nil, false, err
	}
	return &Lock{file: f}, true, nil
}
func (l *Lock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	return l.file.Close()
}
func ParseRun(value string) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, fmt.Errorf("invalid last_run: %w", err)
	}
	return &t, nil
}
