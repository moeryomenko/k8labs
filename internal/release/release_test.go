package release

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/moeryomenko/k8labs/internal/guest"
)

func TestVersionManifestAndMismatch(t *testing.T) {
	b, err := JSON()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.HasSuffix(b, []byte("\n")) {
		t.Fatal("missing newline")
	}

	var m Manifest
	if err = json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}

	if err = Verify(m); err != nil {
		t.Fatal(err)
	}

	if m.Schemas.GuestProtocol != guest.Version {
		t.Fatal("guest protocol version drift")
	}

	m.Components.Guest = "different"
	if err = Verify(m); err == nil {
		t.Fatal("mismatch accepted")
	}
}
