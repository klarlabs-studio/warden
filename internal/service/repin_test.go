package service

import (
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #468: the service pins only a release, whoever calls it. A pseudo-version
// or dirty build is refused and the pin stays where it was.
func TestRepinHook_PinsOnlyARelease(t *testing.T) {
	_, svc := newRepoSvc(t)
	if err := svc.SetHook(domain.PrePush, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.RepinHook(domain.PrePush, "v1.2.3"); err != nil {
		t.Fatalf("repin to a release: %v", err)
	}
	for _, bad := range []string{"v0.48.3-0.20261219232304-fd37c1b8fc8a+dirty", "v1.2.4+dirty", "dev+1116054efd96", "v1.2.4-rc.1"} {
		if err := svc.RepinHook(domain.PrePush, bad); err == nil {
			t.Errorf("RepinHook(%q) pinned a non-release", bad)
		}
	}
	pins, err := svc.HookPins()
	if err != nil {
		t.Fatal(err)
	}
	if pins[domain.PrePush] != "v1.2.3" {
		t.Errorf("pin = %q, want v1.2.3 unchanged by the refused repins", pins[domain.PrePush])
	}
}
