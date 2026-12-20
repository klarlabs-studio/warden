package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #470: a release binary must report exactly its tag. The -X stamp in
// .goreleaser.yaml was a no-op while cli.Version was initialized by a call,
// and releases were right only because build info carried the tag; a dirty
// or off-tag build would have shipped a +dirty or pseudo-version, which
// never auto-repins and makes `warden init` refuse without --pin. Both
// release jobs build binaries, so both check what they built.
func TestReleaseBinariesReportExactlyTheirTag(t *testing.T) {
	gr, err := os.ReadFile(filepath.Join("..", "..", ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gr), "-X go.klarlabs.de/warden/internal/cli.Version={{ .Tag }}") {
		t.Error(".goreleaser.yaml must stamp cli.Version with the tag ({{ .Tag }}, v-prefixed like `warden --version`)")
	}
	wf, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	const step = "- name: Check the built binary reports exactly the tag"
	if n := strings.Count(string(wf), step); n != 2 {
		t.Errorf("release.yml has %d version checks, want one in each job that builds binaries (goreleaser, npm)", n)
	}
	if !strings.Contains(string(wf), `"warden ${GITHUB_REF_NAME}"`) {
		t.Error("the check must compare --version with the tag the release was dispatched for")
	}
}
