package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// A job may call `routines run`, and that dispatcher puts its own job in a
// process group of its own. Killing the outer job's group kills the inner
// dispatcher but not the inner job, so every dispatcher registers the group it
// runs: a file named after that group, holding the dispatcher's own group. The
// dispatcher keeps the file locked, so one left behind by a dispatcher that
// died never counts, even once its number belongs to another process.

// groupsEnv hands the outermost dispatcher's registry to the ones inside it,
// which may keep their state elsewhere.
const groupsEnv = "ROUTINES_GROUPS_DIR"

func groupsDir(stateDir string) string {
	if dir := os.Getenv(groupsEnv); dir != "" {
		return dir
	}
	dir := filepath.Join(stateDir, "groups")
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// registerGroup records that this process runs pgid, until release is called.
func registerGroup(groups string, pgid int) (release func(), err error) {
	if err := os.MkdirAll(groups, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(groups, strconv.Itoa(pgid))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := fmt.Fprint(f, syscall.Getpgrp()); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = os.Remove(path)
		f.Close()
	}, nil
}

// nestedGroups lists the groups run by dispatchers inside pgid, at any depth.
// A dispatcher that left pgid (detached work) is not among them.
func nestedGroups(groups string, pgid int) []int {
	entries, err := os.ReadDir(groups)
	if err != nil {
		return nil
	}
	startedBy := map[int][]int{}
	for _, e := range entries {
		group, err := strconv.Atoi(e.Name())
		if err != nil || group <= 1 {
			continue
		}
		if by, ok := liveDispatcher(filepath.Join(groups, e.Name())); ok {
			startedBy[by] = append(startedBy[by], group)
		}
	}
	var nested []int
	for next := []int{pgid}; len(next) > 0; next = next[1:] {
		inner := startedBy[next[0]]
		delete(startedBy, next[0])
		nested = append(nested, inner...)
		next = append(next, inner...)
	}
	return nested
}

// liveDispatcher reads the group of the dispatcher that registered path, if it
// is still running.
func liveDispatcher(path string) (int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != syscall.EWOULDBLOCK {
		return 0, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	by, err := strconv.Atoi(string(b))
	return by, err == nil
}
