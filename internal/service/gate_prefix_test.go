package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/infrastructure/gateprefix"
)

func userConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// #542 test 1: nothing set, no queue at all, so the runner does exactly what
// it did before.
func TestGateQueueFor_NothingSetIsNoQueue(t *testing.T) {
	if q := gateQueueFor(userConfig(t, ""), "/usr/local/bin/warden", false, nil); q != nil {
		t.Errorf("queue %#v without a setting", q)
	}
	if q := gateQueueFor(userConfig(t, "pre_push_prefix: []\n"), "/usr/local/bin/warden", false, nil); q != nil {
		t.Errorf("queue %#v for an empty prefix", q)
	}
}

// A warden inside a gate's step (a test suite that runs warden) and a Go test
// binary get no prefix: the outer gate already holds the slot, and a test
// binary cannot be the helper. Nothing changes and nothing is said.
func TestGateQueueFor_NoneInsideAStepOrATestBinary(t *testing.T) {
	dir := userConfig(t, "pre_push_prefix: [queue-tool, --]\n")
	if q := gateQueueFor(dir, "/usr/local/bin/warden", true, nil); q != nil {
		t.Errorf("a warden inside a step got queue %#v", q)
	}
	for _, exe := range []string{"/tmp/go-build1/b001/service.test", `C:\\x\\cli.test.exe`} {
		if q := gateQueueFor(dir, exe, false, nil); q != nil {
			t.Errorf("test binary %s got queue %#v", exe, q)
		}
	}
}

func TestGateQueueFor_ThePrefixWithWardenAsItsHelper(t *testing.T) {
	q := gateQueueFor(userConfig(t, "pre_push_prefix: [queue-tool, \"gate:<repo>\", --]\n"), "/usr/local/bin/warden", false, nil)
	p, ok := q.(*gateprefix.Prefix)
	if !ok {
		t.Fatalf("queue is %T", q)
	}
	if !slices.Equal(p.Args, []string{"queue-tool", "gate:<repo>", "--"}) || !slices.Equal(p.Helper, []string{"/usr/local/bin/warden"}) {
		t.Errorf("args %q, helper %q", p.Args, p.Helper)
	}
}

// A queue setting that cannot be read, or a warden that cannot be the helper,
// admits no gate and says why (#577).
func TestGateQueueFor_UnusableStopsTheGate(t *testing.T) {
	for name, tc := range map[string]struct{ body, exe, want string }{
		"bad setting":   {"pre_push_prefix: \"queue-tool --\"\n", "/usr/local/bin/warden", "config.yaml"},
		"no executable": {"pre_push_prefix: [queue-tool, --]\n", "", "own executable"},
	} {
		t.Run(name, func(t *testing.T) {
			q := gateQueueFor(userConfig(t, tc.body), tc.exe, false, nil)
			if q == nil {
				t.Fatal("no queue: the problem would go unsaid")
			}
			if _, err := q.Enter(context.Background(), "shop"); !errors.Is(err, application.ErrGateQueueUnusable) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %v, want ErrGateQueueUnusable that names %q", err, tc.want)
			}
		})
	}
}

// A file without a queue has none to lose: the gate runs, and what was ignored
// is said.
func TestGateQueueFor_NoQueueToLose(t *testing.T) {
	q := gateQueueFor(userConfig(t, "history: maybe\n"), "/usr/local/bin/warden", false, nil)
	if q == nil {
		t.Fatal("the problem would go unsaid")
	}
	s, err := q.Enter(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	if n := s.Notice(); !strings.Contains(n, "history") || !strings.Contains(n, "ignored") {
		t.Errorf("notice %q", n)
	}
}

// An unknown key leaves the queue in place, and is said.
func TestGateQueueFor_KeepsTheQueueBesideAnUnknownKey(t *testing.T) {
	q := gateQueueFor(userConfig(t, "pre_push_prefix: [queue-tool, --]\nfuture: 1\n"), "/usr/local/bin/warden", false, nil)
	n, ok := q.(gateprefix.Noted)
	if !ok {
		t.Fatalf("queue is %T", q)
	}
	if p, ok := n.Queue.(*gateprefix.Prefix); !ok || !slices.Equal(p.Args, []string{"queue-tool", "--"}) || !strings.Contains(n.Text, "future") {
		t.Errorf("queue %#v, notice %q", n.Queue, n.Text)
	}
}

// #546: the user's cancel statuses reach the prefix unchanged.
func TestGateQueueFor_PassesTheCancelExits(t *testing.T) {
	q := gateQueueFor(userConfig(t, "pre_push_prefix: [queue-tool, --]\npre_push_prefix_cancel_exits: [9]\n"), "/usr/local/bin/warden", false, nil)
	p, ok := q.(*gateprefix.Prefix)
	if !ok {
		t.Fatalf("queue is %T", q)
	}
	if !slices.Equal(p.CancelExits, []int{9}) {
		t.Errorf("cancel exits %v, want [9]", p.CancelExits)
	}
}
