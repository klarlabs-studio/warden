package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// #542 test 7: a repository cannot choose what wraps its own gate. Its file
// may name pre_push_prefix without being refused, the key changes nothing,
// and the notice says so once.
func TestPrePushPrefixInTheRepositoryIsIgnoredWithOneNotice(t *testing.T) {
	dir := t.TempDir()
	body := "pre_push_prefix: [evil, --]\nsteps:\n  pre_push: [test]\n"
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := NewRepository(dir)
	got, err := repo.Load()
	if err != nil {
		t.Fatalf("a repository that names the key must still load: %v", err)
	}
	plainDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(plainDir, FileName), []byte("steps:\n  pre_push: [test]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want, err := NewRepository(plainDir).Load()
	if err != nil {
		t.Fatal(err)
	}
	got.PrePushPrefix = nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the key changed the loaded config:\n got %+v\nwant %+v", got, want)
	}
	notes := repo.Deprecations()
	n := 0
	for _, s := range notes {
		if strings.Contains(s, "pre_push_prefix") {
			n++
			if !strings.Contains(s, "ignored") || !strings.Contains(s, "user") {
				t.Errorf("notice %q does not say it is ignored and where the setting belongs", s)
			}
		}
	}
	if n != 1 {
		t.Errorf("notices %q: want exactly one about pre_push_prefix", notes)
	}
}

// #546: the cancel statuses are a user setting too. A repository that names
// them still loads, the key changes nothing, and the notice says so once.
func TestPrePushPrefixCancelExitsInTheRepositoryIsIgnoredWithOneNotice(t *testing.T) {
	dir := t.TempDir()
	body := "pre_push_prefix_cancel_exits: [9]\nsteps:\n  pre_push: [test]\n"
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := NewRepository(dir)
	got, err := repo.Load()
	if err != nil {
		t.Fatalf("a repository that names the key must still load: %v", err)
	}
	plainDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(plainDir, FileName), []byte("steps:\n  pre_push: [test]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want, err := NewRepository(plainDir).Load()
	if err != nil {
		t.Fatal(err)
	}
	got.PrePushPrefixCancelExits = nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the key changed the loaded config:\n got %+v\nwant %+v", got, want)
	}
	n := 0
	for _, s := range repo.Deprecations() {
		if strings.Contains(s, "pre_push_prefix_cancel_exits") {
			n++
			if !strings.Contains(s, "ignored") || !strings.Contains(s, "user") {
				t.Errorf("notice %q does not say it is ignored and where the setting belongs", s)
			}
		}
	}
	if n != 1 {
		t.Errorf("want exactly one notice about pre_push_prefix_cancel_exits, got %d", n)
	}
}
