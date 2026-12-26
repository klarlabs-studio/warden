//go:build unix

package existinghook

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hook")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// git's environment as git gave it, without warden's variables and without
// anything added; git's arguments and stdin unchanged, odd bytes included.
func TestRun_SeesWhatGitGave(t *testing.T) {
	var out strings.Builder
	h := Hook{
		Name: domain.PrePush,
		Path: script(t, `printf '%s|' "$@"; cat; env | grep -v -e '^PWD=' -e '^SHLVL=' -e '^_=' -e '^OLDPWD=' | sort`),
		Args: []string{"origin", "https://example.test/a b;$(x)"},
		Env: []string{"PATH=/usr/bin:/bin", "GIT_DIR=/r/.git", "GIT_INDEX_FILE=/r/i", "MY_WARDEN_NOTE=kept",
			"WARDEN_CONFIG_DIR=/secret", "WARDEN_ALLOW_DISCARD=1", "WARDEN_ANYTHING=x"},
		Stdout: &out,
	}
	if err := h.Run(t.Context(), "refs/heads/a 1 refs/heads/a 0\n"); err != nil {
		t.Fatal(err)
	}
	want := "origin|https://example.test/a b;$(x)|refs/heads/a 1 refs/heads/a 0\n" +
		"GIT_DIR=/r/.git\nGIT_INDEX_FILE=/r/i\nMY_WARDEN_NOTE=kept\nPATH=/usr/bin:/bin\n"
	if out.String() != want {
		t.Errorf("saw\n%s\nwant\n%s", out.String(), want)
	}
}

func TestRun_NamesTheFailure(t *testing.T) {
	path := script(t, "exit 7\n")
	err := Hook{Name: domain.PrePush, Path: path}.Run(t.Context(), "")
	if err == nil || !strings.Contains(err.Error(), "existing pre-push hook") || !strings.Contains(err.Error(), "exit 7") {
		t.Errorf("err = %v", err)
	}
	// Checked again before every run, not only when it was kept.
	if err := os.Chmod(path, 0o722); err != nil {
		t.Fatal(err)
	}
	if err := (Hook{Name: domain.PrePush, Path: path}).Run(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
		t.Errorf("err = %v", err)
	}
}

// A cancel ends the hook and what it started, also when it does not listen
// to a polite request.
func TestRun_CancelEndsTheWholeGroup(t *testing.T) {
	dir := t.TempDir()
	up, late := filepath.Join(dir, "up"), filepath.Join(dir, "late")
	h := Hook{Name: domain.PrePush, Env: os.Environ(), Path: script(t, "(trap '' TERM; sleep 2; echo x > '"+late+"') &\n: > '"+up+"'\nwait\n")}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for {
			if _, err := os.Stat(up); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if foreground() {
		t.Skip("run from a terminal, where the terminal ends the group; the e2e suite covers that")
	}
	if err := h.Run(ctx, ""); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("err = %v", err)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(late); !os.IsNotExist(err) {
		t.Error("a child outlived the cancel")
	}
}

func TestRun_NotStartedWhenAlreadyCancelled(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "ran")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := (Hook{Name: domain.PrePush, Path: script(t, ": > '"+mark+"'\n")}).Run(ctx, ""); err == nil {
		t.Error("a cancelled run must fail")
	}
	if _, err := os.Stat(mark); !os.IsNotExist(err) {
		t.Error("the hook ran")
	}
}
