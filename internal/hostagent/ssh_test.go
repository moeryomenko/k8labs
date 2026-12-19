package hostagent

import (
	"bytes"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestNewSSHKeyIsMatchingEd25519(t *testing.T) {
	private, public, err := NewSSHKey()
	if err != nil {
		t.Fatal(err)
	}

	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}

	parsed, _, _, rest, err := ssh.ParseAuthorizedKey(public)
	if err != nil || len(rest) != 0 {
		t.Fatalf("invalid public key: %v", err)
	}

	if parsed.Type() != ssh.KeyAlgoED25519 || !bytes.Equal(parsed.Marshal(), signer.PublicKey().Marshal()) {
		t.Fatal("key pair does not match")
	}
}
