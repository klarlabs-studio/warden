package signing

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// First use races: two warden processes started together on a machine with
// no key yet (two worktrees' hooks, two watchers, parallel CI jobs sharing a
// config dir) both find no key. The key file was written with a truncating
// write, so one could read it empty or half-written and come up with no key
// at all, or both could generate and the later write replace the earlier,
// leaving a process signing with a key that exists nowhere. Every concurrent
// first Load must return the one key that ends up on disk.
func TestLoad_ConcurrentFirstUseAgreesOnOneKey(t *testing.T) {
	concurrentFirstUse(t)
}

// The same on a filesystem without hard links: the exclusive create leaves a
// moment in which the key file exists but is empty, which a reader waits out.
func TestLoad_ConcurrentFirstUseWithoutHardLinks(t *testing.T) {
	linkFile = func(string, string) error { return errors.ErrUnsupported }
	t.Cleanup(func() { linkFile = os.Link })
	concurrentFirstUse(t)
}

func concurrentFirstUse(t *testing.T) {
	t.Helper()
	for round := 0; round < 50; round++ {
		dir := filepath.Join(t.TempDir(), "warden")
		const n = 8
		var wg sync.WaitGroup
		start := make(chan struct{})
		fps := make([]string, n)
		errs := make([]error, n)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				s, err := Load(dir)
				if err == nil {
					fps[i] = s.Fingerprint()
				}
				errs[i] = err
			}(i)
		}
		close(start)
		wg.Wait()
		onDisk, err := Load(dir)
		if err != nil {
			t.Fatalf("round %d: the key on disk does not load: %v", round, err)
		}
		for i := 0; i < n; i++ {
			if errs[i] != nil {
				t.Fatalf("round %d: a concurrent first Load failed: %v", round, errs[i])
			}
			if fps[i] != onDisk.Fingerprint() {
				t.Fatalf("round %d: a concurrent first Load returned %s, but the key on disk is %s: that process signs with a key that exists nowhere",
					round, fps[i], onDisk.Fingerprint())
			}
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			names := []string{}
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Fatalf("round %d: the config dir must hold only the key, holds %v", round, names)
		}
	}
}
