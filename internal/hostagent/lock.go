package hostagent

import (
	"encoding/json"
	"errors"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

// LockedImage returns the one HostAgent provider image from a validated lock.
func LockedImage(raw []byte) (string, error) {
	if err := lockfile.Validate(raw); err != nil {
		return "", err
	}

	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		return "", err
	}

	var lock struct {
		Images []struct {
			ID        string `json:"id"`
			Reference string `json:"reference"`
		} `json:"oci_images"`
	}
	if err := json.Unmarshal(canonical, &lock); err != nil {
		return "", err
	}

	image := ""

	for _, entry := range lock.Images {
		if entry.ID != "cluster-api-hypervisor" {
			continue
		}

		if image != "" {
			return "", errors.New("duplicate HostAgent image")
		}

		image = entry.Reference
	}

	if image == "" {
		return "", errors.New("HostAgent image missing from lock")
	}

	return image, nil
}
