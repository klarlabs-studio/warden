package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// #486, through the binary. The process that starts warden holds an open
// file on descriptor 3 without close-on-exec, as a shell, git, a CI runner
// or an agent harness can. A gate step, which runs repository code, lists
// the descriptors above stderr it holds: none may be the parent's.
func TestInheritedDescriptorsDoNotReachASteps(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("a Windows child inherits only the handles it is given")
	}
	g := newGoldenRepo(t)
	report := filepath.Join(t.TempDir(), "fds.txt")
	// Collected before any redirection: a shell running a redirected loop
	// parks its own stdout on a spare descriptor, which would be counted.
	step := "held=; for n in 3 4 5 6 7 8 9 10 11 12; do if [ -e /dev/fd/$n ]; then held=\"$held $n\"; fi; done; echo $held > '" + report + "'"
	cfg := "steps: { pre_push: [fds] }\ncommands:\n  fds: \"" + strings.ReplaceAll(step, `"`, `\"`) + "\"\nrules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "chore: adopt")

	secret, err := os.Open(filepath.Join(g.dir, ".warden.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = secret.Close() }()

	cmd := exec.Command(wardenBin, "run", "pre-push", "--attest-only")
	cmd.Dir = g.dir
	cmd.Env = append(hookEnv(), "WARDEN_CONFIG_DIR="+t.TempDir())
	cmd.ExtraFiles = []*os.File{secret} // descriptor 3 in warden, inherited
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gate: %v\n%s", err, out)
	}
	got, err := os.ReadFile(report)
	if err != nil {
		t.Fatalf("the step did not run: %v", err)
	}
	if held := strings.Fields(string(got)); len(held) > 0 {
		t.Fatalf("the step holds descriptors %v beyond stdin, stdout and stderr; descriptor 3 is the parent's open file", held)
	}
}
