package bootstrap

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
)

// Inputs holds the already acquired bootstrap inputs. Callers must verify the
// source lock and artifact digests before using the rendered output. Material
// includes private key bytes and must not be logged.
type Inputs struct {
	CoreComponents, ProviderDeployment, ProviderWebhooks, ProviderRelease []byte
	Corefile, HostEndpoint, ProviderImage                                 string
	Material                                                              Material
}

// Prepared contains rendered inputs only. It does not assert that a cluster is
// available or safe to mutate; Secrets contain private key material.
type Prepared struct {
	CoreComponents, ProviderDeployment, ProviderWebhooks, ProviderRelease []byte
	NetworkPolicy                                                         []byte
	Corefile                                                              string
	Secrets                                                               [][]byte
	ReleaseTree                                                           ReleaseTree
	coreSourceDigest, providerImage                                       string
	fingerprint                                                           string
}

// Prepare validates and renders bootstrap inputs without filesystem or network
// access. On error no partial result is returned.
func Prepare(in Inputs) (Prepared, error) {
	secrets, err := Credentials(in.Material)
	if err != nil {
		return Prepared{}, fmt.Errorf("credentials: %w", err)
	}

	core, err := CoreComponents(in.CoreComponents)
	if err != nil {
		return Prepared{}, fmt.Errorf("core components: %w", err)
	}

	corefile, err := Corefile(in.Corefile, in.HostEndpoint)
	if err != nil {
		return Prepared{}, fmt.Errorf("CoreDNS: %w", err)
	}

	deployment, webhooks, err := PatchProvider(
		in.ProviderDeployment,
		in.ProviderWebhooks,
		in.ProviderImage,
		in.Material.Address,
		in.Material.ServerName,
	)
	if err != nil {
		return Prepared{}, fmt.Errorf("provider: %w", err)
	}

	release, err := FilterRelease(in.ProviderRelease)
	if err != nil {
		return Prepared{}, fmt.Errorf("provider release: %w", err)
	}

	policy, err := ManagerNetworkPolicy(in.Material.Address, in.HostEndpoint)
	if err != nil {
		return Prepared{}, fmt.Errorf("network policy: %w", err)
	}

	hash := sha256.Sum256(in.CoreComponents)
	plan := Prepared{
		CoreComponents:     core,
		ProviderDeployment: deployment,
		ProviderWebhooks:   webhooks,
		ProviderRelease:    release,
		NetworkPolicy:      policy,
		Corefile:           corefile,
		Secrets:            secrets,
		coreSourceDigest:   hex.EncodeToString(hash[:]),
		providerImage:      in.ProviderImage,
	}
	plan.fingerprint = preparedFingerprint(plan)

	return plan, nil
}

func preparedFingerprint(plan Prepared) string {
	hash := sha256.New()

	values := append(
		make([][]byte, 0, 8+len(plan.Secrets)),
		[][]byte{
			plan.CoreComponents,
			plan.ProviderDeployment,
			plan.ProviderWebhooks,
			plan.ProviderRelease,
			plan.NetworkPolicy,
			[]byte(plan.Corefile),
			[]byte(plan.coreSourceDigest),
			[]byte(plan.providerImage),
		}...)

	values = append(values, plan.Secrets...)
	for _, value := range values {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(value)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write(value)
	}

	return hex.EncodeToString(hash.Sum(nil))
}
