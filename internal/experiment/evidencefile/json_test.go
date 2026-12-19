package evidencefile

import "testing"

func TestValidateJSON(t *testing.T) {
	if err := ValidateJSON([]byte(`{"a":[{"x":1}]}`), 100); err != nil {
		t.Fatal(err)
	}

	for _, raw := range [][]byte{[]byte(`{"a":{"x":1,"x":2}}`), []byte(`{} {}`), []byte(`{} junk`), {0xff}, []byte(`{"a":`)} {
		if err := ValidateJSON(raw, 100); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}

	if err := ValidateJSON([]byte(`{}`), 1); err == nil {
		t.Fatal("oversize accepted")
	}
}
