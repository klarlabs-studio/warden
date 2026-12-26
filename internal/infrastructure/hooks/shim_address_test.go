package hooks

import (
	"archive/zip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"text/template"

	"gopkg.in/yaml.v3"

	"go.klarlabs.de/warden/internal/domain"
)

// releasedArchives is what a release holds, read from .goreleaser.yaml itself:
// the archive's name for each "os/arch".
func releasedArchives(t *testing.T, version string) map[string]string {
	t.Helper()
	data, err := os.ReadFile("../../../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Builds []struct {
			Goos, Goarch []string
		}
		Archives []struct {
			Formats         []string
			NameTemplate    string `yaml:"name_template"`
			FormatOverrides []struct {
				Goos    string
				Formats []string
			} `yaml:"format_overrides"`
		}
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Builds) != 1 || len(cfg.Archives) != 1 || len(cfg.Archives[0].Formats) != 1 {
		t.Fatalf("this test reads one build and one archive with one format: %+v", cfg)
	}
	archive := cfg.Archives[0]
	name := template.Must(template.New("name").Option("missingkey=error").Parse(archive.NameTemplate))
	out := map[string]string{}
	for _, goos := range cfg.Builds[0].Goos {
		format := archive.Formats[0]
		for _, o := range archive.FormatOverrides {
			if o.Goos == goos {
				format = o.Formats[0]
			}
		}
		for _, goarch := range cfg.Builds[0].Goarch {
			var b strings.Builder
			if err := name.Execute(&b, map[string]string{"Version": version, "Os": goos, "Arch": goarch}); err != nil {
				t.Fatal(err)
			}
			out[goos+"/"+goarch] = b.String() + "." + format
		}
	}
	return out
}

// shimBin is a directory with a uname that plays system and machine, and a
// curl that runs script, for a shim run with no warden on PATH.
func shimBin(t *testing.T, system, machine, script string) string {
	t.Helper()
	bin := t.TempDir()
	for name, body := range map[string]string{
		"uname": "#!/bin/sh\ncase \"$1\" in -s) echo '" + system + "' ;; *) echo '" + machine + "' ;; esac\n",
		"curl":  "#!/bin/sh\n" + script,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	unboundPreflight(t, bin)
	return bin
}

// #573: the address the installed hook really asks for is a file the release
// has, whichever way the pin is written. The names come from .goreleaser.yaml,
// so neither side can change alone.
func TestShim_AsksForAnArchiveTheReleaseHas(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not on PATH")
	}
	archives := releasedArchives(t, "1.2.3")
	asked := map[string]bool{}
	for _, m := range []struct{ system, machine, platform string }{
		{"Linux", "x86_64", "linux/amd64"},
		{"Linux", "aarch64", "linux/arm64"},
		{"Darwin", "x86_64", "darwin/amd64"},
		{"Darwin", "arm64", "darwin/arm64"},
		{"MINGW64_NT-10.0-26100", "x86_64", "windows/amd64"},
		{"MSYS_NT-10.0-26100", "x86_64", "windows/amd64"},
		{"CYGWIN_NT-10.0-26100", "x86_64", "windows/amd64"},
		{"MINGW64_NT-10.0-26100-ARM64", "aarch64", "windows/arm64"},
	} {
		asked[m.platform] = true
		for _, pin := range []string{"v1.2.3", "1.2.3"} {
			t.Run(m.system+" "+m.machine+" pin "+pin, func(t *testing.T) {
				t.Parallel()
				gitDir, log := t.TempDir(), filepath.Join(t.TempDir(), "asked")
				if err := Install(gitDir, []domain.Hook{domain.PrePush}, pin, false); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("sh", filepath.Join(gitDir, "hooks", "pre-push"))
				cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + shimBin(t, m.system, m.machine, "echo \"$2\" >> '"+log+"'\nexit 22\n") + ":/usr/bin:/bin"}
				if out, err := cmd.CombinedOutput(); err == nil {
					t.Fatalf("a failed download must stop the hook:\n%s", out)
				}
				got, _ := os.ReadFile(log)
				want := "https://github.com/klarlabs-studio/warden/releases/download/v1.2.3/" + archives[m.platform]
				if strings.TrimSpace(string(got)) != want {
					t.Errorf("the hook asks for\n  %s, the release has\n  %s", got, want)
				}
			})
		}
	}
	for platform := range archives {
		if !asked[platform] {
			t.Errorf("a release has an archive for %s, and no case here asks for it", platform)
		}
	}
}

// The npm packages carry the same platforms as the archives.
func TestReleasePlatforms_NpmMatchesTheArchives(t *testing.T) {
	script, err := os.ReadFile("../../../npm/scripts/build-packages.mjs")
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := os.ReadFile("../../../npm/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var npm, archives []string
	for _, m := range regexp.MustCompile(`goos: "(\w+)", goarch: "(\w+)", platform: "(\w+)", arch: "(\w+)"`).FindAllStringSubmatch(string(script), -1) {
		npm = append(npm, m[1]+"/"+m[2])
		if !strings.Contains(string(wrapper), `"@klarlabs-studio/warden-`+m[3]+"-"+m[4]+`"`) {
			t.Errorf("the npm wrapper does not name the package for %s-%s", m[3], m[4])
		}
	}
	for platform := range releasedArchives(t, "1.2.3") {
		archives = append(archives, platform)
	}
	slices.Sort(npm)
	slices.Sort(archives)
	if !slices.Equal(npm, archives) {
		t.Errorf("npm builds %v, the release has %v", npm, archives)
	}
}

// Git's sh on Windows gets the zip, with warden.exe in it.
func TestShim_RunsTheWindowsArchive(t *testing.T) {
	if _, err := exec.LookPath("unzip"); err != nil {
		t.Skip("unzip not on PATH")
	}
	served := t.TempDir()
	path := filepath.Join(served, "archive")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("warden.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("#!/bin/sh\ncase \"$1\" in --version) echo 'warden v1.2.3' ;; *) echo \"ran $*\" ;; esac\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	name := releasedArchives(t, "1.2.3")["windows/amd64"]
	if err := os.WriteFile(filepath.Join(served, "sums"), []byte(fmt.Sprintf("%x  %s\n", sha256.Sum256(data), name)), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := shimBin(t, "MINGW64_NT-10.0-26100", "x86_64", "case \"$2\" in\n"+
		"*/v1.2.3/"+name+") cp '"+path+"' \"$4\" ;;\n*/v1.2.3/checksums.txt) cp '"+served+"/sums' \"$4\" ;;\n*) exit 22 ;;\nesac\n")
	home := t.TempDir()
	for _, run := range []string{"downloaded", "cached"} {
		cmd := exec.Command("sh", "-c", shim(domain.PrePush, "v1.2.3", false))
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "ran run pre-push") {
			t.Fatalf("%s: %v\n%s", run, err, out)
		}
		if run == "cached" && strings.Contains(string(out), "fetching") {
			t.Errorf("the cached warden.exe was fetched again:\n%s", out)
		}
	}
}
