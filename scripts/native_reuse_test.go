package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The reuse integration says why it stops. It wrote the gate's output only to
// a file, so its job ended with "exit code 1" and nothing else.
func TestNativeContainerReuse_SaysWhyItStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a bash script for Linux and macOS")
	}
	for _, tool := range []string{"bash", "git", "jq", "realpath"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("needs " + tool)
		}
	}
	for name, tc := range map[string]struct {
		key, gate string
		want      []string
	}{
		"the gate fails": {"0123456789abcdef", "echo '::error::one'; echo '--- FAIL: TestX ::error::two'; echo 'FAIL\tx.test/a\t1s'; exit 7", []string{"--- FAIL: TestX\n", "x.test/a\n", "the gate ended with exit 7"}},
		"no key":         {"none", "exit 0", []string{"warden key show gave no fingerprint"}},
		"no note":        {"0123456789abcdef", "exit 0", []string{"stopped it: git --git-dir="}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(path, content string) {
				t.Helper()
				path = filepath.Join(dir, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			write("protected/.github/warden/linux-test/profiles/amd64/.warden.yaml", "steps: { pre_push: [test] }\n")
			write("protected/.github/actions/ci-plan.sh", `echo '{"run_jobs":["test"],"reusable_jobs":[],"eligible_jobs":[]}'`)
			write("work/bin/ci-policy", "#!/bin/sh\necho '{}'\n")
			write("work/bin/warden", "#!/bin/sh\n[ \"$1\" = key ] && { echo 'fingerprint: "+tc.key+"'; exit 0; }\n"+tc.gate+"\n")
			write("source/a.txt", "a\n")
			for _, args := range [][]string{
				{"init", "-q", "-b", "main"},
				{"add", "."},
				{"-c", "user.name=t", "-c", "user.email=t", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "a"},
			} {
				cmd := exec.Command("git", args...)
				cmd.Dir = filepath.Join(dir, "source")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			out, err := exec.Command("bash", "native-container-reuse.sh",
				filepath.Join(dir, "protected"), filepath.Join(dir, "source"), filepath.Join(dir, "work")).CombinedOutput()
			if err == nil {
				t.Fatalf("it passed:\n%s", out)
			}
			if strings.Contains(string(out), "::") {
				t.Errorf("the gate's own output reached the job's log:\n%s", out)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(out), want) {
					t.Errorf("no %q in:\n%s", want, out)
				}
			}
		})
	}
}
