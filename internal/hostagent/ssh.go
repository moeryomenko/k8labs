package hostagent

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"

	"golang.org/x/crypto/ssh"
)

// NewSSHKey generates an in-memory OpenSSH key pair. The private key must be
// kept secret; the caller must use an owned, fenced publication path.
func NewSSHKey() (privateKey, publicKey []byte, err error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}

	block, err := ssh.MarshalPrivateKey(private, "k8labs-host-agent")
	if err != nil {
		return nil, nil, err
	}

	pub, err := ssh.NewPublicKey(public)
	if err != nil {
		return nil, nil, err
	}

	return pem.EncodeToMemory(block), ssh.MarshalAuthorizedKey(pub), nil
}
