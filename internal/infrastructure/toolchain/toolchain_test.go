package toolchain

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeTool(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProbe_DigestsTheResolvedFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PATH lookup of an extensionless file is POSIX")
	}
	bin := t.TempDir()
	real := writeTool(t, bin, "gotool-real", "#!/bin/sh\necho v1\n")
	if err := os.Symlink(real, filepath.Join(bin, "gotool")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	got := Prober{}.Probe([]string{"gotool", "absent-tool"})
	if len(got) != 2 {
		t.Fatalf("probes = %+v", got)
	}
	want := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("#!/bin/sh\necho v1\n")))
	resolved, _ := filepath.EvalSymlinks(real)
	if got[0].Name != "gotool" || got[0].Path != resolved || got[0].Digest != want {
		t.Errorf("gotool probe = %+v, want path %s digest %s", got[0], resolved, want)
	}
	if got[1].Name != "absent-tool" || got[1].Path != "" || got[1].Digest != "" {
		t.Errorf("a tool that is not on PATH must probe empty, got %+v", got[1])
	}

	// Replacing the binary changes the probe: a different toolchain.
	writeTool(t, bin, "gotool-real", "#!/bin/sh\necho v2\n")
	if again := (Prober{}).Probe([]string{"gotool"}); again[0].Digest == want {
		t.Error("a changed binary probed the same digest")
	}
}

func TestPlatform(t *testing.T) {
	if got, want := (Prober{}).Platform(), runtime.GOOS+"/"+runtime.GOARCH; got != want {
		t.Fatalf("platform = %q, want %q", got, want)
	}
}
