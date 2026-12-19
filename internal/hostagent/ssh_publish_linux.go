//go:build linux

package hostagent

import (
	"bytes"
	"context"
	"errors"

	"golang.org/x/crypto/ssh"
)

// PublishSSHKey creates a private ssh directory under an owned root without
// replacing existing keys. The fence remains held throughout publication.
func PublishSSHKey(ctx context.Context, parent string, privateKey, publicKey []byte, fence Fence) (string, error) {
	if err := validateSSHKey(privateKey, publicKey); err != nil {
		return "", err
	}

	return publishPrivateDirectory(
		ctx,
		parent,
		"ssh",
		".ssh-",
		[]credentialFile{{"id_ed25519", privateKey}, {"id_ed25519.pub", publicKey}},
		fence,
	)
}

func validateSSHKey(privateKey, publicKey []byte) error {
	if len(privateKey) == 0 || len(privateKey) > 65536 || len(publicKey) == 0 || len(publicKey) > 65536 {
		return errors.New("invalid SSH key size")
	}

	signer, err := ssh.ParsePrivateKey(privateKey)
	if err != nil {
		return errors.New("invalid SSH private key")
	}

	public, _, _, rest, err := ssh.ParseAuthorizedKey(publicKey)
	if err != nil || len(bytes.TrimSpace(rest)) != 0 || public.Type() != ssh.KeyAlgoED25519 ||
		!bytes.Equal(public.Marshal(), signer.PublicKey().Marshal()) {
		return errors.New("SSH key pair mismatch")
	}

	return nil
}
