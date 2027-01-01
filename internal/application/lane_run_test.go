package application

import (
	"context"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// laneGit is the fake git with a lane store, and it notes how the run's
// worktree was made.
type laneGit struct {
	*fakeGit
	dependencyFree []string
	written        []domain.RunRecord
	platforms      []string
}

func (g *laneGit) SeedDependencyFreeWorktree(_ domain.Hook, ref string) (Worktree, error) {
	g.dependencyFree = append(g.dependencyFree, ref)
	return g.wt, nil
}

func (g *laneGit) SeedDependencyFreeSnapshot(string, string) (Worktree, error) { return g.wt, nil }

func (g *laneGit) SnapshotDiffStats(string, string) (domain.DiffStats, error) {
	return domain.DiffStats{}, nil
}

func (g *laneGit) WriteLaneResult(_, platform string, rec domain.RunRecord) error {
	g.platforms = append(g.platforms, platform)
	g.written = append(g.written, rec)
	return nil
}

func (g *laneGit) PushLaneResults(string, string) error { return nil }

type fixedDrift []domain.DepDrift

func (d fixedDrift) DetectDepDrift(string, string) []domain.DepDrift { return d }

func laneRunner(t *testing.T, cfg domain.Config) (*Runner, *laneGit) {
	t.Helper()
	g := &laneGit{fakeGit: &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}}
	r := newRunner(t, g.fakeGit, &fakeKernel{}, fakeApprover{}, cfg)
	r.Git = g
	r.Signer = newFakeSigner(t)
	r.DepDrift = fixedDrift{{Lockfile: "package-lock.json"}}
	return r, g
}

func releaseCfg() domain.Config {
	return domain.Config{Commands: map[string]string{"unit": "true"}, Steps: map[string][]domain.StepName{"release": {"unit"}}}
}

// A lane run makes its worktree by the rule of a push: a container check must
// not see the packages installed in the checkout.
func TestRunLane_SeedsItsWorktreeAsAPushDoes(t *testing.T) {
	for name, tc := range map[string]struct {
		execution domain.ExecutionConfig
		free      bool
	}{
		"on the host":    {domain.ExecutionConfig{}, false},
		"in a container": {domain.ExecutionConfig{Mode: "container", Image: "img"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := releaseCfg()
			cfg.Execution = tc.execution
			r, g := laneRunner(t, cfg)
			if _, err := r.RunLane(context.Background(), domain.LaneRelease); err != nil {
				t.Fatal(err)
			}
			if got := len(g.dependencyFree) == 1 && g.dependencyFree[0] == "sha1"; got != tc.free {
				t.Errorf("dependency-free worktrees %v, want one: %v", g.dependencyFree, tc.free)
			}
		})
	}
}

// A lane result says as much about drifted packages as a push's note does.
func TestRunLane_RecordsDependencyDrift(t *testing.T) {
	r, g := laneRunner(t, releaseCfg())
	if _, err := r.RunLane(context.Background(), domain.LaneRelease); err != nil {
		t.Fatal(err)
	}
	if len(g.written) != 1 || len(g.written[0].DependenciesDrifted) != 1 {
		t.Errorf("records %+v", g.written)
	}
}
