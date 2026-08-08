package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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
		return list(*manifestPath)
	case "status":
		if len(args) != 1 {
			usage()
			return 2
		}
		return status(*manifestPath)
	case "tick":
		return tick(*manifestPath, configDir, args[1:])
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
	return m, 0
}
func names(m *manifest.Manifest) []string {
	out := make([]string, 0, len(m.Jobs))
	for name := range m.Jobs {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func list(path string) int {
	m, code := load(path)
	if code != 0 {
		return code
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tOWNER\tSCHEDULE\tWINDOW\tENABLED\tENTRYPOINT")
	for _, name := range names(m) {
		j := m.Jobs[name]
		window := j.WindowText
		if window == "" {
			window = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%t\t%s\n", name, ownerText(j), j.ScheduleText, window, j.Enabled, j.Entrypoint)
	}
	_ = w.Flush()
	return 0
}

func tick(path, configDir string, args []string) int {
	fs := flag.NewFlagSet("tick", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dry := fs.Bool("dry-run", false, "print decisions only")
	trigger := fs.String("trigger", "manual", "trigger label")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		if err == nil {
			fs.Usage()
		}
		return 0
	}
	m, err := manifest.Load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 0
	}
	stateDir, err := state.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 0
	}
	lock, acquired, err := state.TryLock(stateDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 0
	}
	if !acquired {
		fmt.Println("another tick is running")
		return 0
	}
	defer lock.Close()
	statePath := filepath.Join(stateDir, "state.json")
	st, err := state.Load(statePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: state unreadable; treating as empty: %v\n", err)
	}
	now := time.Now()
	fmt.Printf("tick %s (trigger=%s)\n", now.Format(time.RFC3339), *trigger)
	changed := false
	for _, name := range names(m) {
		j := m.Jobs[name]
		if !j.Enabled {
			fmt.Printf("%s: skip (disabled)\n", name)
			continue
		}
		js := st.Jobs[name]
		last, parseErr := state.ParseRun(js.LastRun)
		if parseErr != nil {
			fmt.Fprintf(os.Stderr, "warning: job %q state: %v\n", name, parseErr)
			last = nil
		}
		due, reason := schedule.Due(j.Schedule, j.Window, now, last)
		if !due {
			fmt.Printf("%s: skip (%s)\n", name, reason)
			continue
		}
		if *dry {
			fmt.Printf("%s: run\n", name)
			continue
		}
		if !runner.Guard(j) {
			fmt.Printf("%s: skip (guard)\n", name)
			js.LastStatus = "guard-skip"
			js.LastGuardSkip = now.Format(time.RFC3339)
			st.Jobs[name] = js
			changed = true
			continue
		}
		fmt.Printf("%s: run\n", name)
		result, runErr := runner.Run(j, *trigger, configDir, stateDir, now)
		if runErr != nil {
			fmt.Fprintf(os.Stderr, "job %q: %v\n", name, runErr)
		}
		normalizeFailure(&result)
		js.LastRun = result.Completed.Format(time.RFC3339)
		js.LastStatus = result.Status
		js.LastExit = result.ExitCode
		st.Jobs[name] = js
		changed = true
	}
	if changed {
		if err := state.Save(statePath, st); err != nil {
			fmt.Fprintf(os.Stderr, "state save: %v\n", err)
		}
	}
	return 0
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
	if !*force && !runner.Guard(j) {
		fmt.Printf("%s: skip (guard)\n", name)
		statePath := filepath.Join(stateDir, "state.json")
		st, loadErr := state.Load(statePath)
		if loadErr != nil {
			fmt.Fprintf(os.Stderr, "warning: state unreadable; treating as empty: %v\n", loadErr)
		}
		js := st.Jobs[name]
		js.LastStatus = "guard-skip"
		js.LastGuardSkip = time.Now().Format(time.RFC3339)
		st.Jobs[name] = js
		if saveErr := state.Save(statePath, st); saveErr != nil {
			fmt.Fprintf(os.Stderr, "state save: %v\n", saveErr)
		}
		return 0
	}
	now := time.Now()
	result, err := runner.Run(j, "manual", configDir, stateDir, now)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	normalizeFailure(&result)
	statePath := filepath.Join(stateDir, "state.json")
	st, loadErr := state.Load(statePath)
	if loadErr != nil {
		fmt.Fprintf(os.Stderr, "warning: state unreadable; treating as empty: %v\n", loadErr)
	}
	js := st.Jobs[name]
	js.LastRun = result.Completed.Format(time.RFC3339)
	js.LastStatus = result.Status
	js.LastExit = result.ExitCode
	st.Jobs[name] = js
	if saveErr := state.Save(statePath, st); saveErr != nil {
		fmt.Fprintf(os.Stderr, "state save: %v\n", saveErr)
	}
	fmt.Printf("%s: %s (exit %d)\n", name, result.Status, result.ExitCode)
	if result.Status == "ok" {
		return 0
	}
	if result.ExitCode == 0 {
		return 1
	}
	return result.ExitCode
}

func normalizeFailure(result *runner.Result) {
	if result.Completed.IsZero() {
		result.Completed = time.Now()
		result.Status = "fail"
		result.ExitCode = 1
	}
}

func status(path string) int {
	m, code := load(path)
	if code != 0 {
		return code
	}
	stateDir, err := state.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	st, err := state.Load(filepath.Join(stateDir, "state.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: state unreadable; treating as empty: %v\n", err)
	}
	now := time.Now()
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tOWNER\tLAST RUN\tSTATUS\tEXIT\tNEXT DUE")
	for _, name := range names(m) {
		j := m.Jobs[name]
		js, ok := st.Jobs[name]
		var last *time.Time
		shown, statusText, exitText := "never", "-", "-"
		if ok && js.LastRun != "" {
			shown, statusText, exitText = js.LastRun, js.LastStatus, strconv.Itoa(js.LastExit)
			if t, err := time.Parse(time.RFC3339, js.LastRun); err == nil {
				local := t.Local()
				shown = local.Format(statusTimeFormat)
				last = &local
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", name, ownerText(j), shown, statusText, exitText, nextDueText(j, now, last))
	}
	_ = w.Flush()
	return 0
}

// statusTimeFormat renders local time with an explicit zone so both status
// columns read consistently (e.g. "2026-07-24 05:00 PDT").
const statusTimeFormat = "2006-01-02 15:04 MST"

func ownerText(j manifest.Job) string {
	if j.Owner == "" {
		return "-"
	}
	return j.Owner
}

func nextDueText(j manifest.Job, now time.Time, lastRun *time.Time) string {
	if !j.Enabled {
		return "disabled"
	}
	next := schedule.NextDue(j.Schedule, j.Window, now, lastRun)
	if !next.After(now) {
		return "now"
	}
	return next.Format(statusTimeFormat)
}
