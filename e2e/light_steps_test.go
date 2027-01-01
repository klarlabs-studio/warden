package e2e

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// With a real queue program: a push that fails a light check never starts it,
// one that passes them starts it before the heavy check, and one note covers
// both halves (ADR 0026).
func TestE2E_LightStepsRunBeforeTheQueue(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the queue is a shell script")
	}
	t.Parallel()
	sync := t.TempDir()
	order := filepath.Join(sync, "order")
	queue := filepath.Join(sync, "queue.sh")
	if err := os.WriteFile(queue, []byte("#!/bin/sh\necho queue >> '"+order+"'\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	conf := t.TempDir()
	if err := os.WriteFile(filepath.Join(conf, "config.yaml"), []byte("pre_push_prefix: ['"+queue+"']\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	h.write(".warden.yaml", `
commands:
  lint: "echo lint >> '`+order+`'; [ ! -f bad.txt ]"
  test: "echo test >> '`+order+`'"
steps: { pre_push: [test, lint] }
light_steps: [lint]
`)
	h.git("add", ".")
	h.git("commit", "-m", "base")
	h.write("bad.txt", "x\n")
	h.git("add", ".")
	h.git("commit", "-m", "fails lint")

	gate := func() (string, int) {
		t.Helper()
		_ = os.Remove(order)
		out, code := gateOf(t, h, "WARDEN_CONFIG_DIR="+conf)()
		ran, _ := os.ReadFile(order)
		return strings.Join(strings.Fields(string(ran)), " ") + "\n" + out, code
	}
	if out, code := gate(); code != 1 || !strings.HasPrefix(out, "lint\n") {
		t.Fatalf("a failing light check: exit %d, want 1 and only lint to have run:\n%s", code, out)
	}
	h.git("rm", "-q", "bad.txt")
	h.git("commit", "-m", "clean")
	out, code := gate()
	if code != 0 || !strings.HasPrefix(out, "lint queue test\n") {
		t.Fatalf("passing light checks: exit %d, want lint, then the queue, then test:\n%s", code, out)
	}
	if note := h.git("notes", "--ref=warden-local", "show", "HEAD"); !strings.Contains(note, `"lint.pass"`) || !strings.Contains(note, `"test.pass"`) {
		t.Errorf("the note does not hold both halves: %s", note)
	}
}
