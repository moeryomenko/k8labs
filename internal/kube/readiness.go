package kube

import (
	"context"
	"errors"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Discovery is the read-only discovery surface required by the bootstrapper.
type Discovery interface {
	ServerResourcesForGroupVersion(string) (*metav1.APIResourceList, error)
}
type RequiredResource struct {
	Resource schema.GroupVersionResource
	Verbs    []string
}

// DiscoveryReady is a single read-only pass. A missing resource or verb means
// wait; transport or authorization errors are returned to the caller.
func DiscoveryReady(d Discovery, requirements []RequiredResource) (bool, error) {
	if d == nil || len(requirements) == 0 {
		return false, errors.New("missing discovery requirements")
	}

	cache := map[string]*metav1.APIResourceList{}
	for _, need := range requirements {
		ready, err := discoveryRequirementReady(d, cache, need)
		if err != nil {
			return false, err
		}

		if !ready {
			return false, nil
		}
	}

	return true, nil
}

func discoveryRequirementReady(
	d Discovery,
	cache map[string]*metav1.APIResourceList,
	need RequiredResource,
) (bool, error) {
	if need.Resource.Version == "" || need.Resource.Resource == "" {
		return false, errors.New("invalid discovery requirement")
	}

	gv := need.Resource.GroupVersion().String()

	list, ok := cache[gv]
	if !ok {
		var err error

		list, err = d.ServerResourcesForGroupVersion(gv)
		if apierrors.IsNotFound(err) {
			return false, nil
		}

		if err != nil {
			return false, err
		}

		if list == nil {
			return false, errors.New("empty discovery response")
		}

		cache[gv] = list
	}

	return apiResourceSupports(list, need), nil
}

func apiResourceSupports(list *metav1.APIResourceList, need RequiredResource) bool {
	for i := range list.APIResources {
		item := &list.APIResources[i]
		if item.Name != need.Resource.Resource {
			continue
		}

		verbs := map[string]bool{}
		for _, v := range item.Verbs {
			verbs[v] = true
		}

		for _, v := range need.Verbs {
			if !verbs[v] {
				return false
			}
		}

		return true
	}

	return false
}

// DeploymentReady rechecks the cluster binding before reading the workload or
// management deployment through the caller-specified direct reader.
func DeploymentReady(ctx context.Context, reader client.Reader, cluster Identity, key client.ObjectKey) (bool, error) {
	if reader == nil || key.Name == "" || key.Namespace == "" {
		return false, errors.New("missing deployment identity")
	}

	if err := verify(ctx, reader, cluster); err != nil {
		return false, err
	}

	var d appsv1.Deployment
	if err := reader.Get(ctx, key, &d); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}

		return false, err
	}

	return deploymentReadiness(&d)
}

func deploymentReadiness(d *appsv1.Deployment) (bool, error) {
	if d.UID == "" || d.Generation < 1 {
		return false, errors.New("unknown deployment identity")
	}

	replicas := int32(1)
	if d.Spec.Replicas != nil {
		replicas = *d.Spec.Replicas
	}

	if replicas < 1 {
		return false, errors.New("deployment has no desired replicas")
	}

	if d.Status.ObservedGeneration < d.Generation || d.Status.ReadyReplicas < replicas ||
		d.Status.AvailableReplicas < replicas {
		return false, nil
	}

	for _, condition := range d.Status.Conditions {
		if condition.Type == appsv1.DeploymentAvailable {
			return condition.Status == "True", nil
		}
	}

	return false, nil
}
