package attempt

import (
	"strings"
	"testing"
)

func TestS08ReplacementNeverMixesAttempts(t *testing.T) {
	h := strings.Repeat("a", 64)

	a := Attempt{
		Format:          attemptSchemaV1,
		RunID:           "r",
		BlockID:         "b",
		AttemptID:       "a",
		DesignDigest:    h,
		BindingDigest:   h,
		State:           statusInterrupted,
		CleanupVerified: true,
		Cells:           []Cell{{ID: firstProfileID, AttemptID: "a", State: statusInterrupted}},
	}
	if e := Validate(a, []string{firstProfileID, secondProfileID}); e != nil {
		t.Fatal(e)
	}

	mixed := a

	mixed.Cells = []Cell{{ID: firstProfileID, AttemptID: "other", State: statusComplete}}
	if Validate(mixed, []string{firstProfileID, secondProfileID}) == nil {
		t.Fatal("mixed attempts accepted")
	}

	if ReplacementAllowed(a, "a", true, true) == nil || ReplacementAllowed(a, "new", false, true) == nil ||
		ReplacementAllowed(a, "new", true, false) == nil {
		t.Fatal("invalid replacement accepted")
	}

	if e := ReplacementAllowed(a, "new", true, true); e != nil {
		t.Fatal(e)
	}
}
