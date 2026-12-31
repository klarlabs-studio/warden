package steps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// The version inside a selected image is what the scanner answers there. The
// engine's and the scanner's warnings share the run's output, and one naming
// the pinned version must not satisfy the pin (#607).
func TestContainerScannerVersionReadsStdout(t *testing.T) {
	for name, c := range map[string]struct {
		run  string
		want domain.StepStatus
	}{
		"a warning names the pinned version": {`echo 'WARNING: built for nox 1.15.0' >&2; sleep 0.3; echo 'nox 1.14.0'`, domain.StepFail},
		"a warning beside the right answer":  {`echo 'WARNING: nox 9.9.9 is available' >&2; sleep 0.3; echo 'nox 1.15.0'`, domain.StepPass},
		"the answer is on stderr only":       {`echo 'nox 1.15.0' >&2`, domain.StepPass},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			fakeContainerEngine(t, dir, "docker", "0", testImageJSON)
			engine := filepath.Join(dir, "docker")
			script, err := os.ReadFile(engine)
			if err != nil {
				t.Fatal(err)
			}
			answer := strings.Replace(string(script), "echo container-output", c.run, 1)
			if answer == string(script) {
				t.Fatal("the fake engine changed")
			}
			if err := os.WriteFile(engine, []byte(answer), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("WARDEN_TEST_CONTAINER_ARGS", filepath.Join(dir, "args"))
			root := t.TempDir()
			writeFile(t, root, ".github/workflows/ci.yml", "env:\n  NOX_VERSION: 1.15.0\n")
			sc := application.StepContext{
				WorktreeDir: root,
				Commands:    map[string]string{"security-scan": "nox scan . -severity-threshold high"},
				Container: &application.ContainerExecution{Binary: engine, Reference: testImageID, Environment: domain.ExecutionEnvironment{
					Runtime: "docker", ImageID: testImageID, Platform: "linux/arm64", Network: "none",
				}},
			}
			if res := runScan(t, sc); res.Status != c.want {
				t.Errorf("status %s, want %s: %s %s", res.Status, c.want, res.Summary, findingsText(res))
			}
		})
	}
}
