package domain

import (
	"slices"
	"testing"
)

// Commit-scoped detection must fail CLOSED: a step warden cannot see into is
// commit-scoped unless the repo declares it tree_safe (ADR 0010 §5).
func TestCommitScoped_Classification(t *testing.T) {
	cases := []struct {
		name     string
		step     StepName
		cmd      string
		treeSafe bool
		declared bool
		agent    bool
		want     bool
	}{
		// Direct executables warden can see: tree-scoped.
		{name: "go test", step: "test", cmd: "go test ./...", want: false},
		{name: "linter", step: "lint", cmd: "golangci-lint run --timeout=15m ./...", want: false},
		{name: "pipeline of direct tools", step: "lint", cmd: `gofmt -l . | awk '{print}' && go vet ./...`, want: false},
		{name: "git diff reads the worktree against HEAD's tree", step: "gen", cmd: "go generate ./... && git diff --exit-code", want: false},
		{name: "git status", step: "gen", cmd: "git status --porcelain", want: false},
		{name: "wrapped direct tool", step: "test", cmd: "timeout 600 env GOFLAGS=-mod=mod go test ./...", want: false},

		// History-reading git, however it is spelled.
		{name: "git log", step: "msg", cmd: "git log -1 --format=%B | commitlint", want: true},
		{name: "git -C dir log", step: "msg", cmd: "git -C . log -1", want: true},
		{name: "git -c k=v log", step: "msg", cmd: "git -c core.pager=cat log -1", want: true},
		{name: "git --git-dir x describe", step: "v", cmd: "git --git-dir .git describe --tags", want: true},
		{name: "git --no-pager show", step: "v", cmd: "git --no-pager show HEAD", want: true},
		{name: "git in a substitution", step: "v", cmd: "VERSION=$(git describe --tags) go build ./...", want: true},
		{name: "git in backticks", step: "v", cmd: "echo `git rev-parse HEAD`", want: true},
		{name: "unknown git subcommand (an alias) fails closed", step: "v", cmd: "git lg", want: true},
		{name: "bare git", step: "v", cmd: "git", want: true},
		{name: "git behind exec", step: "v", cmd: "exec git log", want: true},
		{name: "git behind env", step: "v", cmd: "env GIT_PAGER=cat git log", want: true},

		// Context the step is handed.
		{name: "WARDEN_CHANGED_FILES", step: "changed", cmd: `go vet $(echo "$WARDEN_CHANGED_FILES")`, want: true},
		{name: "WARDEN_BRANCH even when declared tree-safe", step: "b", cmd: `test "$WARDEN_BRANCH" = main && go test ./...`, treeSafe: true, want: true},

		// Opaque: a path, a wrapper or an interpreter. Commit-scoped unless declared tree-safe.
		{name: "script path", step: "check", cmd: "./scripts/check.sh", want: true},
		{name: "script path declared tree-safe", step: "check", cmd: "./scripts/check.sh", treeSafe: true, want: false},
		{name: "make", step: "test", cmd: "make test", want: true},
		{name: "make declared tree-safe", step: "test", cmd: "make test", treeSafe: true, want: false},
		{name: "just", step: "test", cmd: "just test", want: true},
		{name: "npm run", step: "test", cmd: "npm run test", want: true},
		{name: "npm test", step: "test", cmd: "npm test", want: true},
		{name: "pnpm in a subdirectory", step: "test", cmd: "cd web && pnpm test", want: true},
		{name: "sh file", step: "test", cmd: "sh scripts/test.sh", want: true},
		{name: "bash -c", step: "test", cmd: `bash -c "go test ./..."`, want: true},
		{name: "python file", step: "test", cmd: "python3 tools/check.py", want: true},
		{name: "go run", step: "test", cmd: "go run ./cmd/check", want: true},
		{name: "source", step: "test", cmd: ". ./env.sh && go test ./...", want: true},
		{name: "eval", step: "test", cmd: `eval "$CHECK"`, want: true},
		{name: "wrapper behind timeout", step: "test", cmd: "timeout 600 make test", want: true},
		{name: "path behind xargs", step: "test", cmd: "ls | xargs -n 1 ./check.sh", want: true},

		// A command word that is not a literal name is opaque: warden cannot
		// tell what it runs.
		{name: "variable as the command", step: "v", cmd: "$GIT log -1", want: true},
		{name: "variable as the command declared tree-safe", step: "v", cmd: "$GIT log -1", treeSafe: true, want: false},
		{name: "parameter expansion as the command", step: "v", cmd: "${GIT:-git} log -1", want: true},
		{name: "substitution as the command", step: "v", cmd: "$(echo git) log -1", want: true},
		{name: "backticks as the command", step: "v", cmd: "`echo git` log -1", want: true},
		{name: "variable behind a wrapper", step: "v", cmd: "timeout 60 $TOOL check", want: true},
		{name: "find -exec git", step: "v", cmd: `find . -name '*.go' -exec git log -1 {} \;`, want: true},
		{name: "find -execdir path", step: "v", cmd: `find . -execdir ./check.sh {} +`, want: true},
		{name: "find -exec direct tool", step: "fmt", cmd: `find . -name '*.go' -exec gofmt -l {} +`, want: false},
		{name: "xargs git", step: "v", cmd: "git ls-files | xargs git log -1", want: true},
		{name: "read is a builtin", step: "test", cmd: "read -r x < go.mod && go test ./...", want: false},
		{name: "a pipe inside single quotes is not a pipe", step: "lint", cmd: `awk '{print $1 | "sort"}' go.mod && go vet ./...`, want: false},

		// Declarations and built-ins win over tree_safe.
		{name: "declared commit-scoped beats tree-safe", step: "test", cmd: "go test ./...", declared: true, treeSafe: true, want: true},
		{name: "credentials", step: StepCredentials, treeSafe: true, want: true},
		{name: "rebase", step: StepRebase, want: true},
		{name: "agent", step: "review2", cmd: "go test ./...", agent: true, treeSafe: true, want: true},
		{name: "custom step without a command runs an external binary", step: "custom", want: true},
		{name: "custom step without a command declared tree-safe", step: "custom", treeSafe: true, want: false},
		{name: "built-in lint without a command", step: StepLint, want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := ResolvedPolicy{Hook: PrePush, Steps: []StepName{c.step}, Commands: map[string]string{}}
			if c.cmd != "" {
				p.Commands[string(c.step)] = c.cmd
			}
			if c.treeSafe {
				p.TreeSafeSteps = map[StepName]bool{c.step: true}
			}
			if c.declared {
				p.CommitScopedSteps = map[StepName]bool{c.step: true}
			}
			if c.agent {
				p.Agents = map[StepName]string{c.step: "claude"}
			}
			if got := p.CommitScoped(c.step); got != c.want {
				t.Errorf("%q: commit-scoped = %v, want %v", c.cmd, got, c.want)
			}
		})
	}
}

func TestCommitScoped_SecurityScanMode(t *testing.T) {
	p := ResolvedPolicy{Hook: PrePush, Steps: []StepName{StepSecurityScan}, Commands: map[string]string{"security-scan": "nox scan ."}}
	if !p.CommitScoped(StepSecurityScan) {
		t.Fatal("a delta scan measures against a base")
	}
	p.SecurityScan.Mode = ScanModeTotal
	if p.CommitScoped(StepSecurityScan) {
		t.Fatal("a total-mode scan of a direct tool reads only the tree")
	}
	if got := CommitScopedSteps(p); got != nil {
		t.Fatalf("CommitScopedSteps = %v", got)
	}
}

// The probe must record the executable that actually runs, not the keyword
// or wrapper in front of it (ADR 0010 §4).
func TestCommandExecutables(t *testing.T) {
	cases := map[string][]string{
		"go test ./...": {"go"},
		`gofmt -l . | awk '{print}' && go vet ./...`:      {"gofmt", "awk", "go"},
		"CGO_ENABLED=0 go build ./... ; make test":        {"go", "make"},
		"./scripts/check.sh || (cd sub && npm test)":      {"npm"},
		"golangci-lint run --timeout=15m ./...":           {"golangci-lint"},
		"test -z \"$(gofmt -l .)\"":                       {"test", "gofmt"},
		"":                                                nil,
		"go test ./... && go test -tags e2e ./e2e/":       {"go"},
		"nox scan . -severity-threshold high\n make lint": {"nox", "make"},
		"exec go test ./...":                              {"go"},
		"if go test ./...; then echo ok; fi":              {"go"},
		"while go test ./...; do :; done":                 {"go"},
		"! go vet ./...":                                  {"go"},
		"time go test ./...":                              {"go"},
		"time -p go test ./...":                           {"go"},
		"command -p go test ./...":                        {"go"},
		"timeout 600 go test ./...":                       {"timeout", "go"},
		"timeout -s KILL -k 5 600 go test ./...":          {"timeout", "go"},
		"timeout --signal=TERM 10m go test ./...":         {"timeout", "go"},
		"env GOFLAGS=-mod=mod go test ./...":              {"env", "go"},
		"env -i -u HOME PATH=/bin go test ./...":          {"env", "go"},
		"nice -n 10 go test ./...":                        {"nice", "go"},
		"nice -5 go test ./...":                           {"nice", "go"},
		"go list ./... | xargs -n 1 -P 4 go vet":          {"go", "xargs"},
		"find . -name '*.go' | xargs -I {} gofmt -l {}":   {"find", "xargs", "gofmt"},
		"nohup go test ./...":                             {"nohup", "go"},
		"timeout 600 env GOFLAGS=x nice -n 5 go test":     {"timeout", "env", "nice", "go"},
		"$GIT log -1":                                     nil,
		"${GIT:-git} log -1":                              nil,
		"$(echo git) log -1":                              nil,
		"`echo git` log -1":                               nil,
		"timeout 60 $TOOL check":                          {"timeout"},
		"VERSION=$(git describe) go build":                {"go", "git"},
		`find . -exec gofmt -l {} +`:                      {"find", "gofmt"},
		`find . -name x -exec git log {} \;`:              {"find", "git"},
		"git ls-files | xargs git log":                    {"git", "xargs"},
		"read -r x < go.mod; go test ./...":               {"go"},
		"go test ./... 2>&1 | tee out.log":                {"go", "tee"},
		"go test ./... &> out.log & wait":                 {"go"},
		"printf '%s' x | go vet":                          {"go"},
		"echo $((1+2)) && go test ./...":                  {"go"},
		`awk '{print $1 | "sort"}' f && go vet ./...`:     {"awk", "go"},
	}
	for cmd, want := range cases {
		if got := CommandExecutables(cmd); !slices.Equal(got, want) {
			t.Errorf("%q: executables = %v, want %v", cmd, got, want)
		}
	}
}
