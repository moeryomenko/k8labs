package migration

import (
	"encoding/json"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAcceptanceInventory checks fixture IDs and verifies their named tests exist.
func TestAcceptanceInventory(t *testing.T) {
	b, err := os.ReadFile("../../testdata/migration/proposed/acceptance-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		ID   string `json:"id"`
		Area string `json:"area"`
	}
	if err = json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct{ file, function string }{
		"P01": {"internal/experiment/placement/placement_test.go", "TestP01StableCapacity"},
		"P02": {"internal/experiment/placement/placement_test.go", "TestP02MissingUID"},
		"P03": {"internal/experiment/placement/placement_test.go", "TestP03ReplacementUID"},
		"P04": {"internal/experiment/placement/placement_test.go", "TestP04TwoSecondsInMilliseconds"},
		"P05": {"internal/experiment/placement/placement_test.go", "TestP05EqualTimestampsCensored"},
		"P06": {"internal/experiment/placement/placement_test.go", "TestP06EmptyTopologyDomain"},
		"P07": {"internal/experiment/placement/placement_test.go", "TestP07TwoWorkersBlocked"},
		"P08": {"internal/experiment/placement/placement_test.go", "TestP08WatchExpiryInvalidatesContinuity"},
		"P09": {"internal/experiment/placement/placement_test.go", "TestP09ProfileDriftBlocked"},
		"P10": {"internal/experiment/placement/placement_test.go", "TestP10UnexpectedRejection"},
		"G01": {"internal/experiment/run/simulate_test.go", "TestG01RejectsSkippedSelection"},
		"G02": {"internal/experiment/run/simulate_test.go", "TestG02CompiledSuiteCleanupBlocksRootUntilRecovery"},
		"G03": {"internal/experiment/run/simulate_test.go", "TestG03CompiledSyntheticRegressionPublishedOnce"},
		"G04": {"internal/experiment/run/simulate_test.go", "TestG04CancellationFencesChildProcessGroup"},
		"G05": {"internal/experiment/run/simulate_test.go", "TestG05RejectsRetry"},
		"G06": {"internal/experiment/run/fault_subprocess_test.go", "TestReportFromEarlierAttemptRejected"},
		"S01": {"internal/cli/freeze_validation_test.go", "TestS01QuotaDesignAndObserverStatusesCLI"},
		"S02": {"internal/experiment/admission/admission_test.go", "TestS02QuotaCapabilityBlocksFallback"},
		"S03": {"internal/experiment/admission/admission_test.go", "TestS03RequiredObserverLossInvalid"},
		"S04": {"internal/guest/tuning/session_test.go", "TestS04InterruptedRestoresActualModeAndOwnedGroup"},
		"S05": {"internal/guest/tuning/session_test.go", "TestS05FailedRestoreBlocksNewWrites"},
		"S06": {"internal/cli/freeze_validation_test.go", "TestS06CPUFreezeValidationCLI"},
		"S07": {"internal/cli/analysis_contamination_test.go", "TestS07ConfirmatoryEligibilityCLIRejectsWholeBlock"},
		"S08": {"internal/experiment/attempt/materialize_test.go", "TestS08ReplacementMaterializationRecoversWithoutMixing"},
		"L01": {"internal/lab/policy_test.go", "TestL01HealthyUpNoop"},
		"L02": {"internal/compat/inspection_concurrent_test.go", "TestL02ReadOnlyInspectionDuringPublication"},
		"L03": {"internal/lab/policy_test.go", "TestL03ExactForeignOwner"},
		"L04": {"internal/snapshot/publish_test.go", "TestPublicationBlocksMissingInventory"},
		"L05": {"internal/experiment/run/lease_integration_test.go", "TestL05InheritedRunLeaseBlocksDownUntilChildDies"},
		"L06": {"internal/lab/policy_test.go", "TestL06MissingNamedRestoreCannotCreate"},
		"L07": {"tests/l07/l07_test.go", "TestL07UnixLostAcknowledgment"},
		"L08": {"internal/lab/policy_test.go", "TestL08LockInodePersists"},
		"L09": {"internal/lab/policy_test.go", "TestL09MissingSentinelNotFullRecovery"},
		"R01": {"internal/reconcile/acceptance_test.go", "TestR01WaitPreventsDownstreamWrite"},
		"R02": {"internal/reconcile/acceptance_test.go", "TestR02DuplicateAndUnknown"},
		"R03": {"internal/reconcile/acceptance_test.go", "TestR03Stall"},
		"R04": {"internal/reconcile/runtime_testing_test.go", "TestR04RuntimeTestingLiveOwner"},
		"R05": {"internal/reconcile/acceptance_test.go", "TestR05HostBootstrapWithoutKubeconfig"},
		"R06": {"internal/reconcile/acceptance_test.go", "TestR06InterruptedMeasurementRestoresWithoutRedispatch"},
		"R07": {"internal/reconcile/acceptance_test.go", "TestR07ExplicitDown"},
		"R08": {"internal/reconcile/runtime_testing_test.go", "TestR08RuntimeTestingSeparateClients"},
		"R09": {"internal/reconcile/acceptance_test.go", "TestR09CancelWaitAndFailedRecoveryStaysDirty"},
	}
	if len(cases) != 42 || len(tests) != len(cases) {
		t.Fatalf("acceptance ID count mismatch: %d %d", len(cases), len(tests))
	}
	seen := map[string]bool{}
	used := map[string]bool{}
	for _, c := range cases {
		item, ok := tests[c.ID]
		if !ok || seen[c.ID] || item.file == "" || !strings.HasPrefix(item.function, "Test") || used[item.file+":"+item.function] {
			t.Fatalf("invalid test mapping for %s", c.ID)
		}
		seen[c.ID] = true
		used[item.file+":"+item.function] = true
		fullPath := filepath.Join("../..", item.file)
		if !strings.HasSuffix(fullPath, "_test.go") {
			t.Fatalf("not a test file: %s", fullPath)
		}
		selected, err := build.Default.MatchFile(filepath.Dir(fullPath), filepath.Base(fullPath))
		if err != nil || !selected {
			t.Fatalf("test excluded by build constraints: %s (%v)", fullPath, err)
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("../..", item.file), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == item.function && fn.Body != nil && len(fn.Body.List) > 0 && fn.Type.Params != nil && len(fn.Type.Params.List) == 1 && len(fn.Type.Params.List[0].Names) == 1 && fn.Type.Results == nil {
				ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
				if !ok {
					continue
				}
				selector, ok := ptr.X.(*ast.SelectorExpr)
				if !ok || selector.Sel.Name != "T" {
					continue
				}
				pkg, ok := selector.X.(*ast.Ident)
				found = ok && pkg.Name == "testing"
			}
		}
		if !found {
			t.Fatalf("test not found: %s %s", item.file, item.function)
		}
	}
}
