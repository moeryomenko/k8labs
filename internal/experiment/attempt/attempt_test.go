package attempt

import (
	"strings"
	"testing"
)

func TestS08ReplacementNeverMixesAttempts(t *testing.T) {
	h := strings.Repeat("a", 64)
	a := Attempt{Format: "k8labs.attempt/v1", RunID: "r", BlockID: "b", AttemptID: "a", DesignDigest: h, BindingDigest: h, State: "interrupted", CleanupVerified: true, Cells: []Cell{{ID: "p01", AttemptID: "a", State: "interrupted"}}}
	if e := Validate(a, []string{"p01", "p02"}); e != nil {
		t.Fatal(e)
	}
	mixed := a
	mixed.Cells = []Cell{{ID: "p01", AttemptID: "other", State: "complete"}}
	if Validate(mixed, []string{"p01", "p02"}) == nil {
		t.Fatal("mixed attempts accepted")
	}
	if ReplacementAllowed(a, "a", true, true) == nil || ReplacementAllowed(a, "new", false, true) == nil || ReplacementAllowed(a, "new", true, false) == nil {
		t.Fatal("invalid replacement accepted")
	}
	if e := ReplacementAllowed(a, "new", true, true); e != nil {
		t.Fatal(e)
	}
}
