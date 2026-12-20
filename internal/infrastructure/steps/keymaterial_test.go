package steps

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/signing"
)

// ADR 0013 §3 (#478 review, d2): a re-attestation runs repository commands
// while warden holds its signing key in process, as every gate run does. A
// step is a subprocess: it gets the scrubbed environment and no descriptor
// but stdin, stdout and stderr, so neither the key's bytes nor an open
// handle to its file reach it. (Its file is 0600 and readable by the same
// user: that limit is stated in the ADR, and is not what this tests.)
func TestShellStep_SeesNoSigningKeyMaterial(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WARDEN_CONFIG_DIR", dir)
	signer, err := signing.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "signing.key")
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("the key file: %v", err)
	}
	seedB64 := strings.TrimSpace(string(raw))
	seed, err := base64.StdEncoding.DecodeString(seedB64)
	if err != nil {
		t.Fatal(err)
	}
	// Hold the key file open, as a careless writer might while a step runs.
	f, err := os.Open(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	var probe []string
	for n := 3; n <= 64; n++ {
		probe = append(probe, fmt.Sprint(n))
	}
	wt := t.TempDir()
	cmd := "env > env.txt; exec 1>fds.txt; for n in " + strings.Join(probe, " ") + "; do [ -e /dev/fd/$n ] && echo $n; done; exit 0"
	sc := application.StepContext{WorktreeDir: wt, Commands: map[string]string{"test": cmd}}
	res, err := NewShellStep(domain.StepTest, "test").Run(context.Background(), sc)
	if err != nil || res.Status != domain.StepPass {
		t.Fatalf("probe step: %v %+v", err, res)
	}
	env, err := os.ReadFile(filepath.Join(wt, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{seedB64, string(seed), base64.StdEncoding.EncodeToString(seed[:16])} {
		if strings.Contains(string(env), secret) {
			t.Fatal("the step's environment holds the signing key's seed")
		}
	}
	if strings.Contains(string(env), signer.PublicKey()) {
		t.Error("the step's environment holds the signer's key; nothing warden sets for a step should")
	}
	fds, err := os.ReadFile(filepath.Join(wt, "fds.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if open := strings.Fields(string(fds)); len(open) > 0 {
		t.Errorf("the step inherited descriptors %v beyond stdin, stdout and stderr", open)
	}
}
