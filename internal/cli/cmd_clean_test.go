package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/infrastructure/buildcache"
	"go.klarlabs.de/warden/internal/infrastructure/steplogs"
	"go.klarlabs.de/warden/internal/infrastructure/steps"
)

// repoBuildCache makes a repository, chdirs into it, and fills its build
// cache with size bytes. It returns the cache directory.
func repoBuildCache(t *testing.T, size int) string {
	t.Helper()
	repoWithConfig(t, "")
	svc, err := newService(autoApprover{})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := svc.BuildCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if size > 0 {
		if err := os.MkdirAll(filepath.Join(dir, "cargo-target"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cargo-target", "lib.rlib"), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// stubLegacy replaces the engine-facing container removal for one test.
func stubLegacy(t *testing.T, results []steps.LegacyContainerResult) {
	t.Helper()
	orig := removeLegacyContainers
	removeLegacyContainers = func(context.Context) []steps.LegacyContainerResult { return results }
	t.Cleanup(func() { removeLegacyContainers = orig })
}

func TestCmdClean_BuildCache(t *testing.T) {
	t.Run("removes the cache, then finds it empty", func(t *testing.T) {
		dir := repoBuildCache(t, 2048)
		code, out, errb := run("clean")
		if code != 0 || !strings.Contains(out, "removed build cache") || !strings.Contains(out, "2.0 KiB") {
			t.Fatalf("clean: code=%d out=%q err=%q", code, out, errb)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("cache still present after clean: %v", err)
		}
		code, out, _ = run("clean")
		if code != 0 || !strings.Contains(out, "already empty") {
			t.Errorf("second clean: code=%d out=%q", code, out)
		}
	})
	t.Run("a busy cache is kept and exits with the contention code", func(t *testing.T) {
		dir := repoBuildCache(t, 2048)
		held, _, err := buildcache.Hold(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Release()
		code, out, errb := run("clean")
		if code != exitContention || !strings.Contains(errb, "in use") || out != "" {
			t.Fatalf("clean: code=%d out=%q err=%q", code, out, errb)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("a busy cache was removed: %v", err)
		}
	})
	t.Run("invocation errors", func(t *testing.T) {
		repoBuildCache(t, 0)
		if code, _, errb := run("clean", "now"); code != 2 || !strings.Contains(errb, "positional") {
			t.Errorf("extra arg: code=%d err=%q", code, errb)
		}
		if code, _, _ := run("clean", "--bogus"); code != 2 {
			t.Errorf("unknown flag: code=%d", code)
		}
	})
	t.Run("outside a repository", func(t *testing.T) {
		t.Chdir(t.TempDir())
		if code, _, errb := run("clean"); code != 1 || errb == "" {
			t.Errorf("outside a repo: code=%d err=%q", code, errb)
		}
	})
}

func TestCmdClean_LegacyContainers(t *testing.T) {
	tests := []struct {
		name     string
		results  []steps.LegacyContainerResult
		wantCode int
		wantOut  []string
		wantErr  []string
	}{
		{
			name:    "no engine",
			wantOut: []string{"no container engine installed"},
		},
		{
			name:    "nothing to remove",
			results: []steps.LegacyContainerResult{{Engine: "docker"}},
			wantOut: []string{"docker: no legacy warden containers"},
		},
		{
			name:    "removed",
			results: []steps.LegacyContainerResult{{Engine: "docker", Removed: []string{"warden-a", "warden-b"}}},
			wantOut: []string{"docker: removed 2 legacy container(s): warden-a, warden-b"},
		},
		{
			name:    "an engine that is down is skipped, not a failure",
			results: []steps.LegacyContainerResult{{Engine: "podman", Err: errors.New("no socket")}, {Engine: "apple", Removed: []string{"warden-c"}}},
			wantOut: []string{"apple: removed 1"},
			wantErr: []string{"podman: could not list containers (no socket); skipped"},
		},
		{
			name:     "a refused removal fails",
			results:  []steps.LegacyContainerResult{{Engine: "docker", Removed: []string{"warden-a"}, Failed: []string{"warden-b"}}},
			wantCode: 1,
			wantOut:  []string{"docker: removed 1"},
			wantErr:  []string{"docker: could not remove warden-b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoBuildCache(t, 0)
			stubLegacy(t, tt.results)
			code, out, errb := run("clean", "--legacy-containers")
			if code != tt.wantCode {
				t.Errorf("code = %d, want %d (out=%q err=%q)", code, tt.wantCode, out, errb)
			}
			if !strings.Contains(out, "build cache") {
				t.Errorf("the build cache is cleaned too: out=%q", out)
			}
			for _, w := range tt.wantOut {
				if !strings.Contains(out, w) {
					t.Errorf("stdout %q lacks %q", out, w)
				}
			}
			for _, w := range tt.wantErr {
				if !strings.Contains(errb, w) {
					t.Errorf("stderr %q lacks %q", errb, w)
				}
			}
		})
	}
	t.Run("a busy cache keeps its exit code", func(t *testing.T) {
		dir := repoBuildCache(t, 10)
		held, _, err := buildcache.Hold(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Release()
		stubLegacy(t, []steps.LegacyContainerResult{{Engine: "docker", Failed: []string{"warden-b"}}})
		if code, _, _ := run("clean", "--legacy-containers"); code != exitContention {
			t.Errorf("code = %d, want %d", code, exitContention)
		}
	})
}

func TestBuildCacheLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "build-cache")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), make([]byte, 1536), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		max  string
		want []string
	}{
		{name: "default bound", max: "", want: []string{"1.5 KiB of a 5.0 GiB bound", buildcache.EnvMax, dir, "warden clean"}},
		{name: "override", max: "500MiB", want: []string{"of a 500.0 MiB bound"}},
		{name: "unbounded", max: "0", want: []string{"unbounded (" + buildcache.EnvMax + "=0)"}},
		{name: "unreadable bound", max: "huge", want: []string{"never trimmed", buildcache.EnvMax}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := buildCacheLine(dir, func(k string) string {
				if k == buildcache.EnvMax {
					return tt.max
				}
				return ""
			})
			for _, w := range tt.want {
				if !strings.Contains(line, w) {
					t.Errorf("line %q lacks %q", line, w)
				}
			}
		})
	}
	if line := buildCacheLine(filepath.Join(t.TempDir(), "missing"), func(string) string { return "" }); !strings.Contains(line, "0 B of") {
		t.Errorf("a missing cache should read as empty: %q", line)
	}
}

func TestCmdStatus_ShowsBuildCache(t *testing.T) {
	t.Setenv(buildcache.EnvMax, "")
	repoBuildCache(t, 100)
	code, out, errb := run("status")
	if code != 0 || !strings.Contains(out, "build cache: 100 B of a 5.0 GiB bound") {
		t.Errorf("status: code=%d out=%q err=%q", code, out, errb)
	}
}

// #584: the bound is not this worktree's alone.
func TestBuildCacheLine_SharedBound(t *testing.T) {
	gitDir := t.TempDir()
	for _, dir := range []string{gitDir, filepath.Join(gitDir, "worktrees", "a")} {
		if err := os.MkdirAll(application.BuildCacheDir(dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(application.BuildCacheDir(filepath.Join(gitDir, "worktrees", "a")), "f")
	if err := os.WriteFile(other, make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bound := range []string{"", "0", "huge"} {
		line := buildCacheLine(application.BuildCacheDir(gitDir), func(string) string { return bound })
		if !strings.HasPrefix(line, "0 B") || !strings.Contains(line, "all build caches of this repository: 2.0 KiB in 2") {
			t.Errorf("bound %q: line %q does not give the total", bound, line)
		}
	}
	if line := buildCacheLine(application.BuildCacheDir(gitDir), func(string) string { return "" }); !strings.Contains(line, "5.0 GiB bound for all of this repository") {
		t.Errorf("line %q does not say that the bound is shared", line)
	}
}

// #584: --all covers every worktree, also from within another one.
func TestCmdClean_All(t *testing.T) {
	// setup is a repository with a cache in its own checkout and in two linked
	// worktrees; the folder of the second one is gone.
	setup := func(t *testing.T) (own string, linked []string) {
		own = repoBuildCache(t, 1024)
		for i, name := range []string{"one", "gone"} {
			folder := filepath.Join(t.TempDir(), name)
			if out, err := exec.Command("git", "worktree", "add", "-q", "--detach", folder).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			dir := filepath.Join(filepath.Dir(filepath.Dir(own)), "worktrees", name, "warden", "build-cache")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "f"), make([]byte, 2048*(i+1)), 0o600); err != nil {
				t.Fatal(err)
			}
			linked = append(linked, dir)
			if name == "gone" {
				if err := os.RemoveAll(folder); err != nil {
					t.Fatal(err)
				}
			}
		}
		return own, linked
	}
	there := func(dir string) bool { _, err := os.Stat(dir); return err == nil }

	t.Run("the dry run lists and removes nothing", func(t *testing.T) {
		own, linked := setup(t)
		code, out, errb := run("clean", "--all", "--dry-run")
		if code != 0 || errb != "" {
			t.Fatalf("code=%d err=%q", code, errb)
		}
		for _, want := range []string{"1.0 KiB", "2.0 KiB", "4.0 KiB", "gone (this folder is gone)", "last use unknown", "would remove up to 3 build cache(s), 7.0 KiB", "one that a run is using stays"} {
			if !strings.Contains(out, want) {
				t.Errorf("no %q in\n%s", want, out)
			}
		}
		if !there(own) || !there(linked[0]) || !there(linked[1]) {
			t.Error("the dry run removed a cache")
		}
	})
	t.Run("removes all, finishes an interrupted deletion, then finds none", func(t *testing.T) {
		own, linked := setup(t)
		if err := os.Rename(linked[0], linked[0]+".removing"); err != nil {
			t.Fatal(err)
		}
		code, out, errb := run("clean", "--all")
		if code != 0 || errb != "" || !strings.Contains(out, "removed 3 of 3 build cache(s) of this repository, 7.0 KiB") {
			t.Fatalf("code=%d out=%q err=%q", code, out, errb)
		}
		if there(own) || there(linked[0]) || there(linked[0]+".removing") || there(linked[1]) {
			t.Error("a cache is still there")
		}
		if code, out, _ := run("clean", "--all"); code != 0 || !strings.Contains(out, "no build cache") {
			t.Errorf("again: code=%d out=%q", code, out)
		}
	})
	t.Run("one in use stays, the rest goes", func(t *testing.T) {
		own, linked := setup(t)
		held, _, err := buildcache.Hold(linked[0])
		if err != nil {
			t.Fatal(err)
		}
		defer held.Release()
		code, out, errb := run("clean", "--all")
		if code != exitContention || !strings.Contains(errb, "in use") || !strings.Contains(out, "removed 2 of 3") {
			t.Fatalf("code=%d out=%q err=%q", code, out, errb)
		}
		if there(own) || !there(linked[0]) || there(linked[1]) {
			t.Error("the wrong caches are left")
		}
	})
	t.Run("a cache that cannot be measured, and a list that cannot be read", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs a folder that cannot be read")
		}
		own, linked := setup(t)
		lock := func(dir string) {
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		}
		lock(linked[0])
		_, out, _ := run("clean", "--all", "--dry-run")
		_, status, _ := run("status")
		for name, text := range map[string]string{"dry run": out, "status": status} {
			if !strings.Contains(text, "at least 5.0 KiB (1 could not be measured)") {
				t.Errorf("%s: no word that the total is incomplete:\n%s", name, text)
			}
		}
		if err := os.Chmod(own, 0); err != nil {
			t.Fatal(err)
		}
		if _, status, _ := run("status"); !strings.Contains(status, "unreadable") || !strings.Contains(status, "at least 4.0 KiB (2 could not be measured)") {
			t.Errorf("this worktree's own cache hides the others:\n%s", status)
		}
		if err := os.Chmod(own, 0o700); err != nil {
			t.Fatal(err)
		}
		lock(filepath.Join(filepath.Dir(filepath.Dir(own)), "worktrees"))
		code, out, _ := run("clean", "--all", "--dry-run")
		_, status, _ = run("status")
		if code == 0 || !strings.Contains(out, "at least 1.0 KiB") || !strings.Contains(out, "list of worktrees") || !strings.Contains(status, "list of worktrees") {
			t.Errorf("dry run: code=%d\n%s\nstatus:\n%s", code, out, status)
		}
		code, out, errb := run("clean", "--all")
		if code == 0 || code == exitContention || there(own) || !strings.Contains(out, "removed 1") || !strings.Contains(errb, "incomplete") {
			t.Errorf("clean: code=%d out=%q err=%q", code, out, errb)
		}
	})
	t.Run("a cache that cannot be reached is not empty", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs a folder that cannot be read")
		}
		own, _ := setup(t)
		if err := os.Chmod(filepath.Dir(own), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(own), 0o700) })
		if _, status, _ := run("status"); !strings.Contains(status, "build cache: size unknown") {
			t.Errorf("status:\n%s", status)
		}
	})
	t.Run("a path cannot add lines or colors to the list", func(t *testing.T) {
		_, linked := setup(t)
		gitdir := filepath.Join(filepath.Dir(filepath.Dir(linked[0])), "gitdir")
		if err := os.WriteFile(gitdir, []byte("/x\nall is well\x1b[2J/.git\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, out, _ := run("clean", "--all", "--dry-run"); strings.Contains(out, "\nall is well") || strings.Contains(out, "\x1b") {
			t.Errorf("printed as it is: %q", out)
		}
	})
	t.Run("without --all only this one goes", func(t *testing.T) {
		own, linked := setup(t)
		if code, _, errb := run("clean"); code != 0 || there(own) || !there(linked[0]) || !there(linked[1]) {
			t.Errorf("code=%d err=%q", code, errb)
		}
	})
	t.Run("invocation", func(t *testing.T) {
		repoBuildCache(t, 0)
		for _, args := range [][]string{{"clean", "--dry-run"}, {"clean", "--all", "--dry-run", "--legacy-containers"}} {
			if code, _, _ := run(args...); code != 2 {
				t.Errorf("%v: code %d, want 2", args, code)
			}
		}
	})
}

// #531: `warden clean` removes the kept output of failed steps.
func TestCmdClean_StepLogs(t *testing.T) {
	repoBuildCache(t, 0)
	svc, err := newService(autoApprover{})
	if err != nil {
		t.Fatal(err)
	}
	gitDir, err := svc.GitDir()
	if err != nil {
		t.Fatal(err)
	}
	sink, err := steplogs.Store{}.ForRun(gitDir, "run_20261223T190000.000000000")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Keep("test", []byte("out")); err != nil {
		t.Fatal(err)
	}
	_ = sink.Close()

	// While a gate holds the cache, the logs stay too: a run may be writing.
	cacheDir, err := svc.BuildCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	held, _, err := buildcache.Hold(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	code, _, errb := run("clean")
	held.Release()
	if code != exitContention || !strings.Contains(errb, "step logs") || !strings.Contains(errb, "in use") {
		t.Fatalf("busy clean: code=%d err=%q", code, errb)
	}
	if _, err := os.Stat(steplogs.Dir(gitDir)); err != nil {
		t.Fatalf("step logs removed while a gate ran: %v", err)
	}

	code, out, errb := run("clean")
	if code != 0 || !strings.Contains(out, "removed step logs") {
		t.Fatalf("clean: code=%d out=%q err=%q", code, out, errb)
	}
	if _, err := os.Stat(steplogs.Dir(gitDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("step logs survived clean: %v", err)
	}
	if code, out, _ := run("clean"); code != 0 || strings.Contains(out, "step logs") {
		t.Errorf("second clean: code=%d out=%q", code, out)
	}
}
