//go:build unix

package userconfig

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What is refused must not be read like a file: a pipe that nobody writes to
// kept the push waiting for ever. Nobody can say what is in it, so it may name
// a queue.
func TestLoad_RefusesAPipeWithoutWaiting(t *testing.T) {
	for name, link := range map[string]bool{"a pipe": false, "a symlink to a pipe": true} {
		t.Run(name, func(t *testing.T) {
			dir := userDir(t)
			path := filepath.Join(dir, FileName)
			pipe := path
			if link {
				pipe = filepath.Join(userDir(t), "pipe")
				if err := os.Symlink(pipe, path); err != nil {
					t.Fatal(err)
				}
			}
			if err := syscall.Mkfifo(pipe, 0o600); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := Load(dir); done <- err }()
			select {
			case err := <-done:
				if err == nil || !MayNameQueue(err) {
					t.Errorf("err %v, may name a queue %v; want refused, and yes", err, MayNameQueue(err))
				}
				if Fix(err) != fixNoFile {
					t.Errorf("fix %q: copying a pipe would wait too", Fix(err))
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Load waits for somebody to write into the pipe")
			}
		})
	}
}

// A refused file is read up to a limit. Beyond it nobody has looked, so it may
// name a queue.
func TestMayNameQueue_LargeFile(t *testing.T) {
	for size, want := range map[int]bool{peekLimit: false, peekLimit + 1: true} {
		dir := userDir(t)
		write(t, dir, strings.Repeat("#", size))
		if err := os.Chmod(filepath.Join(dir, FileName), 0o620); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil || MayNameQueue(err) != want {
			t.Errorf("%d bytes: err %v, may name a queue %v, want refused and %v", size, err, MayNameQueue(err), want)
		}
	}
}

// The advised command works for a path with a quote in it.
func TestFix_QuotesThePath(t *testing.T) {
	dir := filepath.Join(userDir(t), "Pat's settings")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "pre_push_prefix: [q]\n")
	if err := os.Chmod(filepath.Join(dir, FileName), 0o620); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir)
	if out, err := exec.Command("sh", "-c", Fix(err)).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := Load(dir); err != nil {
		t.Errorf("after the advised command: %v", err)
	}
}

// A config.yaml that is there but cannot be read, or cannot be ruled out, may
// name a queue. Beside it: TestLoad_ADirectoryThatCannotExistHasNoSettings,
// where there is none for certain.
func TestLoad_WhatCannotBeReadMayNameAQueue(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	locked := func(t *testing.T, path string) {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
	}
	for name, prepare := range map[string]func(t *testing.T, dir, path string){
		"no permission for the folder": func(t *testing.T, dir, _ string) {
			write(t, dir, "history: false\n")
			locked(t, dir)
		},
		"no permission for the file": func(t *testing.T, dir, path string) {
			write(t, dir, "history: false\n")
			locked(t, path)
		},
		"a dangling link": func(t *testing.T, dir, path string) {
			if err := os.Symlink(filepath.Join(dir, "nothing"), path); err != nil {
				t.Fatal(err)
			}
		},
		"a link to itself": func(t *testing.T, _, path string) {
			if err := os.Symlink(path, path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := userDir(t)
			prepare(t, dir, filepath.Join(dir, FileName))
			if _, err := Load(dir); err == nil || !MayNameQueue(err) {
				t.Errorf("err %v, may name a queue %v; want refused, and yes", err, MayNameQueue(err))
			}
		})
	}
}

// The advice for a symlink copies what it leads to into place. Before that,
// nobody else may be able to write the folder or that file.
func TestFix_ASymlinkIsRepairedLast(t *testing.T) {
	setup := func(t *testing.T) (dir, target string) {
		dir, target = userDir(t), filepath.Join(userDir(t), "dotfile.yaml")
		if err := os.WriteFile(target, []byte("pre_push_prefix: [q]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, FileName)); err != nil {
			t.Fatal(err)
		}
		return dir, target
	}
	for name, open := range map[string]func(dir, target string) string{
		"others can write the folder": func(dir, _ string) string { return dir },
		"others can write the file":   func(_, target string) string { return target },
		"others can write its folder": func(_, target string) string { return filepath.Dir(target) },
	} {
		t.Run(name, func(t *testing.T) {
			dir, target := setup(t)
			shared := open(dir, target)
			mode := os.FileMode(0o777)
			if shared == target {
				mode = 0o666
			}
			if err := os.Chmod(shared, mode); err != nil {
				t.Fatal(err)
			}
			_, err := Load(dir)
			if !strings.HasPrefix(Fix(err), "chmod go-w ") || !MayNameQueue(err) {
				t.Fatalf("fix %q, may name a queue %v; want the permissions first", Fix(err), MayNameQueue(err))
			}
			// Each advice, followed in turn, ends with a file warden takes.
			for i := 0; err != nil && i < 4; i++ {
				_, command, ok := strings.Cut(Fix(err), "in its place: ")
				if !ok {
					command = Fix(err)
				}
				if out, rerr := exec.Command("sh", "-c", command).CombinedOutput(); rerr != nil {
					t.Fatalf("%s: %v\n%s", command, rerr, out)
				}
				_, err = Load(dir)
			}
			if err != nil {
				t.Errorf("still refused: %v", err)
			}
		})
	}
	// A file that lies ready under the name the copy would get is not touched.
	dir, _ := setup(t)
	kept := filepath.Join(userDir(t), "kept")
	for _, ready := range []string{".new", ".tmp"} {
		if err := os.Symlink(kept, filepath.Join(dir, FileName+ready)); err != nil {
			t.Fatal(err)
		}
	}
	_, err := Load(dir)
	_, command, _ := strings.Cut(Fix(err), "in its place: ")
	if out, err := exec.Command("sh", "-c", "umask 002; "+command).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	if _, err := os.Lstat(kept); err == nil {
		t.Error("the copy went through a link that lay ready")
	}
	if s, err := Load(dir); err != nil || len(s.PrePushPrefix) != 1 {
		t.Errorf("after %s: %+v, %v", command, s, err)
	}
}

// Of a refused file that is not plain text, nobody can say that it names no
// queue. YAML can be UTF-16.
func TestMayNameQueue_NotPlainText(t *testing.T) {
	utf16 := func(s string) string {
		out := "\xff\xfe"
		for _, b := range []byte(s) {
			out += string([]byte{b, 0})
		}
		return out
	}
	for name, tc := range map[string]struct {
		body string
		want bool
	}{
		"UTF-16 with a queue":    {utf16("pre_push_prefix: [q]\n"), true},
		"UTF-16 without one":     {utf16("history: false\n"), true},
		"NUL bytes":              {"history: false\n\x00\x00", true},
		"not UTF-8":              {"history: false # caf\xe9\n", true},
		"UTF-8 with an accent":   {"history: false # café\n", false},
		"a key about logs":       {"log_prefix: x\n", false},
		"the queue after a word": {"log_prefix: x\npre_push_prefix: [q]\n", true},
		"the queue on one line":  {"{log_prefix: x, pre-push-prefix: [q]}\n", true},
		"misspelled":             {"pre_psh_prefix: [q]\n", true},
		"with spaces":            {"pre push prefix: [q]\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := userDir(t)
			write(t, dir, tc.body)
			if err := os.Chmod(filepath.Join(dir, FileName), 0o620); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(dir); err == nil || MayNameQueue(err) != tc.want {
				t.Errorf("err %v, may name a queue %v; want refused, and %v", err, MayNameQueue(err), tc.want)
			}
		})
	}
}
