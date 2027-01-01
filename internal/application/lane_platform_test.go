package application

import (
	"context"
	"runtime"
	"slices"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// A container step of a run that saw no container still ran, or would have, on
// linux: filing it under the machine's platform would leave a pass standing.
func TestLanePlatforms_ARunThatSawNoContainerCountsForLinux(t *testing.T) {
	cfg := domain.Config{Execution: domain.ExecutionConfig{Mode: "container", Image: "img"}, Commands: map[string]string{"unit": "true"}}
	of, platforms := lanePlatforms(cfg, &domain.RunRecord{StepsRun: []domain.StepName{"unit", "review"}}, "darwin/arm64")
	const want = "linux/arm64" // the host named above, not the one this test runs on
	if of["unit"] != want || of["review"] != "darwin/arm64" || !slices.Contains(platforms, want) {
		t.Errorf("of %v, platforms %v, want unit on %s", of, platforms, want)
	}
}

// With containers, a step declared for a linux platform is run here: warden
// asks the engine for that platform.
func TestRunLane_AContainerPlatformIsRunHere(t *testing.T) {
	other := map[string]string{"amd64": "linux/arm64", "arm64": "linux/amd64"}[runtime.GOARCH]
	cfg := releaseCfg()
	cfg.Execution = domain.ExecutionConfig{Mode: "container", Image: "img"}
	cfg.Platforms = map[string]string{"unit": other}
	r, g := laneRunner(t, cfg)
	res, err := r.RunLane(context.Background(), domain.LaneRelease)
	if err != nil || len(res.NotHere) != 0 || len(g.written) != 1 {
		t.Errorf("err %v, not here %v, records %d", err, res.NotHere, len(g.written))
	}
}

// A release result is what ships on, so it is built without the cache earlier
// runs filled. A scheduled run uses it, as a push does.
func TestRunLane_AReleaseRunTakesNoBuildCache(t *testing.T) {
	for lane, holds := range map[string]bool{domain.LaneRelease: false, domain.LaneSchedule: true} {
		cfg := releaseCfg()
		cfg.Steps[domain.LaneSchedule] = []domain.StepName{"unit"}
		r, g := laneRunner(t, cfg)
		g.gitDir = "/src/shop/.git"
		cache := &fakeBuildCache{}
		r.BuildCache = cache
		if _, err := r.RunLane(context.Background(), lane); err != nil {
			t.Fatal(err)
		}
		held := slices.ContainsFunc(cache.events, func(e string) bool { return len(e) > 5 && e[:5] == "hold:" })
		if held != holds {
			t.Errorf("%s: events %v, want a hold: %v", lane, cache.events, holds)
		}
	}
}
