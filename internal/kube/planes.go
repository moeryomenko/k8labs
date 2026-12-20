// Package kube keeps management and workload client bindings distinct.
package kube

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Identity uses the observed kube-system namespace UID as an explicit binding
// sentinel. It is not a substitute for authenticating the API endpoint.
type (
	Identity   struct{ SystemNamespaceUID types.UID }
	Management struct {
		Client   client.Client
		Reader   client.Reader
		Identity Identity
	}
)

type Workload struct {
	Client   client.Client
	Reader   client.Reader
	Identity Identity
}

func verify(ctx context.Context, reader client.Reader, expected Identity) error {
	if reader == nil || expected.SystemNamespaceUID == "" {
		return errors.New("missing cluster reader or identity")
	}

	var ns corev1.Namespace
	if err := reader.Get(ctx, client.ObjectKey{Name: kubeSystemNamespace}, &ns); err != nil {
		return err
	}

	if ns.UID != expected.SystemNamespaceUID {
		return fmt.Errorf("cluster identity mismatch")
	}

	return nil
}

// BindManagement and BindWorkload expect clients made from authenticated,
// explicitly selected kubeconfigs and a direct, uncached API reader.
func BindManagement(ctx context.Context, c client.Client, reader client.Reader, id Identity) (Management, error) {
	if c == nil {
		return Management{}, errors.New("missing management client")
	}

	if err := verify(ctx, reader, id); err != nil {
		return Management{}, err
	}

	return Management{c, reader, id}, nil
}

func BindWorkload(ctx context.Context, c client.Client, reader client.Reader, id Identity) (Workload, error) {
	if c == nil {
		return Workload{}, errors.New("missing workload client")
	}

	if err := verify(ctx, reader, id); err != nil {
		return Workload{}, err
	}

	return Workload{c, reader, id}, nil
}

// VerifyIdentity rechecks the management binding using its direct API reader.
func (m Management) VerifyIdentity(ctx context.Context) error {
	return verify(ctx, m.Reader, m.Identity)
}

// VerifyIdentity rechecks the workload binding using its direct API reader.
func (w Workload) VerifyIdentity(ctx context.Context) error {
	return verify(ctx, w.Reader, w.Identity)
}

func Distinct(m Management, w Workload) error {
	if m.Client == nil || w.Client == nil || m.Identity.SystemNamespaceUID == "" || w.Identity.SystemNamespaceUID == "" ||
		m.Identity == w.Identity {
		return errors.New("management and workload identities must be distinct")
	}

	return nil
}
