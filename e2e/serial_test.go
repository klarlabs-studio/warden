package e2e

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

const (
	usesEngine  = "uses the machine's container engine, which all tests share"
	usesWatcher = "waits for a watcher that runs its checks in the shared container engine"
)

// serialTests are the tests that run one after the other, each with its reason.
// All others run side by side.
var serialTests = map[string]string{
	"TestGoldenFleet_AgentEnvIsScrubbed":                         usesEngine,
	"TestGoldenFleet_ContainerEvidenceRequiresObservedExecution": usesEngine,
	"TestGoldenFleet_FeedbackAfterAWatcherCrash":                 usesWatcher,
	"TestGoldenFleet_FeedbackBeforeTheFirstSnapshot":             usesWatcher,
	"TestGoldenFleet_FeedbackFollowsACommitDuringACheck":         usesWatcher,
	"TestGoldenFleet_FeedbackPerWorktree":                        usesWatcher,
	"TestGoldenFleet_FeedbackStatusMatchesReality":               usesWatcher,
	"TestGoldenFleet_GateIgnoresForgedFeedback":                  usesWatcher,
	"TestGoldenFleet_LiveContainerWatchChecksTheWorkingTree":     usesWatcher,
	"TestGoldenFleet_LiveContainerWatchCommitDuringACheck":       usesWatcher,
	"TestGoldenFleet_LiveContainerWatchExcludesIgnoredFiles":     usesWatcher,
	"TestGoldenFleet_MinProfileStrictPassesOnARealStrictNote":    usesEngine,
	"TestGoldenFleet_PerWorkspaceInContainer":                    usesEngine,
	"TestGoldenFleet_RetaggedImageReEvaluatesTheStagedWatch":     usesWatcher,
	"TestGoldenFleet_SARIFFindingsMatchTheReport":                usesWatcher,
	"TestGoldenFleet_SARIFIgnoredWithANote":                      usesWatcher,
	"TestGoldenFleet_SARIFOnAPassIsNotRead":                      usesWatcher,
	"TestGoldenFleet_SARIFOutOfTreePathIsAConfigError":           usesEngine,
	"TestGoldenFleet_SkippedAgentStepIsNotExecuted":              usesEngine,
	"TestGoldenFleet_StagedPredictionIsLocalExactAndInvalidated": usesWatcher,
	"TestGoldenFleet_StrictConformanceNeedsNetworkNone":          usesEngine,
	"TestE2E_ExistingHookOnATerminal":                            "types into a terminal and waits for each prompt",
	"TestE2E_RunHistoryNeverWaitsForTheLock":                     "measures how long a run takes",
	"TestE2E_RunHistoryOfAnInterruptedRun":                       "measures how soon an interrupted run ends",
	"TestGoldenFleet_GitPushAsksOnTheControllingTerminal":        "answers a prompt on a terminal, which has a time limit",
	"TestGoldenFleet_LanesShowEachStateAsItIsToday":              "one of its steps runs into a time limit, the others must not",
	"TestGoldenFleet_PerWorkspaceStepOverItsBudgetIsTimedOut":    "one of its steps runs into a time limit, the others must not",
}

// maxSerial is how many tests may run alone. The suite is the longest part of
// the gate, so a new one is a decision: raise the number together with it.
const maxSerial = 27

// TestSerialTestsAreNamed: a test either starts with t.Parallel() or stands in
// serialTests with a reason, never both, so the slow list cannot grow unseen.
func TestSerialTestsAreNamed(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test files: %v", err)
	}
	found := map[string]bool{}
	for _, file := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !isTest(fn) {
				continue
			}
			name := fn.Name.Name
			found[name] = true
			reason, serial := serialTests[name]
			switch parallel := startsParallel(fn); {
			case serial && parallel:
				t.Errorf("%s calls t.Parallel() and is in serialTests", name)
			case serial && reason == "":
				t.Errorf("%s is in serialTests without a reason", name)
			case !serial && !parallel:
				t.Errorf("%s: start it with t.Parallel(), or name it in serialTests with the reason why it runs alone", name)
			}
		}
	}
	for name := range serialTests {
		if !found[name] {
			t.Errorf("serialTests names %s, which does not exist", name)
		}
	}
	if len(serialTests) != maxSerial {
		t.Errorf("%d tests run alone, maxSerial says %d", len(serialTests), maxSerial)
	}
}

func isTest(fn *ast.FuncDecl) bool {
	params := fn.Type.Params.List
	if len(fn.Name.Name) < 5 || fn.Name.Name[:4] != "Test" || len(params) != 1 {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "T"
}

func startsParallel(fn *ast.FuncDecl) bool {
	if len(fn.Body.List) == 0 {
		return false
	}
	stmt, ok := fn.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := stmt.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Parallel"
}
