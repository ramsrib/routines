package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ramsrib/routines/internal/manifest"
)

func TestMissingFullDiskAccess(t *testing.T) {
	dir := t.TempDir()
	readable := filepath.Join(dir, "readable")
	refused := filepath.Join(dir, "refused")
	if err := os.WriteFile(readable, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(refused, nil, 0); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root opens mode-0 files")
	}
	orig := FullDiskAccessProbe
	t.Cleanup(func() { FullDiskAccessProbe = orig })
	fda := manifest.Job{Requires: []string{"keychain", FullDiskAccess}}
	for _, tt := range []struct {
		name, probe string
		job         manifest.Job
		wantMissing bool
	}{
		{"granted", readable, fda, false},
		{"refused", refused, fda, true},
		{"probe absent proves nothing", filepath.Join(dir, "absent"), fda, false},
		{"not applicable on this OS", "", fda, false},
		{"not required", refused, manifest.Job{Requires: []string{"keychain", "gui"}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			FullDiskAccessProbe = func() string { return tt.probe }
			got := Missing(tt.job)
			if (len(got) > 0) != tt.wantMissing {
				t.Fatalf("Missing = %q, want missing=%t", got, tt.wantMissing)
			}
			if tt.wantMissing && !strings.Contains(got[0], "Full Disk Access") {
				t.Errorf("message does not say what to grant: %q", got[0])
			}
		})
	}
}
