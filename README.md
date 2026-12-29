# routines

Presence-gated scheduler for personal machine chores — jobs that should run
"the first time I'm active in the morning", not at a fixed wall-clock time on a
machine that might be asleep.

A short-lived dispatcher (`routines tick`) is invoked by a launchd user agent
(macOS) or systemd user timer (Linux) at login and on a coarse interval. Each
tick it reads a TOML manifest, decides which jobs are due (period + optional
time-of-day window + optional guard command), runs them, and exits. The
scheduler is deliberately dumb: jobs are opaque executables — shell one-liners,
headless AI-agent invocations, or launchers that detach long-running work — and
it never branches on what a job is; all variability lives inside the job,
behind one small contract.

## Install

Homebrew (macOS or Linux):

```bash
brew install ramsrib/tap/routines
```

Or from source, if you've cloned this repo to hack on it (requires Go):

```bash
make install        # builds to ~/.local/bin/routines (override with PREFIX=...)
```

The macOS binaries on GitHub and Homebrew are Developer ID signed and notarized by Apple.

On macOS, a job that needs Full Disk Access gets it through the `routines` binary. macOS ties
that grant to the binary's signature **and its path**, so keep both the same across upgrades.
Homebrew installs each version in a new directory, so a grant made to its copy doesn't carry over.
If your jobs need the grant, give it to a copy at a fixed path, and refresh that copy after each
upgrade:

```bash
install -m 755 "$(brew --prefix)/bin/routines" ~/.local/bin/routines
```

A plain Go build is ad-hoc signed and changes signature every build, so `make install` signs it
when you give it an identity (`ROUTINES_CODESIGN_IDENTITY`, or `ROUTINES_CODESIGN_KEYCHAIN` holding
a Developer ID or Apple Development certificate) and refuses to replace a certificate-signed binary
with an unsigned build (`FORCE=1` overrides). Details: `scripts/install.sh`.

Then point a trigger at it (see [Trigger setup](#trigger-setup)).

## Quickstart

```bash
mkdir -p ~/.config/routines
curl -fsSL https://raw.githubusercontent.com/ramsrib/routines/main/jobs.toml.example \
  -o ~/.config/routines/jobs.toml   # or cp jobs.toml.example from a clone; edit to taste

routines list             # what's registered
routines tick --dry-run   # what would run right now, and why/why not
routines run <name>       # run one job immediately (ignores schedule)
routines status           # last run / status / exit code / next due per job
```

## Manifest

Default location `~/.config/routines/jobs.toml` (override with `--manifest` or
`$ROUTINES_MANIFEST`). Symlinking it from a dotfiles repo is the intended
setup; relative `entrypoint` paths resolve against the symlink-resolved
manifest's directory, so job scripts can live next to it in the repo.

```toml
on_blocked = 'notify-me "$ROUTINE_MESSAGE"'  # optional `sh -c` hook when a job is blocked (see below)

on_failure = 'notify-me "$ROUTINE_NAME $ROUTINE_MESSAGE"'  # optional, when a job fails or times out
on_recovery = 'clear-alert "$ROUTINE_NAME"'  # optional, when it works again

[jobs.refresh-auth]
owner = "infra"                 # optional: project the job belongs to; shown in list/status, scheduler ignores
schedule = "daily"              # daily | every:<Go duration> | weekly:<weekday>
window = "05:00-12:00"          # optional: only fire inside this local-time window
cwd = "~"                       # optional working dir (default: manifest dir)
entrypoint = "jobs/refresh-auth"  # executable; relative to the manifest dir
guard = ""                      # optional `sh -c` command; non-zero exit → skip, retry next tick
timeout = "5m"                  # default 10m; also the limit for the guard
grace = "15s"                   # time to clean up after SIGTERM (default 10s)
retries = 2                     # extra attempts per period after a failure (default 0)
retry_after = "30m"             # minimum delay after a failed attempt (default 1h)
isolation = "host"              # host | podman | remote:<alias> — hint for the job, scheduler ignores
requires = []                   # needs, e.g. ["gui", "keychain"]; only "full_disk_access" is checked (see below)
enabled = true
```

`grace` and `retry_after` accept positive Go durations. At timeout, the
dispatcher sends SIGTERM to the job's process group and sends SIGKILL after
`grace` if processes remain. The log records the signals sent, and the result
is `timeout` with exit code 124 even if cleanup succeeds.

A guard still running at `timeout` is stopped the same way. That, a guard that
can't start, or one that exits 126 or 127 (a shell's codes for a command that
can't run or is missing) gave no answer: the job is skipped, and the tick prints
the reason. A manual `routines run` then exits 1; it exits 0 when the guard says
no with any other code. Where `sh` is dash, `command -v tool` exits 127 for a
missing tool, so write `command -v tool || exit 1`. What a guard prints is
discarded.

Stopping `routines` itself (Ctrl-C, or launchd unloading the agent) also stops
the job it is running, with the same grace. That run is not recorded, so the
job stays due, and `routines` exits with 128 plus the signal number.

A job started by another job with `routines run` is stopped along with it. The
outer job's `grace` is the limit for both. `ROUTINES_GROUPS_DIR` in a job's
environment is how the two find each other: pass it on.

Keys `routines` doesn't know are ignored with a warning. The hooks below
(`on_blocked`, `on_failure`, `on_recovery`) go above the first `[jobs.<name>]`
line: TOML makes anything after it part of that job.

With `retries` enabled, a failed or timed-out job can run again on the first
tick at or after `retry_after` from completion, within its window and before
the next period starts. A guard skip leaves the retry pending without using
an attempt. `routines status` and `routines list` show when a pending retry
can run. A success or a new period resets the retry budget. Daily and weekly
attempts belong to the calendar period in which they complete.

For `every:` schedules, both the regular interval and the retry delay start
again at the latest attempt's completion. A retry can run if its delay and
window allow it before the regular interval elapses. Once the interval
elapses, the next permitted run starts a new period, including when the two
times tie. For example, `every:1h` with `retries = 2` and the default
`retry_after = "1h"` gets zero extra attempts because the regular run wins
the tie.

A manual run still bypasses the schedule and window. A failed
manual run after a failure uses a retry slot if it belongs to the same period.
Ticks run one at a time per state directory. Manual runs can run alongside
a tick or invoke another job. Each job name can run only once at a time in
a state directory, even across different manifests.

### Requirements and `on_blocked`

`requires = ["full_disk_access"]` is checked on macOS before the job runs.
macOS decides Full Disk Access for the dispatcher process, and every job it
starts inherits that, so a job that reads Mail, Messages, Safari or other
protected data fails with "Operation not permitted" unless `routines` itself
holds the grant. When it doesn't, the job does not run: it is `blocked`,
`routines status` shows that, and the tick prints the binary to add under
System Settings > Privacy & Security > Full Disk Access. A blocked job stays
due and runs on the first tick after the grant. Other `requires` values are
documentation.

The manifest's top-level `on_blocked` is a `sh -c` command run once per
blocked episode, with `ROUTINE_NAME` and `ROUTINE_MESSAGE` in its environment;
a non-zero exit means the alert didn't go out, so the next tick tries again,
and the job's next real run ends the episode. Point it at whatever reaches
you: a push, a mail, a `terminal-notifier` call. The check runs before the
guard, so a guard that reads protected data can't hide a missing grant. A
manual `routines run` is judged on the terminal's own grant; it prints the
reason and leaves the job's state alone.

### Broken jobs: `on_failure` and `on_recovery`

A job that is killed at its timeout can't report it, so the manifest can. When
a job exits non-zero or times out, the top-level `on_failure` command runs once,
with `ROUTINE_NAME`, `ROUTINE_STATUS` (`fail` or `timeout`) and
`ROUTINE_MESSAGE` (the reason and the log path). Later failures stay quiet until
a good run, which runs `on_recovery` once and ends the episode (if that command
fails, the next good run tries it again, and new failures stay quiet until then). An `on_failure`
that exits non-zero is tried again on the next tick. Failures of a manual
`routines run` don't alert: you are looking at them.

Hooks run in the job's `cwd`, or in the manifest's directory if that is missing
or can't be entered.

Exit code **10** means "I ran to the end and have already reported what I
found". It shows as `reported` in `routines status`, and is neither retried nor
treated as a failure.

## The job contract

- Non-interactive; exit code = status (0 ok, 10 reported, anything else
  broken); stdout/stderr captured to
  `~/.config/routines/logs/<name>/<timestamp>.<number>.run.log` (last 10 kept;
  the number goes up by one with each run). A job may put files of its own there
  under any other name; they are its to clean up.
- Environment: `ROUTINE_NAME`, `ROUTINE_TRIGGER` (`launchd`/`manual`/...),
  `ROUTINE_SCRATCH` (fresh per-run dir), `ROUTINE_LOG_DIR`.
- Long work must detach itself (tmux, task queue, remote box) and return —
  the dispatcher stays short-lived.
- Interactive handoff is one-way: emit a reminder or park a resumable session,
  never block waiting for a human.

## Trigger setup

**macOS** — a launchd user agent with `RunAtLoad` + `StartInterval` (900s
works well; launchd coalesces a catch-up run after wake):

```xml
<key>ProgramArguments</key>
<array>
  <string>/Users/you/.local/bin/routines</string>
  <string>tick</string>
  <string>--trigger</string>
  <string>launchd</string>
</array>
<key>RunAtLoad</key><true/>
<key>StartInterval</key><integer>900</integer>
<key>ExitTimeOut</key><integer>30</integer>
```

`ExitTimeOut` is how long launchd waits for `routines` when the agent is
unloaded. Keep it above your longest `grace`. The default is up to the system
(5 seconds on macOS 27) and shorter than the default `grace`: launchd would kill
`routines` before a slow job has stopped, and that job would go on running by
itself.

**Upgrading:** an agent set up before the README had `ExitTimeOut` needs it too.
Add the key to its plist, then reload it when no job is running:

```bash
launchctl bootout gui/$(id -u)/<label>
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/<label>.plist
```

**Linux** — a systemd user timer (`OnStartupSec=1min`,
`OnUnitActiveSec=15min`, `Persistent=true`) invoking
`routines tick --trigger systemd`.

`tick` logs skipped or failed jobs and exits 0. If it can't do its work, because
the manifest is invalid or a lock or state update fails, `tick` reports the error
and exits nonzero. It also exits nonzero while an enabled job's `entrypoint` is
missing or not executable. That job fails when it is due, and the others run. If
its guard says no, it alerts once and stays due, so a script on an unmounted disk
runs when the disk is back. State (last runs, lock) lives in
`~/.local/state/routines/`.

## Security

Report a security problem privately, not in a public issue: see
[SECURITY.md](SECURITY.md).
