package forge

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// noisyGH puts a gh first on PATH that runs script after printing an update
// notice on stderr, as gh does beside a correct answer (#607).
func noisyGH(t *testing.T, script string) *GH {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake gh is a shell script")
	}
	bin := t.TempDir()
	notice := "echo 'A new release of gh is available: 2.0.0' >&2\necho 'https://github.com/cli/cli/releases/tag/v9.9.9' >&2\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\n"+notice+script+"\n"), 0o755); err != nil { //nolint:gosec // test fixture must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return NewGH(t.TempDir())
}

func TestChecksReadStdoutOnly(t *testing.T) {
	g := noisyGH(t, `echo '[{"state":"SUCCESS"}]'`)
	st, err := g.Checks(context.Background(), "feature")
	if err != nil || st.State != domain.CIPassing {
		t.Errorf("state %v (%d of %d), err %v; want passing", st.State, st.Passed, st.Total, err)
	}
}

func TestEnsurePRReadsStdoutOnly(t *testing.T) {
	t.Run("an open pull request is found", func(t *testing.T) {
		g := noisyGH(t, `if [ "$2" = view ]; then echo '{"url":"https://github.com/o/r/pull/7","number":7}'; exit 0; fi; exit 1`)
		pr, err := g.EnsurePR(context.Background(), "feature", "main")
		if err != nil || pr.Number != 7 || pr.Created {
			t.Errorf("pr %+v, err %v", pr, err)
		}
	})
	t.Run("the created one is not the notice's link", func(t *testing.T) {
		g := noisyGH(t, `if [ "$2" = view ]; then exit 1; fi; echo 'https://github.com/o/r/pull/8'`)
		// The notice follows the answer too, as gh prints it at exit.
		bin := strings.SplitN(os.Getenv("PATH"), string(os.PathListSeparator), 2)[0]
		f, err := os.OpenFile(filepath.Join(bin, "gh"), os.O_APPEND|os.O_WRONLY, 0o755)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString("echo 'https://github.com/cli/cli/releases/tag/v9.9.9' >&2\n")
		_ = f.Close()
		pr, err := g.EnsurePR(context.Background(), "feature", "main")
		if err != nil || pr.URL != "https://github.com/o/r/pull/8" {
			t.Errorf("pr %+v, err %v", pr, err)
		}
	})
	t.Run("a failure says what gh said", func(t *testing.T) {
		g := noisyGH(t, `echo 'gh: Bad credentials (HTTP 401)' >&2; exit 1`)
		if _, err := g.EnsurePR(context.Background(), "feature", "main"); err == nil || !strings.Contains(err.Error(), "Bad credentials") {
			t.Errorf("err %v, want gh's message", err)
		}
	})
}
