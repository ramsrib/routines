package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ramsrib/routines/internal/manifest"
)

// FullDiskAccess is the one `requires` value the dispatcher enforces. Every
// other value stays documentation.
const FullDiskAccess = "full_disk_access"

// FullDiskAccessProbe returns a file that only a process with Full Disk Access
// can open, or "" where the requirement does not apply. Tests replace it. The
// system TCC database exists on every macOS since 10.14; the per-user one does
// not.
var FullDiskAccessProbe = func() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	return "/Library/Application Support/com.apple.TCC/TCC.db"
}

// Missing explains each enforced requirement of job that this process lacks.
// macOS judges Full Disk Access for the dispatcher process, and every job it
// starts inherits that verdict, so checking here predicts what the job sees.
func Missing(job manifest.Job) []string {
	var missing []string
	for _, req := range job.Requires {
		if req == FullDiskAccess && !hasFullDiskAccess() {
			missing = append(missing, fmt.Sprintf(
				"needs %s: grant it to %s in System Settings > Privacy & Security > Full Disk Access",
				FullDiskAccess, executable()))
		}
	}
	return missing
}

func hasFullDiskAccess() bool {
	probe := FullDiskAccessProbe()
	if probe == "" {
		return true
	}
	f, err := os.Open(probe)
	if err == nil {
		f.Close()
		return true
	}
	// Only a refusal proves the grant is missing; a missing probe file proves nothing.
	return !errors.Is(err, os.ErrPermission)
}

func executable() string {
	exe, err := os.Executable()
	if err != nil {
		return "the routines binary"
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved
	}
	return exe
}
