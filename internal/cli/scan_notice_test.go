package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const scanNotice = "scans nothing at pre-push"

// The files under testdata/import-0.53.0 are what `warden import --write` of
// 0.53.0 wrote for a pre-commit configuration with one of these hooks.
func TestCommandsNameAnImportedScanThatScansNothing(t *testing.T) {
	for hook, line := range map[string]string{
		"gitleaks":   `security-scan: "gitleaks dir . --redact"`,
		"trufflehog": `security-scan: "trufflehog filesystem . --results=verified --fail"`,
	} {
		t.Run(hook, func(t *testing.T) {
			config, err := os.ReadFile(filepath.Join("testdata", "import-0.53.0", hook+".yaml"))
			if err != nil {
				t.Fatal(err)
			}
			dir := gitRepo(t)
			// The gate must not call the real tools: pre-commit passes at once.
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "pre-commit"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			writeConfig(t, dir, string(config))
			for _, args := range [][]string{{"status"}, {"run", "pre-commit"}} {
				code, out, errb := run(args...)
				if code != 0 {
					t.Errorf("%v: exit %d; the notice must not fail anything\n%s%s", args, code, out, errb)
				}
				if n := strings.Count(errb, scanNotice); n != 1 {
					t.Errorf("%v: the notice is there %d times:\n%s", args, n, errb)
				}
				if !strings.Contains(errb, line) || !strings.Contains(errb, hook) {
					t.Errorf("%v: the notice must hold the line %s:\n%s", args, line, errb)
				}
			}
		})
	}
}

func TestNoScanNoticeForOtherScans(t *testing.T) {
	const steps = "steps:\n  pre_push: [security-scan]\n"
	for name, config := range map[string]string{
		"another hook":     "commands:\n  security-scan: pre-commit run --all-files detect-secrets\n" + steps,
		"the replacement":  "commands:\n  security-scan: \"gitleaks dir . --redact\"\n" + steps,
		"more than the id": "commands:\n  security-scan: pre-commit run --all-files gitleaks && gitleaks dir .\n" + steps,
		"only at commit":   "commands:\n  security-scan: pre-commit run --all-files gitleaks\nsteps:\n  pre_commit: [security-scan]\n  pre_push: [credentials]\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := gitRepo(t)
			writeConfig(t, dir, config)
			if _, _, errb := run("status"); strings.Contains(errb, scanNotice) {
				t.Errorf("notice for %s:\n%s", name, errb)
			}
		})
	}
}
