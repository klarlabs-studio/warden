package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The release's packaging script empties its output folder before it fills it.
// It may do that to a folder it filled itself, and to no other: the folder is an
// argument, and a wrong one must not cost its contents.
func TestBuildPackages_DeletesOnlyItsOwnOutput(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	// A tree of our own: the script also rewrites the package.json beside it.
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("npm/scripts/build-packages.mjs", readText(t, "../npm/scripts/build-packages.mjs"))
	write("npm/package.json", `{"name":"x","version":"0.0.0"}`)
	write("dist/warden_linux_amd64_v1/warden", "binary")
	run := func(out string) (string, error) {
		cmd := exec.Command(node, filepath.Join(root, "npm", "scripts", "build-packages.mjs"), "1.2.3", filepath.Join(root, "dist"), filepath.Join(root, out))
		b, err := cmd.CombinedOutput()
		return string(b), err
	}
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(root, rel))
		return err == nil
	}

	for name, kept := range map[string]string{
		"a folder with someone's file":  "home/notes.txt",
		"a foreign folder in it":        "project/src/main.go",
		"a file named like a package":   "odd/warden-linux-x64",
		"a file beside its own output":  "mixed/keep.txt",
		"the path of a file, no folder": "single",
	} {
		t.Run(name, func(t *testing.T) {
			write(kept, "mine")
			out := strings.Split(kept, "/")[0]
			if out == "mixed" {
				write("mixed/warden-linux-x64/package.json", "{}")
			}
			said, err := run(out)
			if err == nil || !exists(kept) {
				t.Errorf("err %v, file kept %v: %s", err, exists(kept), said)
			}
			if !strings.Contains(said, "refusing to delete") {
				t.Errorf("want the refusal named:\n%s", said)
			}
		})
	}

	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{"new", "empty", "new"} {
		if said, err := run(out); err != nil || !exists(out+"/warden-linux-x64/bin/warden") {
			t.Fatalf("output %q: %v: %s", out, err, said)
		}
	}
	// What an earlier run left is still emptied: a package it no longer builds goes.
	write("new/warden-darwin-arm64/bin/warden", "old")
	write("new/.DS_Store", "")
	if said, err := run("new"); err != nil || exists("new/warden-darwin-arm64") {
		t.Errorf("an earlier run's output stays: %v: %s", err, said)
	}
}
