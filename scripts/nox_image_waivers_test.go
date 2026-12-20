package scripts_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// Keep the image-waiver pruning script's regression suite in the Go gate.
func TestNoxImageWaiversRegression(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	// Run from the repository root as the module scripts.nox_image_waivers_test,
	// so the test imports its subject as scripts.nox_image_waivers.
	cmd := exec.Command(python, "-B", "-m", "unittest", "scripts.nox_image_waivers_test")
	cmd.Dir = filepath.Dir(filepath.Dir(repoFile(t, "scripts/nox_image_waivers.py")))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("image-waiver pruning regressions: %v\n%s", err, out)
	}
}
