package runner

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"syscall"
	"testing"
)

func TestNestedGroups(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	if err := os.MkdirAll(groupsDir(stateDir), 0700); err != nil {
		t.Fatal(err)
	}
	register := func(group, by int, live bool) {
		t.Helper()
		path := filepath.Join(groupsDir(stateDir), strconv.Itoa(group))
		if err := os.WriteFile(path, []byte(strconv.Itoa(by)), 0600); err != nil {
			t.Fatal(err)
		}
		if !live {
			return
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
	}
	register(100, 50, true)   // the job being stopped
	register(200, 100, true)  // started inside it
	register(300, 200, true)  // and one level deeper
	register(400, 100, false) // left behind by a dispatcher that died
	register(500, 60, true)   // someone else's job
	if got, want := nestedGroups(stateDir, 100), []int{200, 300}; !reflect.DeepEqual(got, want) {
		t.Errorf("nestedGroups()=%v, want %v", got, want)
	}

	release, err := registerGroup(stateDir, 700)
	if err != nil {
		t.Fatal(err)
	}
	if got := nestedGroups(stateDir, syscall.Getpgrp()); !reflect.DeepEqual(got, []int{700}) {
		t.Errorf("a registered group should be found, got %v", got)
	}
	release()
	if got := nestedGroups(stateDir, syscall.Getpgrp()); got != nil {
		t.Errorf("a released group should be gone, got %v", got)
	}
}
