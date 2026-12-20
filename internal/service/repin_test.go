package service

import (
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #468: the service pins only a release, whoever calls it. A pseudo-version
// or dirty build is refused and the pin stays where it was.
func TestRepinHook_PinsOnlyARelease(t *testing.T) {
	_, svc := newRepoSvc(t)
	pinHooks(t, svc)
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

// #470 (6): without PinHooksTo the service falls back to its own version,
// and that fallback pins only a release too.
func TestSetHook_FallbackPinsOnlyARelease(t *testing.T) {
	_, svc := newRepoSvc(t) // version "test": not a release
	if err := svc.SetHook(domain.PrePush, true); err == nil {
		t.Fatal("SetHook pinned the service's non-release version")
	}
	if _, err := svc.Init([]domain.Hook{domain.PrePush}, false); err == nil {
		t.Fatal("Init pinned the service's non-release version")
	}
}

// pinHooks gives a test service a release to pin: its own version, "test",
// is not one, and Init and SetHook pin only a release (#470).
func pinHooks(t *testing.T, svc *Service) {
	t.Helper()
	if err := svc.PinHooksTo("v1.0.0"); err != nil {
		t.Fatal(err)
	}
}

// #472 review: the unstamped literal (what a source build that was never
// stamped reports) is not a release at the service either.
func TestUnstampedLiteralIsNotPinned(t *testing.T) {
	dir, svc := newRepoSvc(t)
	pinHooks(t, svc)
	if err := svc.SetHook(domain.PrePush, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.RepinHook(domain.PrePush, domain.UnstampedVersion); err == nil {
		t.Error("RepinHook pinned the unstamped literal")
	}
	if err := svc.PinHooksTo(domain.UnstampedVersion); err == nil {
		t.Error("PinHooksTo accepted the unstamped literal")
	}
	unstamped, err := New(dir, domain.UnstampedVersion, autoApprover{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstamped.SetHook(domain.PreCommit, true); err == nil {
		t.Error("the fallback pinned the unstamped literal")
	}
}
