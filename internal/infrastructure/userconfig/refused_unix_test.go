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
