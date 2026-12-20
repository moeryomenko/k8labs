package lockfile

import (
	"os"
	"testing"
)

func TestHistoricalLock(t *testing.T) {
	b, e := os.ReadFile("../../tests/cli-fixtures/versions.lock.yaml")
	if e != nil {
		t.Fatal(e)
	}

	c, e := Canonical(b)
	if e != nil || len(c) != 11808 {
		t.Fatalf("length=%d err=%v", len(c), e)
	}

	d, e := Digest(b)
	if e != nil || d != "8d907f91dadb3a50ecc4142f253a6036201ffd50e7713bce78b8779f2a6fd9af" {
		t.Fatalf("digest=%s err=%v", d, e)
	}
}
