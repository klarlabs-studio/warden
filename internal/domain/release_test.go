package domain

import (
	"crypto/ed25519"
	"encoding/base64"
	"maps"
	"slices"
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
		"another platform":    {func(m map[string]RunRecord) { delete(m, amd); m[arm] = releaseRun(LanePassed, arm, "e2e", "unit") }, "e2e: no release run of this commit has it on linux/amd64"},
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
			got := JudgeRelease(question(trusted), slices.Collect(maps.Values(runs)))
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
	if got := JudgeRelease(old, slices.Collect(maps.Values(both()))); got[0].Met || !strings.Contains(got[0].Why, "older than") {
		t.Errorf("too old: %+v", got[0])
	}
	got := JudgeRelease(question(func(*RunRecord) bool { return false }), slices.Collect(maps.Values(both())))
	if got[0].Met || !strings.Contains(got[0].Why, "trusted") {
		t.Errorf("untrusted: %+v", got[0])
	}
}

// hostRun is what one machine recorded: each step on the platform it ran on.
func hostRun(at, verdict string, of map[StepName]string) RunRecord {
	rec := releaseRun(verdict, "")
	rec.Timestamp, rec.StepPlatforms = at, of
	for s := range of {
		rec.StepsRun = append(rec.StepsRun, s)
		rec.StepOutcomes[s] = StepObservation{Outcome: StepExecuted}
	}
	slices.Sort(rec.StepsRun)
	return signedForTest(rec)
}

// A step and platform stand as the newest run of them says, whichever machine
// made it.
func TestJudgeRelease_AcrossMachines(t *testing.T) {
	const amd, arm = "linux/amd64", "linux/arm64"
	const first, later = "2027-01-01T10:00:00Z", "2027-01-01T11:00:00Z"
	q := ReleaseQuestion{Commit: "c1", Steps: []StepName{"e2e", "unit"}, Platforms: map[string]string{"e2e": amd}, Trusted: func(*RunRecord) bool { return true }}
	unmet := func(runs ...RunRecord) string {
		var out []string
		for _, s := range JudgeRelease(q, runs) {
			if !s.Met {
				out = append(out, string(s.Step)+" "+s.Platform)
			}
		}
		return strings.Join(out, ", ")
	}
	// amd64 fails unit; later an arm64 machine passes, running e2e as amd64.
	got := unmet(
		hostRun(first, LaneFailed, map[StepName]string{"e2e": amd, "unit": amd}),
		hostRun(later, LanePassed, map[StepName]string{"e2e": amd, "unit": arm}),
	)
	if got != "unit "+amd {
		t.Errorf("a failure elsewhere: unmet %q", got)
	}
	// arm64 cannot provide amd64: its record holds unit alone.
	onArm := hostRun(later, LanePassed, map[StepName]string{"unit": arm})
	if got := unmet(onArm); got != "e2e "+amd {
		t.Errorf("without the amd64 machine: unmet %q", got)
	}
	if got := unmet(hostRun(first, LanePassed, map[StepName]string{"e2e": amd, "unit": amd}), onArm); got != "" {
		t.Errorf("with it: unmet %q", got)
	}
	// A later pass of the same step and platform takes a failure back.
	if got := unmet(
		hostRun(first, LaneFailed, map[StepName]string{"e2e": amd, "unit": amd}),
		hostRun(later, LanePassed, map[StepName]string{"e2e": amd, "unit": amd}),
	); got != "" {
		t.Errorf("run again: unmet %q", got)
	}
}
