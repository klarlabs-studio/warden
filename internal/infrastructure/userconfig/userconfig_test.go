package userconfig

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func userDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoad_NoFileIsNoSetting(t *testing.T) {
	s, err := Load(userDir(t))
	if err != nil || len(s.PrePushPrefix) != 0 {
		t.Errorf("Load = %+v, %v; want nothing set", s, err)
	}
}

func TestLoad_PrePushPrefixIsAnArgumentList(t *testing.T) {
	dir := userDir(t)
	write(t, dir, "pre_push_prefix: [queue-tool, wait, --label, \"gate:<repo>\", \"a b\", --]\n")
	s, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"queue-tool", "wait", "--label", "gate:<repo>", "a b", "--"}
	if !slices.Equal(s.PrePushPrefix, want) {
		t.Errorf("prefix %q, want %q", s.PrePushPrefix, want)
	}
}

// A setting warden cannot read with certainty is refused, never guessed: the
// caller then runs the gate without a prefix and says why.
func TestLoad_Refuses(t *testing.T) {
	for name, body := range map[string]string{
		"a shell string":   "pre_push_prefix: \"queue-tool wait --\"\n",
		"an empty program": "pre_push_prefix: [\"\", wait]\n",
		"an unknown key":   "pre_push_prefx: [queue-tool]\n",
		"not YAML":         "pre_push_prefix: [\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := userDir(t)
			write(t, dir, body)
			if _, err := Load(dir); err == nil {
				t.Errorf("Load accepted %q", body)
			}
		})
	}
}

// A file or directory someone else can write could choose the program the
// gate waits on: it is refused.
func TestLoad_RefusesWhatOthersCanWrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	dir := userDir(t)
	write(t, dir, "pre_push_prefix: [queue-tool]\n")
	if err := os.Chmod(filepath.Join(dir, FileName), 0o620); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "writable by others") {
		t.Errorf("a group-writable file: err %v", err)
	}
	if err := os.Chmod(filepath.Join(dir, FileName), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "writable by others") {
		t.Errorf("a world-writable directory: err %v", err)
	}
	link := filepath.Join(userDir(t), FileName)
	if err := os.Symlink(filepath.Join(dir, FileName), link); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(filepath.Dir(link)); err == nil {
		t.Error("a symlinked config.yaml was followed")
	}
}
