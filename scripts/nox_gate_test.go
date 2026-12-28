package scripts_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// One nox version everywhere: the shared CI job (its inputs in ci.yml), the
// local gate, the main-branch gate and the release's SBOM step. Findings differ
// between releases, so two versions give two answers for one commit.
func TestNoxGate_PinsTheVersionCIUses(t *testing.T) {
	script := readText(t, "nox-gate.sh")
	version := regexp.MustCompile(`(?m)^version=(\S+)$`).FindStringSubmatch(script)
	sum := regexp.MustCompile(`plat=linux_amd64 want=([0-9a-f]{64})`).FindStringSubmatch(script)
	if version == nil || sum == nil {
		t.Fatal("nox-gate.sh: no version or no linux_amd64 sum found")
	}
	var ci struct {
		Jobs map[string]struct {
			With map[string]string `yaml:"with"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readText(t, "../.github/workflows/ci.yml")), &ci); err != nil {
		t.Fatal(err)
	}
	with := ci.Jobs["ci"].With
	if with["nox-version"] != version[1] || with["nox-sha256"] != sum[1] {
		t.Errorf("ci.yml passes nox %q %q, nox-gate.sh pins %s %s", with["nox-version"], with["nox-sha256"], version[1], sum[1])
	}
	for _, path := range []string{releaseWorkflow, "../.github/workflows/provenance-main.yml"} {
		text := readText(t, path)
		if !strings.Contains(text, `NOX_VERSION: "`+version[1]+`"`) || !strings.Contains(text, "NOX_SHA256: "+sum[1]) {
			t.Errorf("%s does not install nox %s %s", path, version[1], sum[1])
		}
	}
	var config struct {
		Commands map[string]string `yaml:"commands"`
	}
	if err := yaml.Unmarshal([]byte(readText(t, "../.warden.yaml")), &config); err != nil {
		t.Fatal(err)
	}
	// native-container-reuse.sh runs this suite with the container test profile
	// in place of the configuration; it has no scan. Nothing else may lack one.
	if config.Commands["test"] != "/usr/local/bin/warden-linux-test" && config.Commands["security-scan"] != "bash scripts/nox-gate.sh" {
		t.Errorf(".warden.yaml runs %q as security-scan, not scripts/nox-gate.sh", config.Commands["security-scan"])
	}
}

// The script with the sums of an archive of our own, in a tree of its own; curl
// hands out that archive, or fails when download is false. CDPATH names another
// tree with a scripts folder, which the script must not scan.
func TestNoxGate_Verdicts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a bash script for macOS and Linux")
	}
	const writes = `out=; while [ $# -gt 0 ]; do [ "$1" = -output ] && out=$2; shift; done; mkdir -p "$out"; echo '{"findings":[]}' > "$out/findings.json"`
	nox := func(scan, gate string) string {
		return "#!/bin/sh\ncase $1 in version) echo nox fake;; scan) " + scan + ";; ci-gate) echo \"gate $* in $(pwd)\"; " + gate + ";; esac\n"
	}
	good := nox(writes+"; echo one finding; exit 1", "exit 0")
	for name, tc := range map[string]struct {
		nox      string
		download bool
		otherSum bool
		want     int
		says     string
	}{
		"a finding ci-gate accepts passes": {nox: good, download: true, want: 0, says: "gate ci-gate --strict"},
		"another tree on CDPATH is not it": {nox: good, download: true, want: 0, says: "/repo\n"},
		"ci-gate decides":                  {nox: nox(writes+"; echo the finding", "exit 1"), download: true, want: 1, says: "the finding"},
		"a scan without a result fails":    {nox: nox("echo crashed; exit 1", "exit 0"), download: true, want: 1, says: "wrote no findings.json"},
		"a scan that breaks off fails":     {nox: nox(writes+"; exit 2", "exit 0"), download: true, want: 1, says: "exit 2"},
		"a scan that is killed fails":      {nox: nox(writes+"; kill -9 $$", "exit 0"), download: true, want: 1, says: "exit 137"},
		"another archive is refused":       {nox: good, download: true, otherSum: true, want: 1, says: "want 0000"},
		"no download":                      {nox: good, want: 1, says: "could not download"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			archive := noxArchive(t, tc.nox)
			sum := sha256.Sum256(archive)
			want := hex.EncodeToString(sum[:])
			if tc.otherSum {
				want = strings.Repeat("0", 64)
			}
			script := regexp.MustCompile(`want=[0-9a-f]{64}`).ReplaceAllString(readText(t, "nox-gate.sh"), "want="+want)
			write := func(rel, content string) {
				t.Helper()
				p := filepath.Join(root, rel)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write("repo/scripts/nox-gate.sh", script)
			write("archive", string(archive))
			curl := "#!/bin/sh\nexit 22\n"
			if tc.download {
				curl = "#!/bin/sh\nwhile [ $# -gt 0 ]; do [ \"$1\" = -o ] && cp '" + root + "/archive' \"$2\"; shift; done\n"
			}
			write("bin/curl", curl)
			write("other/scripts/empty", "")
			cmd := exec.Command("bash", "scripts/nox-gate.sh")
			cmd.Dir = filepath.Join(root, "repo")
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"), "CDPATH="+filepath.Join(root, "other"))
			out, _ := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != tc.want || !strings.Contains(string(out), tc.says) {
				t.Errorf("exit %d, want %d and %q in:\n%s", code, tc.want, tc.says, out)
			}
		})
	}
}

func noxArchive(t *testing.T, nox string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "nox", Mode: 0o755, Size: int64(len(nox))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(nox)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
