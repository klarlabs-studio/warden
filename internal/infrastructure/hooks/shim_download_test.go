package hooks

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// The script's own download, run for real with a curl that reads local files:
// a verified archive is installed and run, a cached one is used again, one
// that was changed is fetched again, and a wrong checksum runs nothing.
func TestShim_DownloadsVerifiesAndCaches(t *testing.T) {
	for _, tool := range []string{"sh", "tar", "awk", "uname"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	served, home, bin := t.TempDir(), t.TempDir(), t.TempDir()
	log := filepath.Join(served, "fetched")
	program := "#!/bin/sh\ncase \"$1\" in --version) echo 'warden 1.2.3' ;; *) echo \"ran $*\" ;; esac\n"

	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "warden", Mode: 0o755, Size: int64(len(program))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(program)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(served, "archive"), archive.String(), 0o644)
	// curl -fsSL URL -o FILE; uname is fixed so that the archive has one name.
	write(filepath.Join(bin, "curl"), "#!/bin/sh\necho \"$2\" >> '"+log+"'\ncase \"$2\" in\n"+
		"*/v1.2.3/warden_1.2.3_linux_amd64.tar.gz) cp '"+served+"/archive' \"$4\" ;;\n"+
		"*/v1.2.3/checksums.txt) cp '"+served+"/checksums.txt' \"$4\" ;;\n*) exit 22 ;;\nesac\n", 0o755)
	write(filepath.Join(bin, "uname"), "#!/bin/sh\ncase \"$1\" in -s) echo Linux ;; *) echo x86_64 ;; esac\n", 0o755)
	unboundPreflight(t, bin)
	checksum := func(sum string) {
		write(filepath.Join(served, "checksums.txt"), sum+"  warden_1.2.3_linux_amd64.tar.gz\n", 0o644)
	}
	run := func() (string, int, error) {
		t.Helper()
		_ = os.Remove(log)
		cmd := exec.Command("sh", "-c", shim(domain.PrePush, "1.2.3", false))
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		fetched, _ := os.ReadFile(log)
		return string(out), strings.Count(string(fetched), "\n"), err
	}
	cached := filepath.Join(home, ".warden", "bin", "1.2.3", "warden")

	checksum(strings.Repeat("0", 64))
	if out, _, err := run(); err == nil || !strings.Contains(out, "CHECKSUM MISMATCH") || strings.Contains(out, "ran ") {
		t.Fatalf("a wrong checksum must run nothing: %v\n%s", err, out)
	}
	if _, err := os.Stat(cached); !os.IsNotExist(err) {
		t.Fatalf("an unverified binary was installed: %v", err)
	}

	checksum(fmt.Sprintf("%x", sha256.Sum256(archive.Bytes())))
	if out, n, err := run(); err != nil || n != 2 || !strings.Contains(out, "ran run pre-push") {
		t.Fatalf("download: %d fetched, %v\n%s", n, err, out)
	}
	if out, n, err := run(); err != nil || n != 0 || strings.TrimSpace(out) != "ran run pre-push" {
		t.Fatalf("cached: %d fetched, %v\n%s", n, err, out)
	}
	write(cached, "#!/bin/sh\necho tampered\n", 0o755)
	if out, n, err := run(); err != nil || n != 2 || strings.Contains(out, "tampered") || !strings.Contains(out, "ran run pre-push") {
		t.Fatalf("a changed cache: %d fetched, %v\n%s", n, err, out)
	}
}
