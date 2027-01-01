package domain

import (
	"crypto/ed25519"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

// releaseRun is a release run's record of steps on one platform.
func releaseRun(verdict, platform string, steps ...StepName) RunRecord {
	rec := RunRecord{Lane: LaneRelease, LaneCommit: "c1", LaneVerdict: verdict, Timestamp: "2027-01-01T10:00:00Z",
		StepsRun: steps, StepPlatforms: map[StepName]string{}, StepOutcomes: map[StepName]StepObservation{},
	}
	for _, s := range steps {
		rec.StepPlatforms[s], rec.StepOutcomes[s] = platform, StepObservation{Outcome: StepExecuted}
	}
	return signedForTest(rec)
}

// signedForTest is rec signed by a new key.
func signedForTest(rec RunRecord) RunRecord {
	pub, priv, _ := ed25519.GenerateKey(nil)
	rec.Algorithm, rec.PublicKey = AlgorithmEd25519, base64.StdEncoding.EncodeToString(pub)
	payload, _ := rec.SigningPayload()
	rec.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload))
	return rec
}

func TestJudgeRelease(t *testing.T) {
	const amd, arm = "linux/amd64", "linux/arm64"
	steps := []StepName{"e2e", "unit"}
	platforms := map[string]string{"e2e": amd}
	both := func() map[string]RunRecord {
		return map[string]RunRecord{amd: releaseRun(LanePassed, amd, "e2e"), arm: releaseRun(LanePassed, arm, "unit")}
	}
	trusted := func(*RunRecord) bool { return true }
	question := func(trust func(*RunRecord) bool) ReleaseQuestion {
		return ReleaseQuestion{Commit: "c1", Steps: steps, Platforms: platforms, Trusted: trust}
	}
	for name, tc := range map[string]struct {
		change func(map[string]RunRecord)
		unmet  string // "step: part of why", "" when met
	}{
		"every step passed":   {func(map[string]RunRecord) {}, ""},
		"no run at all":       {func(m map[string]RunRecord) { delete(m, arm) }, "unit: no release run"},
		"a failed run":        {func(m map[string]RunRecord) { m[arm] = releaseRun(LaneFailed, arm, "unit") }, "unit: failed"},
		"a blocked run":       {func(m map[string]RunRecord) { m[arm] = releaseRun(LaneBlocked, arm, "unit") }, "unit: blocked"},
		"another platform":    {func(m map[string]RunRecord) { delete(m, amd); m[arm] = releaseRun(LanePassed, arm, "e2e", "unit") }, "e2e: no release run on linux/amd64"},
		"a skipped step":      {func(m map[string]RunRecord) { m[arm].StepOutcomes["unit"] = StepObservation{Outcome: StepSkipped} }, "unit: skipped"},
		"another commit":      {func(m map[string]RunRecord) { r := m[arm]; r.LaneCommit = "c0"; m[arm] = r }, "unit: not a release run of this commit"},
		"a schedule run":      {func(m map[string]RunRecord) { r := m[arm]; r.Lane = LaneSchedule; m[arm] = r }, "unit: not a release run of this commit"},
		"a broken chain":      {func(m map[string]RunRecord) { r := m[arm]; r.EvidenceChainRoot = "other"; m[arm] = r }, "unit: the evidence"},
		"red on one platform": {func(m map[string]RunRecord) { m[amd] = releaseRun(LaneFailed, amd, "e2e", "unit") }, "e2e: failed; unit: failed"},
	} {
		t.Run(name, func(t *testing.T) {
			runs := both()
			tc.change(runs)
			for platform, rec := range runs {
				runs[platform] = signedForTest(rec) // the change is the signer's
			}
			got := JudgeRelease(question(trusted), runs)
			var unmet []string
			for _, s := range got {
				if !s.Met {
					unmet = append(unmet, string(s.Step)+": "+s.Why)
				}
			}
			all := strings.Join(unmet, "; ")
			if len(got) < 2 {
				t.Fatalf("judged %+v", got)
			}
			if tc.unmet == "" && all != "" {
				t.Errorf("unmet: %s", all)
			}
			for _, want := range strings.Split(tc.unmet, "; ") {
				step, why, _ := strings.Cut(want, ": ")
				if want != "" && !strings.Contains(all, step+": "+why) {
					t.Errorf("unmet %q, want %q", all, want)
				}
			}
		})
	}
	old := question(trusted)
	old.MaxAge, old.Now = time.Hour, time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	if got := JudgeRelease(old, both()); got[0].Met || !strings.Contains(got[0].Why, "older than") {
		t.Errorf("too old: %+v", got[0])
	}
	got := JudgeRelease(question(func(*RunRecord) bool { return false }), both())
	if got[0].Met || !strings.Contains(got[0].Why, "trusted") {
		t.Errorf("untrusted: %+v", got[0])
	}
}
