package phase8

import (
	"reflect"
	"testing"
)

func TestBoundedPilotBracket(t *testing.T) {
	limits, err := PlanLimits(100, 1000, 2, 8)
	if err != nil || !reflect.DeepEqual(limits, []int{100, 200, 400, 800, 1000}) {
		t.Fatalf("limits %v: %v", limits, err)
	}

	trials := []Trial{{100, BreachesSLO, ""}, {200, Invalid, ""}, {400, MeetsSLO, ""}}

	bracket, err := EvaluateTrials(trials, 1000)
	if err != nil || bracket.PassingMillicores != 400 || bracket.FailingBelowMillicores == nil ||
		*bracket.FailingBelowMillicores != 100 {
		t.Fatalf("bracket %+v: %v", bracket, err)
	}

	if _, err = EvaluateTrials(trials[:2], 1000); err == nil {
		t.Fatal("unsatisfied SLO accepted")
	}

	if _, err = EvaluateTrials([]Trial{{400, MeetsSLO, ""}, {400, MeetsSLO, ""}}, 1000); err == nil {
		t.Fatal("repeated trial accepted")
	}

	if _, err = EvaluateTrials([]Trial{{1001, MeetsSLO, ""}}, 1000); err == nil {
		t.Fatal("capacity exceeded")
	}

	if _, err = PlanLimits(100, 1000, 1, 8); err == nil {
		t.Fatal("non-growing search accepted")
	}
}
