package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ramsrib/routines/internal/manifest"
	"github.com/ramsrib/routines/internal/runner"
	"github.com/ramsrib/routines/internal/schedule"
	"github.com/ramsrib/routines/internal/state"
)

// version is stamped by the release build via -ldflags "-X main.version=".
var version = "dev"

func main() { os.Exit(runCLI(os.Args[1:])) }

func runCLI(args []string) int {
	configDir, err := runner.ConfigDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defaultManifest := filepath.Join(configDir, "jobs.toml")
	if value := os.Getenv("ROUTINES_MANIFEST"); value != "" {
		defaultManifest = value
	}
	global := flag.NewFlagSet("routines", flag.ContinueOnError)
	global.SetOutput(os.Stderr)
	manifestPath := global.String("manifest", defaultManifest, "path to jobs manifest")
	showVersion := global.Bool("version", false, "print version and exit")
	global.Usage = usage
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *showVersion {
		fmt.Println("routines " + version)
		return 0
	}
	args = global.Args()
	if len(args) == 0 {
		usage()
		return 2
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			usage()
			return 2
		}
		return list(*manifestPath, os.Stdout)
	case "status":
		if len(args) != 1 {
			usage()
			return 2
		}
		return status(*manifestPath, os.Stdout)
	case "tick":
		return tick(*manifestPath, configDir, args[1:], time.Now)
	case "run":
		return runOne(*manifestPath, configDir, args[1:])
	case "help", "-h", "--help":
		usage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", args[0])
		usage()
		return 2
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: routines [--manifest path] <command>

commands:
  list
  tick [--dry-run] [--trigger label]
  run <name> [--force]
  status

flags:
  --manifest path   jobs manifest (default ~/.config/routines/jobs.toml)
  --version         print version and exit`)
}

func load(path string) (*manifest.Manifest, int) {
	m, err := manifest.Load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return nil, 1
	}
	for _, warning := range m.Warnings {
		fmt.Fprintln(os.Stderr, "warning: "+warning)
	}
	return m, 0
}

// entrypointErr is manifest.Job.EntrypointErr. Tests replace it.
var entrypointErr = manifest.Job.EntrypointErr

// entrypointErrors prints the enabled jobs that have lost their script and
// returns the exit code: 1 if there are any.
func entrypointErrors(m *manifest.Manifest) int {
	code := 0
	for _, name := range names(m) {
		j := m.Jobs[name]
		if !j.Enabled {
			continue // not even a look: its disk may be stalled
		}
		if err := entrypointErr(j); err != nil {
			fmt.Fprintf(os.Stderr, "job %q: %v\n", name, err)
			code = 1
		}
	}
	return code
}

func names(m *manifest.Manifest) []string {
	out := make([]string, 0, len(m.Jobs))
	for name := range m.Jobs {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func list(path string, out io.Writer) int {
	m, code := load(path)
	if code != 0 {
		return code
	}
	header := "NAME\tOWNER\tSCHEDULE\tWINDOW\tENABLED\tENTRYPOINT"
	showRetries := hasRetries(m)
	var st state.State
	if showRetries {
		stateDir, err := state.Dir()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		st = readState(filepath.Join(stateDir, "state.json"))
		header += "\tNEXT RETRY"
	}
	now := time.Now()
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, header)
	for _, name := range names(m) {
		j := m.Jobs[name]
		window := j.WindowText
		if window == "" {
			window = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%t\t%s", name, ownerText(j), j.ScheduleText, window, j.Enabled, j.Entrypoint)
		if showRetries {
			js := st.Jobs[name]
			last, _ := state.ParseRun(js.LastRun)
			fmt.Fprintf(w, "\t%s", nextDueText(j, now, last, js, true))
		}
		fmt.Fprintln(w)
	}
	_ = w.Flush()
	return entrypointErrors(m)
}

func tick(path, configDir string, args []string, clock func() time.Time) int {
	fs := flag.NewFlagSet("tick", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dry := fs.Bool("dry-run", false, "print decisions only")
	trigger := fs.String("trigger", "manual", "trigger label")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		if err == nil {
			fs.Usage()
		}
		return 2
	}
	m, code := load(path)
	if code != 0 {
		return code
	}
	stateDir, err := state.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	lock, acquired, err := state.TryTickLock(stateDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !acquired {
		fmt.Println("another tick is running")
		return 0
	}
	defer lock.Close()
	fmt.Printf("tick %s (trigger=%s)\n", clock().Format(time.RFC3339), *trigger)
	for _, name := range names(m) {
		j := m.Jobs[name]
		if !j.Enabled {
			fmt.Printf("%s: skip (disabled)\n", name)
			continue
		}
		if err := tickJob(j, *trigger, configDir, stateDir, clock, *dry); err != nil {
			fmt.Fprintf(os.Stderr, "job %q: %v\n", name, err)
			if errors.Is(err, errJobLock) { // the other jobs can still run
				code = 1
				continue
			}
			if code := interruptedExit(err); code != 0 {
				return code
			}
			return 1
		}
	}
	// Last, as a guard may have mounted the disk that holds a script.
	return max(code, entrypointErrors(m))
}

var errJobLock = errors.New("lock")

// interruptedExit is the shell's exit code for a process stopped by a signal,
// or 0 when err is something else.
func interruptedExit(err error) int {
	var stopped runner.Interrupted
	if errors.As(err, &stopped) {
		return 128 + int(stopped.Signal)
	}
	return 0
}

func tickJob(j manifest.Job, trigger, configDir, stateDir string, clock func() time.Time, dry bool) error {
	if !dry {
		lock, acquired, err := state.TryJobLock(stateDir, j.Name)
		if err != nil {
			return fmt.Errorf("%w: %w", errJobLock, err)
		}
		if !acquired {
			fmt.Printf("%s: skip (already running)\n", j.Name)
			return nil
		}
		defer lock.Close()
	}

	st, err := state.Load(filepath.Join(stateDir, "state.json"))
	if err != nil {
		return fmt.Errorf("state read: %w", err)
	}
	js := st.Jobs[j.Name]
	last, err := state.ParseRun(js.LastRun)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: job %q state: %v\n", j.Name, err)
	}
	policy := retryPolicy(j, js)
	// Not the tick's start: jobs before this one may have taken hours.
	runAt := clock()
	skip := func(reason string) error {
		fmt.Printf("%s: skip (%s)\n", j.Name, reason)
		if dry || js.FailureAlert == "" {
			return nil
		}
		return saveJob(stateDir, j.Name, retryAlert(j, js, runAt))
	}
	if due, reason := schedule.Due(j.Schedule, j.Window, runAt, last, policy); !due {
		return skip(reason)
	}
	if dry {
		fmt.Printf("%s: run\n", j.Name)
		return nil
	}
	// Before the guard: a guard that reads protected data would otherwise
	// fail on the missing grant and look like an ordinary skip.
	if message := runner.Missing(j); message != "" {
		fmt.Printf("%s: blocked (%s)\n", j.Name, message)
		announced := js.LastBlocked != "" || runner.OnBlocked(j, message) == nil
		return saveJob(stateDir, j.Name, blocked(js, runAt, announced))
	}
	pass, guardErr := runner.Guard(j, stateDir)
	if interruptedExit(guardErr) != 0 {
		return guardErr
	}
	if !pass {
		fmt.Printf("%s: %s\n", j.Name, guardSkipText(guardErr))
		// The guard may say no because the script is gone, for good or with its
		// disk. That needs an alert, but the job stays due.
		if err := entrypointErr(j); err != nil && js.LastFailed == "" && js.FailureAlert == "" && j.OnFailure != "" {
			js.FailureAlert = err.Error()
		}
		return saveJob(stateDir, j.Name, guardSkip(retryAlert(j, js, runAt), runAt))
	}
	// The guard took time too.
	runAt = clock()
	if due, reason := schedule.Due(j.Schedule, j.Window, runAt, last, policy); !due {
		return skip(reason)
	}
	fmt.Printf("%s: run\n", j.Name)
	result, runErr := runner.Run(j, trigger, configDir, stateDir, runAt)
	if interruptedExit(runErr) != 0 {
		return runErr // not recorded, so the job stays due
	}
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "job %q: %v\n", j.Name, runErr)
	}
	normalizeFailure(&result)
	js = recordRun(j, js, result, runAt, last)
	// Record the run before the hook: a hook that hangs or a tick killed
	// meanwhile must not make the job run again.
	if result.Broken() && js.LastFailed == "" && j.OnFailure != "" {
		js.FailureAlert = failureMessage(j, result)
	}
	if err := saveJob(stateDir, j.Name, js); err != nil {
		return err
	}
	if result.Broken() {
		if js.FailureAlert == "" {
			return nil
		}
		js = announceFailure(j, js, result.Completed)
	} else {
		js = announceRecovery(j, js, result.Status)
	}
	return saveJob(stateDir, j.Name, js)
}

// timeoutMessage starts the message of every timeout and of nothing else.
const timeoutMessage = "was stopped at its"

// alertStatus tells the status of the run that message is about. The state file
// keeps only the message, and the job's last exit code can't tell a timeout from
// a job that exited 124 by itself.
func alertStatus(message string) string {
	if strings.HasPrefix(message, timeoutMessage+" ") {
		return "timeout"
	}
	return "fail"
}

func failureMessage(j manifest.Job, result runner.Result) string {
	what := fmt.Sprintf("failed with exit %d", result.ExitCode)
	if result.Status == "timeout" {
		what = fmt.Sprintf("%s %s timeout", timeoutMessage, shortDuration(j.Timeout))
	}
	if result.Log == "" {
		return what
	}
	return what + "; log: " + result.Log
}

// shortDuration prints 10m0s as 10m and 1h0m0s as 1h.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// retryAlert sends an alert whose hook failed earlier, on a tick where the job
// itself does not run. When it does run, that run decides: a failure alerts
// afresh and a success needs no alert.
func retryAlert(j manifest.Job, js state.JobState, now time.Time) state.JobState {
	if js.FailureAlert == "" {
		return js
	}
	return announceFailure(j, js, now)
}

// announceFailure sends js.FailureAlert with on_failure, once per broken episode.
// An alert that didn't go out stays there for the next tick.
func announceFailure(j manifest.Job, js state.JobState, now time.Time) state.JobState {
	if runner.OnFailure(j, alertStatus(js.FailureAlert), js.FailureAlert) != nil {
		return js
	}
	js.FailureAlert, js.LastFailed = "", now.Format(time.RFC3339)
	return js
}

// announceRecovery ends a broken episode. LastFailed survives a failed hook,
// so the next good run tries again.
func announceRecovery(j manifest.Job, js state.JobState, status string) state.JobState {
	js.FailureAlert = ""
	if js.LastFailed != "" && runner.OnRecovery(j, status) == nil {
		js.LastFailed = ""
	}
	return js
}

func runOne(path, configDir string, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "run requires a job name")
		return 2
	}
	name := args[0]
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	force := fs.Bool("force", false, "bypass guard")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return 2
	}
	m, code := load(path)
	if code != 0 {
		return code
	}
	j, ok := m.Jobs[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "job %q not found\n", name)
		return 1
	}
	stateDir, err := state.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	lock, acquired, err := state.TryJobLock(stateDir, name)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !acquired {
		fmt.Fprintf(os.Stderr, "job %q is already running\n", name)
		return 1
	}
	defer lock.Close()
	st, err := state.Load(filepath.Join(stateDir, "state.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "state read: %v\n", err)
		return 1
	}
	js := st.Jobs[name]
	// A manual run is judged on the terminal's grant, so it reports and
	// leaves the scheduled job's state to tick.
	if message := runner.Missing(j); message != "" {
		fmt.Fprintf(os.Stderr, "%s: blocked (%s)\n", name, message)
		return 1
	}
	if !*force {
		pass, guardErr := runner.Guard(j, stateDir)
		if code := interruptedExit(guardErr); code != 0 {
			fmt.Fprintf(os.Stderr, "job %q: %v\n", name, guardErr)
			return code
		}
		if !pass {
			fmt.Printf("%s: %s\n", name, guardSkipText(guardErr))
			if err := saveJob(stateDir, name, guardSkip(js, time.Now())); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if err := entrypointErr(j); err != nil {
				fmt.Fprintf(os.Stderr, "job %q: %v\n", name, err)
				return 1
			}
			var noCommand runner.GuardNoCommand
			if guardErr != nil && !errors.As(guardErr, &noCommand) { // no answer is not a no
				return 1
			}
			return 0
		}
	}
	now := time.Now()
	result, err := runner.Run(j, "manual", configDir, stateDir, now)
	if code := interruptedExit(err); code != 0 {
		fmt.Fprintf(os.Stderr, "job %q: %v\n", name, err)
		return code
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	normalizeFailure(&result)
	last, _ := state.ParseRun(js.LastRun)
	js = recordRun(j, js, result, now, last)
	// Whoever ran it by hand sees a failure; only a recovery needs the hook.
	if !result.Broken() {
		js = announceRecovery(j, js, result.Status)
	}
	saveErr := saveJob(stateDir, name, js)
	if saveErr != nil {
		fmt.Fprintln(os.Stderr, saveErr)
	}
	fmt.Printf("%s: %s (exit %d)\n", name, result.Status, result.ExitCode)
	if result.Status == "ok" && saveErr == nil {
		return 0
	}
	if result.ExitCode == 0 {
		return 1
	}
	return result.ExitCode
}

func hasRetries(m *manifest.Manifest) bool {
	for _, j := range m.Jobs {
		if j.Retries > 0 {
			return true
		}
	}
	return false
}

func readState(path string) state.State {
	st, err := state.Load(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: state unreadable; treating as empty: %v\n", err)
	}
	return st
}

func saveJob(dir, name string, job state.JobState) error {
	lock, err := state.LockUpdate(dir)
	if err != nil {
		return fmt.Errorf("state lock: %w", err)
	}
	defer lock.Close()
	path := filepath.Join(dir, "state.json")
	// Reload under the write lock to preserve updates from other jobs.
	st, err := state.Load(path)
	if err != nil {
		return fmt.Errorf("state read: %w", err)
	}
	st.Jobs[name] = job
	if err := state.Save(path, st); err != nil {
		return fmt.Errorf("state save: %w", err)
	}
	return nil
}

func retryPolicy(j manifest.Job, js state.JobState) schedule.Retry {
	return schedule.Retry{Limit: j.Retries, Count: js.RetryCount, After: j.RetryAfter, Failed: js.LastRunFailed()}
}

// guardSkipText tells a guard that said no from one that gave no answer.
func guardSkipText(err error) string {
	if err != nil {
		return fmt.Sprintf("skip (guard: %v)", err)
	}
	return "skip (guard)"
}

func guardSkip(js state.JobState, now time.Time) state.JobState {
	js.LastStatus = "guard-skip"
	js.LastGuardSkip = now.Format(time.RFC3339)
	return js
}

// blocked records a job kept from running by a missing requirement.
// LastBlocked marks the episode as announced; the next real run clears it.
func blocked(js state.JobState, now time.Time, announced bool) state.JobState {
	js.LastStatus = "blocked"
	if announced && js.LastBlocked == "" {
		js.LastBlocked = now.Format(time.RFC3339)
	}
	return js
}

func recordRun(j manifest.Job, js state.JobState, result runner.Result, started time.Time, last *time.Time) state.JobState {
	count := 0
	if j.Retries > 0 && result.Broken() && last != nil && js.LastRunFailed() {
		boundary := j.Schedule.NextPeriod(last.In(started.Location()))
		// Calendar runs belong to the period in which they complete. For
		// every: schedules, starting on time qualifies the attempt as a retry.
		if started.Before(boundary) && (j.Schedule.Kind == schedule.Every || result.Completed.Before(boundary)) {
			count = js.RetryCount
			if count < j.Retries {
				count++
			}
		}
	}
	format := time.RFC3339
	if j.Retries > 0 {
		format = time.RFC3339Nano
	}
	js.LastRun, js.LastStatus, js.LastExit = result.Completed.Format(format), result.Status, result.ExitCode
	js.RetryCount = count
	js.LastBlocked = ""
	return js
}

func normalizeFailure(result *runner.Result) {
	if result.Completed.IsZero() {
		result.Completed = time.Now()
		result.Status = "fail"
		result.ExitCode = 1
	}
}

func status(path string, out io.Writer) int {
	m, code := load(path)
	if code != 0 {
		return code
	}
	stateDir, err := state.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	st := readState(filepath.Join(stateDir, "state.json"))
	now := time.Now()
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tOWNER\tLAST RUN\tSTATUS\tEXIT\tNEXT DUE")
	for _, name := range names(m) {
		j := m.Jobs[name]
		js, ok := st.Jobs[name]
		var last *time.Time
		shown, statusText, exitText := "never", "-", "-"
		if ok && js.LastStatus == "blocked" {
			statusText = "blocked" // even before a first run
		}
		if ok && js.LastRun != "" {
			shown, statusText, exitText = js.LastRun, js.LastStatus, strconv.Itoa(js.LastExit)
			if t, err := time.Parse(time.RFC3339, js.LastRun); err == nil {
				local := t.Local()
				shown = local.Format(statusTimeFormat)
				last = &local
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", name, ownerText(j), shown, statusText, exitText, nextDueText(j, now, last, js, false))
	}
	_ = w.Flush()
	return entrypointErrors(m)
}

// statusTimeFormat renders local time with an explicit zone so both status
// columns read consistently (e.g. "2026-07-24 05:00 PDT").
const statusTimeFormat = "2006-01-02 15:04 MST"
const retryTimeFormat = "2006-01-02 15:04:05 MST"

func ownerText(j manifest.Job) string {
	if j.Owner == "" {
		return "-"
	}
	return j.Owner
}

func nextDueText(j manifest.Job, now time.Time, lastRun *time.Time, js state.JobState, onlyRetry bool) string {
	if !j.Enabled {
		if onlyRetry {
			return "-"
		}
		return "disabled"
	}
	next, retry := schedule.NextDue(j.Schedule, j.Window, now, lastRun, retryPolicy(j, js))
	if onlyRetry && !retry {
		return "-"
	}
	if retry {
		if !next.After(now) {
			return "now (retry)"
		}
		return next.Format(retryTimeFormat) + " (retry)"
	}
	if !next.After(now) {
		return "now"
	}
	return next.Format(statusTimeFormat)
}
