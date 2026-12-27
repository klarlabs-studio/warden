package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// releaseServer plays github.com for one release of warden and answers only
// the addresses that release really has. The hook is not changed for it: curl
// is led here by the .curlrc written to home.
func releaseServer(t *testing.T, home, version, bin string) (stop func(), served *atomic.Int32) {
	t.Helper()
	program, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "warden", Mode: 0o755, Size: int64(len(program))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(program); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("warden_%s_%s_%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
	base := "/klarlabs-studio/warden/releases/download/v" + version + "/"
	files := map[string][]byte{
		base + name:            archive.Bytes(),
		base + "checksums.txt": []byte(fmt.Sprintf("%x  %s\n", sha256.Sum256(archive.Bytes()), name)),
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "github.com"}, DNSNames: []string{"github.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	served = new(atomic.Int32)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok || r.Host != "github.com" {
			http.NotFound(w, r)
			return
		}
		served.Add(1)
		_, _ = w.Write(body)
	}))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	ca := filepath.Join(home, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	rc := fmt.Sprintf("cacert = %q\nconnect-to = \"github.com:443:%s\"\n", ca, srv.Listener.Addr())
	if err := os.WriteFile(filepath.Join(home, ".curlrc"), []byte(rc), 0o600); err != nil {
		t.Fatal(err)
	}
	return srv.Close, served
}

// #573: with no warden on PATH the hooks fetch the release they pin, check it
// and run it: a commit and a push are gated by it, and the next ones use the
// copy kept in the cache.
func TestE2E_HooksWorkWithoutWardenOnPath(t *testing.T) {
	t.Parallel()
	const systemPath = "/usr/bin:/bin"
	for _, dir := range strings.Split(systemPath, ":") {
		if _, err := os.Stat(filepath.Join(dir, "warden")); err == nil {
			t.Fatalf("%s has a warden, so this test would prove nothing", dir)
		}
	}
	if _, err := os.Stat("/usr/bin/curl"); err != nil {
		t.Fatal("this test needs /usr/bin/curl:", err)
	}
	bin := releaseBinary(t, "v0.99.0")
	for _, pin := range []string{"v0.99.0", "0.99.0"} {
		t.Run("pin "+pin, func(t *testing.T) {
			h, remote := pushRepo(t)
			if out, code := h.warden("hooks", "repin", "v0.99.0"); code != 0 {
				t.Fatalf("repin: exit %d:\n%s", code, out)
			}
			if pin != "v0.99.0" { // the way releases up to 0.29.0 wrote it
				pinTo(t, h, "pre-commit", pin)
				pinTo(t, h, "pre-push", pin)
			}
			home := t.TempDir()
			stop, served := releaseServer(t, home, "0.99.0", bin)
			git := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = h.dir
				cmd.Env = []string{"HOME=" + home, "PATH=" + systemPath, "TMPDIR=" + t.TempDir(), "WARDEN_CONFIG_DIR=" + filepath.Join(home, "warden")}
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return string(out)
			}
			commitAndPush := func(file string) (out string) {
				t.Helper()
				h.write(file, file+"\n")
				h.git("add", file)
				out = git("commit", "-m", file) + git("push", "origin", "feature")
				sha := h.git("rev-parse", "HEAD")
				if got := strings.TrimSpace(gitIn(t, remote, "rev-parse", "feature")); got != sha {
					t.Errorf("the remote has %s, want %s", got, sha)
				}
				gitIn(t, remote, "notes", "--ref=warden", "show", sha)
				return out
			}

			h.git("switch", "-c", "feature")
			out := commitAndPush("one.txt")
			if n := strings.Count(out, "fetching pinned binary"); n != 1 || served.Load() != 2 {
				t.Errorf("fetched %d times, %d files served; want one fetch of 2 files:\n%s", n, served.Load(), out)
			}
			stop()
			if out := commitAndPush("two.txt"); strings.Contains(out, "fetching") {
				t.Errorf("the cached warden was fetched again:\n%s", out)
			}
		})
	}
}
