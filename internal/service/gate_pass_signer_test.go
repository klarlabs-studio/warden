package service

import (
	"os"
	"path/filepath"
	"testing"
)

// #533 review, point 2: the gate-pass store is signed with this machine's
// own key even when the checkout's configuration selects an SSH signer for
// notes. A key named in .warden.yaml must never sign a pass.
func TestNew_GatePassesUseThePerUserKeyNotTheConfiguredSigner(t *testing.T) {
	dir := initRepo(t)
	keyDir := t.TempDir()
	key := filepath.Join(keyDir, "id_test")
	if err := os.WriteFile(key, []byte("not read by the loader\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key+".pub", []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOchosenbythecheckout chosen\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := "signing:\n  signer: ssh\n  ssh_key: " + key + "\n"
	if err := os.WriteFile(filepath.Join(dir, ".warden.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	svc, err := New(dir, "test", autoApprover{})
	if err != nil {
		t.Fatal(err)
	}
	if svc.signer == nil || svc.signer.Algorithm() != "ssh" {
		t.Fatalf("the checkout's SSH signer must sign notes, got %v", svc.signer)
	}
	user := loadSigner()
	if user == nil {
		t.Skip("no per-user key in this environment")
	}
	if svc.runner.GatePasses == nil {
		t.Fatal("a per-user key must open the gate-pass store")
	}
	got := svc.runner.GatePasses.(interface{ PublicKey() string }).PublicKey()
	if got != user.PublicKey() {
		t.Fatalf("gate passes are signed with %q, want the per-user key %q", got, user.PublicKey())
	}
	if got == svc.signer.PublicKey() {
		t.Fatal("gate passes must not be signed with the key the checkout selects")
	}
}
