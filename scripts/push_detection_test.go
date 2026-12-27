package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// push-detection-test.sh writes and deletes below its temporary folder. Without
// one it has to stop before the first git command.
func TestPushDetectionScript_StopsWithoutATemporaryFolder(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	bin, ran := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	for name, body := range map[string]string{
		"mktemp": "exit 1",
		"git":    `echo "git $*" >> "$RAN"; exit 1`,
		"mkdir":  `echo "mkdir $*" >> "$RAN"; exit 1`,
		"rm":     `echo "rm $*" >> "$RAN"`,
		"warden": "exit 1",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil { //nolint:gosec // programs
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bash, "push-detection-test.sh", filepath.Join(bin, "warden"))
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "RAN="+ran)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "temporary folder") {
		t.Errorf("%v\n%s\nwant it to stop and say that there is no temporary folder", err, out)
	}
	if did, err := os.ReadFile(ran); err == nil {
		t.Errorf("it went on without a folder:\n%s", did)
	}
}
