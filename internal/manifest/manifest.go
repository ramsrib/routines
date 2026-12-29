package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/ramsrib/routines/internal/schedule"
)

type rawJob struct {
	Owner      string   `toml:"owner"`
	Schedule   string   `toml:"schedule"`
	Window     string   `toml:"window"`
	CWD        string   `toml:"cwd"`
	Entrypoint string   `toml:"entrypoint"`
	Guard      string   `toml:"guard"`
	Timeout    string   `toml:"timeout"`
	Grace      *string  `toml:"grace"`
	Retries    int      `toml:"retries"`
	RetryAfter *string  `toml:"retry_after"`
	Isolation  string   `toml:"isolation"`
	Requires   []string `toml:"requires"`
	Enabled    *bool    `toml:"enabled"`
}

type rawManifest struct {
	OnBlocked  string            `toml:"on_blocked"`
	OnFailure  string            `toml:"on_failure"`
	OnRecovery string            `toml:"on_recovery"`
	Jobs       map[string]rawJob `toml:"jobs"`
}

type Job struct {
	Name, Owner, ScheduleText, WindowText, CWD, Entrypoint, Guard, Isolation string
	Dir                                                                      string // the manifest's directory
	EntrypointErr                                                            error  // why the entrypoint of an enabled job can't run
	OnBlocked, OnFailure, OnRecovery                                         string // manifest-level hooks, copied to each job
	Schedule                                                                 schedule.Schedule
	Window                                                                   *schedule.Window
	Timeout                                                                  time.Duration
	Grace, RetryAfter                                                        time.Duration
	Retries                                                                  int
	Requires                                                                 []string
	Enabled                                                                  bool
}

type Manifest struct {
	Path, Dir string
	Jobs      map[string]Job
	Warnings  []string // keys that were ignored
}

func Load(path string) (*Manifest, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	var raw rawManifest
	meta, err := toml.DecodeFile(resolved, &raw)
	if err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	m := &Manifest{Path: resolved, Dir: filepath.Dir(resolved), Jobs: make(map[string]Job)}
	for _, key := range meta.Undecoded() {
		warning := fmt.Sprintf("manifest: unknown key %s is ignored", key)
		switch key[len(key)-1] {
		case "on_blocked", "on_failure", "on_recovery":
			warning += "; put it above the first [jobs.<name>] line"
		}
		m.Warnings = append(m.Warnings, warning)
	}
	for name, r := range raw.Jobs {
		job, err := makeJob(name, r, m.Dir)
		if err != nil {
			return nil, fmt.Errorf("job %q: %w", name, err)
		}
		job.OnBlocked, job.OnFailure, job.OnRecovery = raw.OnBlocked, raw.OnFailure, raw.OnRecovery
		m.Jobs[name] = job
	}
	return m, nil
}

func makeJob(name string, r rawJob, dir string) (Job, error) {
	s, err := schedule.Parse(r.Schedule)
	if err != nil {
		return Job{}, err
	}
	w, err := schedule.ParseWindow(r.Window)
	if err != nil {
		return Job{}, err
	}
	timeout := 10 * time.Minute
	if r.Timeout != "" {
		timeout, err = time.ParseDuration(r.Timeout)
		if err != nil || timeout <= 0 {
			return Job{}, fmt.Errorf("invalid timeout %q", r.Timeout)
		}
	}
	grace, err := duration(r.Grace, "grace", 10*time.Second)
	if err != nil {
		return Job{}, err
	}
	if r.Retries < 0 {
		return Job{}, fmt.Errorf("invalid retries %d: must be non-negative", r.Retries)
	}
	retryAfter, err := duration(r.RetryAfter, "retry_after", time.Hour)
	if err != nil {
		return Job{}, err
	}
	isolation := r.Isolation
	if isolation == "" {
		isolation = "host"
	}
	if isolation != "host" && isolation != "podman" && !(strings.HasPrefix(isolation, "remote:") && len(strings.TrimPrefix(isolation, "remote:")) > 0) {
		return Job{}, fmt.Errorf("invalid isolation %q", isolation)
	}
	entry := expandHome(r.Entrypoint)
	if entry == "" {
		return Job{}, fmt.Errorf("entrypoint is required")
	}
	if !filepath.IsAbs(entry) {
		entry = filepath.Join(dir, entry)
	}
	enabled := r.Enabled == nil || *r.Enabled
	// A lost script breaks its own job, not the manifest, and a job that is
	// switched off may do without.
	var entryErr error
	if enabled {
		entryErr = checkEntrypoint(entry)
	}
	cwd := expandHome(r.CWD)
	if cwd == "" {
		cwd = dir
	} else if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(dir, cwd)
	}
	return Job{
		Name: name, Dir: dir, EntrypointErr: entryErr, Owner: r.Owner, ScheduleText: r.Schedule, WindowText: r.Window,
		CWD: filepath.Clean(cwd), Entrypoint: filepath.Clean(entry), Guard: r.Guard,
		Timeout: timeout, Grace: grace, Retries: r.Retries, RetryAfter: retryAfter,
		Isolation: isolation, Requires: r.Requires, Enabled: enabled, Schedule: s, Window: w,
	}, nil
}

func checkEntrypoint(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("entrypoint %q: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("entrypoint %q is not a file", path)
	}
	if info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("entrypoint %q is not executable", path)
	}
	return nil
}

func duration(value *string, field string, fallback time.Duration) (time.Duration, error) {
	if value == nil {
		return fallback, nil
	}
	d, err := time.ParseDuration(*value)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid %s %q: must be a positive duration", field, *value)
	}
	return d, nil
}

func expandHome(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return home
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~/"))
}
