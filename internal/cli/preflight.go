// Package cli implements the offline experiment command surface.
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/moeryomenko/k8labs/internal/experiment/preflight"
	"github.com/moeryomenko/k8labs/internal/kube"
)

func registerPreflight(experiment *cobra.Command) {
	var (
		kubePath, kubeContext, clusterUID, preflightPlan string
		workerRefs                                       []string
	)

	pre := &cobra.Command{Use: commandPreflight, Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		offline, _ := c.Flags().GetBool("offline")
		if offline {
			return fmt.Errorf("experiment preflight requires live observation; --offline prevents it")
		}

		if missingPreflightInputs(kubePath, kubeContext, clusterUID, preflightPlan) || len(workerRefs) != 3 {
			return UsageError{
				fmt.Errorf("--plan, --kubeconfig, --context, --cluster-uid and three --worker NAME=UID values are required"),
			}
		}

		if err := validatePlan(preflightPlan); err != nil {
			return err
		}

		refs := make([]preflight.WorkerRef, 0, 3)

		for _, entry := range workerRefs {
			parts := strings.SplitN(entry, "=", 2)
			if invalidWorkerPair(parts) {
				return UsageError{fmt.Errorf("invalid worker reference")}
			}

			refs = append(refs, preflight.WorkerRef{Name: parts[0], UID: types.UID(parts[1])})
		}

		scheme := runtime.NewScheme()
		if err := corev1.AddToScheme(scheme); err != nil {
			return err
		}

		ctx, cancel := context.WithTimeout(c.Context(), 15*time.Second)
		defer cancel()

		w, err := kube.OpenWorkload(
			ctx,
			kubePath,
			kubeContext,
			scheme,
			kube.Identity{SystemNamespaceUID: types.UID(clusterUID)},
		)
		if err != nil {
			return err
		}

		slots, err := preflight.FreeSlots(ctx, w, refs)
		if err != nil {
			return err
		}

		return json.NewEncoder(c.OutOrStdout()).
			Encode(map[string]any{commandStatus: "incomplete", fieldReadOnly: true, "slots": slots, "unresolved": []string{"scheduler feasibility and concurrent drift", "scheduler profile and ownership", "binding and freeze admission"}})
	}}
	pre.Flags().StringVar(&preflightPlan, planCommand, "", "smoke design")
	pre.Flags().StringVar(&kubePath, "kubeconfig", "", "absolute workload kubeconfig")
	pre.Flags().StringVar(&kubeContext, "context", "", "explicit workload context")
	pre.Flags().StringVar(&clusterUID, "cluster-uid", "", "expected kube-system UID")
	pre.Flags().StringArrayVar(&workerRefs, "worker", nil, "expected NAME=UID (three required)")
	experiment.AddCommand(pre)
}

func invalidWorkerPair(parts []string) bool {
	return len(parts) != 2 || parts[0] == "" || parts[1] == ""
}

func missingPreflightInputs(kubePath, kubeContext, clusterUID, preflightPlan string) bool {
	return kubePath == "" || kubeContext == "" || clusterUID == "" || preflightPlan == ""
}
