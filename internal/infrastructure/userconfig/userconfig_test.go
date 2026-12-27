package userconfig

import (
	"os"
	"os/exec"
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

// A setting warden cannot read with certainty is refused, never guessed. Each
// of these may name a queue, so the push has to stop (#577).
func TestLoad_Refuses(t *testing.T) {
	for name, body := range map[string]string{
		"a shell string":   "pre_push_prefix: \"queue-tool wait --\"\n",
		"an empty program": "pre_push_prefix: [\"\", wait]\n",
		"an unknown key":   "pre_push_prefx: [queue-tool]\n",
		"not YAML":         "pre_push_prefix: [\n",
		"with hyphens":     "pre-push-prefix: [queue-tool]\n",
		"without pre":      "push_prefix: [queue-tool]\n",
		"in capitals":      "PrePushPrefix: [queue-tool]\n",
		"cut short":        "pre_push: [queue-tool]\n",
		"its last word":    "prefix: [queue-tool]\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := userDir(t)
			write(t, dir, body)
			if _, err := Load(dir); err == nil || !MayNameQueue(err) {
				t.Errorf("%q: err %v, may name a queue %v; want refused, and yes", body, err, MayNameQueue(err))
			}
		})
	}
}

// What has nothing to do with a queue does not take the queue away, and does
// not stop a push that has none (#577). A newer warden may know the key.
func TestLoad_IgnoresWhatIsNotAboutTheQueue(t *testing.T) {
	for name, tc := range map[string]struct {
		body, ignored string
		queue         bool
	}{
		"an unknown key beside a queue":      {"pre_push_prefix: [q, --]\nfuture: 1\n", "future", true},
		"an unknown key alone":               {"future: {a: b}\n", "future", false},
		"a key about another prefix":         {"log_prefix: x\n", "log_prefix", false},
		"another hook's prefix":              {"pre_commit_prefix: [q]\n", "pre_commit_prefix", false},
		"a wrong history beside a queue":     {"pre_push_prefix: [q, --]\nhistory: maybe\n", "history", true},
		"a wrong history alone":              {"history: maybe\n", "history", false},
		"a misspelled list beside the queue": {"pre_push_prefix: [q, --]\npre_push_prefix_cancel_exit: [9]\n", "pre_push_prefix_cancel_exit", true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := userDir(t)
			write(t, dir, tc.body)
			s, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Ignored) != 1 || !strings.Contains(s.Ignored[0], tc.ignored) || (len(s.PrePushPrefix) > 0) != tc.queue {
				t.Errorf("ignored %q, prefix %q; want one about %s, a queue: %v", s.Ignored, s.PrePushPrefix, tc.ignored, tc.queue)
			}
		})
	}
}

// A refused file says whether it may name a queue, also when only its
// permissions are wrong.
func TestMayNameQueue(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	for body, want := range map[string]bool{
		"pre_push_prefix: [q]\n": true,
		"history: false\n":       false,
	} {
		dir := userDir(t)
		write(t, dir, body)
		if err := os.Chmod(filepath.Join(dir, FileName), 0o620); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil || MayNameQueue(err) != want {
			t.Errorf("%q: err %v, may name a queue %v, want refused and %v", body, err, MayNameQueue(err), want)
		}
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
	if _, err := Load(dir); Fix(err) != "chmod go-w '"+filepath.Join(dir, FileName)+"'" {
		t.Errorf("fix %q", Fix(err))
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
	if _, err := Load(dir); Fix(err) != "chmod go-w '"+dir+"'" {
		t.Errorf("fix %q", Fix(err))
	}
	link := filepath.Join(userDir(t), FileName)
	if err := os.Symlink(filepath.Join(dir, FileName), link); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(filepath.Dir(link)); err == nil {
		t.Error("a symlinked config.yaml was followed")
	}

	// The advice for a symlink, followed to the letter, repairs it: also with
	// a space and a quote in the path and a umask that lets the group write.
	spaced := filepath.Join(userDir(t), "Pat's Application Support")
	if err := os.Mkdir(spaced, 0o700); err != nil {
		t.Fatal(err)
	}
	link = filepath.Join(spaced, FileName)
	dotfiles := userDir(t)
	write(t, dotfiles, "pre_push_prefix: [queue-tool]\n")
	if err := os.Symlink(filepath.Join(dotfiles, FileName), link); err != nil {
		t.Fatal(err)
	}
	_, err := Load(spaced)
	_, command, _ := strings.Cut(Fix(err), ": ")
	if out, err := exec.Command("sh", "-c", "umask 002; "+command).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	if s, err := Load(spaced); err != nil || !slices.Equal(s.PrePushPrefix, []string{"queue-tool"}) {
		t.Errorf("after %s: %+v, %v", command, s, err)
	}
}

// #546: the exit statuses that mean "the queue cancelled the wait" are a list
// of whole numbers 1 to 255. Anything else is refused like any other setting
// warden cannot read with certainty.
func TestLoad_PrefixCancelExits(t *testing.T) {
	dir := userDir(t)
	write(t, dir, "pre_push_prefix: [queue-tool, --]\npre_push_prefix_cancel_exits: [9, 130]\n")
	s, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.PrefixCancelExits, []int{9, 130}) {
		t.Errorf("cancel exits %v, want [9 130]", s.PrefixCancelExits)
	}
	for name, body := range map[string]string{
		"zero, a success": "pre_push_prefix: [q]\npre_push_prefix_cancel_exits: [0]\n",
		"beyond 255":      "pre_push_prefix: [q]\npre_push_prefix_cancel_exits: [256]\n",
		"negative":        "pre_push_prefix: [q]\npre_push_prefix_cancel_exits: [-1]\n",
		"a word":          "pre_push_prefix: [q]\npre_push_prefix_cancel_exits: [cancelled]\n",
		"a single number": "pre_push_prefix: [q]\npre_push_prefix_cancel_exits: 9\n",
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

// A directory that cannot exist, since a part of its path is a file, holds no
// config.yaml. There is no queue to lose, so nothing may stop.
func TestLoad_ADirectoryThatCannotExistHasNoSettings(t *testing.T) {
	file := filepath.Join(userDir(t), "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{file, filepath.Join(file, "below")} {
		if s, err := Load(dir); err != nil || len(s.PrePushPrefix) != 0 {
			t.Errorf("%s: %+v, %v; want no settings and no error", dir, s, err)
		}
	}
}
