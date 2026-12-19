// Package cli implements the offline experiment command surface.
package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/experiment/attempt"
	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/experiment/freeze"
	"github.com/moeryomenko/k8labs/internal/experiment/plan"
	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

func registerInspection(experiment *cobra.Command) {
	registerCPUValidation(experiment)

	var validationPath string

	validate := &cobra.Command{Use: "validate", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		return runInspectValidate(c, validationPath)
	}}
	validate.Flags().StringVar(&validationPath, planCommand, "", "design path")
	experiment.AddCommand(validate)

	var attemptPath, inspectPlan, inspectBinding string

	inspect := &cobra.Command{Use: "inspect", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		return runInspectAttempt(c, attemptPath, inspectPlan, inspectBinding)
	}}
	inspect.Flags().StringVar(&attemptPath, "attempt", "", "attempt manifest")
	inspect.Flags().StringVar(&inspectBinding, "binding", "", "binding manifest")
	inspect.Flags().StringVar(&inspectPlan, planCommand, "", "design path")
	experiment.AddCommand(inspect)
}

func runInspectValidate(c *cobra.Command, validationPath string) error {
	if validationPath == "" {
		return UsageError{fmt.Errorf("--plan is required")}
	}

	caseID, phase, err := validateAnyPlan(validationPath)
	if err != nil {
		return err
	}

	return json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{statusValid: true, "case": caseID, fieldPhase: phase})
}

func runInspectAttempt(c *cobra.Command, attemptPath, inspectPlan, inspectBinding string) error {
	if attemptPath == "" || inspectPlan == "" || inspectBinding == "" {
		return UsageError{fmt.Errorf("--attempt, --plan and --binding are required")}
	}

	if err := validatePlan(inspectPlan); err != nil {
		return err
	}

	a, err := readInspectAttempt(attemptPath)
	if err != nil {
		return err
	}

	if err := checkAttemptIdentity(a, inspectPlan, inspectBinding); err != nil {
		return err
	}

	return json.NewEncoder(c.OutOrStdout()).
		Encode(map[string]any{"identity_consistent": true, "attempt": a, fieldReadOnly: true, "live_identity_verified": false, "evidence_complete_verified": false})
}

func readInspectAttempt(path string) (attempt.Attempt, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return attempt.Attempt{}, err
	}

	var a attempt.Attempt

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&a); err != nil {
		return attempt.Attempt{}, err
	}

	var extra any
	if err = dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return attempt.Attempt{}, fmt.Errorf("trailing attempt data")
	}

	if err := attempt.Validate(a, []string{"p01", "p02"}); err != nil {
		return attempt.Attempt{}, err
	}

	return a, nil
}

func checkAttemptIdentity(a attempt.Attempt, inspectPlan, inspectBinding string) error {
	planBytes, err := os.ReadFile(inspectPlan)
	if err != nil {
		return err
	}

	sum := sha256.Sum256(planBytes)

	planHash := hex.EncodeToString(sum[:])
	if a.DesignDigest != planHash || a.BlockID != "b001" {
		return fmt.Errorf("attempt does not match design")
	}

	bindingBytes, err := os.ReadFile(inspectBinding)
	if err != nil {
		return err
	}

	return validateSavedBinding(&a, planHash, bindingBytes)
}

func validateSavedBinding(a *attempt.Attempt, planHash string, bindingBytes []byte) error {
	var saved binding.Binding
	if err := json.Unmarshal(bindingBytes, &saved); err != nil {
		return err
	}

	canonicalBinding, bindingHash, err := binding.Freeze(saved)
	if err != nil {
		return err
	}

	if !bytes.Equal(canonicalBinding, bindingBytes) || saved.DesignDigest != planHash || bindingHash != a.BindingDigest {
		return fmt.Errorf("binding identity mismatch")
	}

	return nil
}

func registerCPUValidation(experiment *cobra.Command) {
	var cpuPolicyPath, cpuSizePath, cpuRenderedPath string

	validateCPU := &cobra.Command{
		Use:  "validate-cpu-freeze",
		Args: args(0),
		RunE: func(c *cobra.Command, _ []string) error {
			if cpuPolicyPath == "" || cpuSizePath == "" || cpuRenderedPath == "" {
				return UsageError{fmt.Errorf("--cpu-policies, --sample-size and --rendered are required")}
			}

			var (
				policies freeze.CPUPolicies
				size     freeze.CPUSize
				rendered map[string]freeze.CPUValues
			)
			for _, input := range []struct {
				path   string
				target any
			}{{cpuPolicyPath, &policies}, {cpuSizePath, &size}, {cpuRenderedPath, &rendered}} {
				data, err := os.ReadFile(input.path)
				if err != nil {
					return err
				}

				if err := json.Unmarshal(data, input.target); err != nil {
					return err
				}
			}

			if err := freeze.ValidateCPUPolicies(policies, rendered); err != nil {
				return err
			}

			if err := freeze.ValidateCPUSize(size); err != nil {
				return err
			}

			return json.NewEncoder(c.OutOrStdout()).
				Encode(map[string]any{statusValid: true, modeSynthetic: size.Synthetic, fieldLiveExecutionQualified: false})
		},
	}
	validateCPU.Flags().StringVar(&cpuPolicyPath, "cpu-policies", "", "CPU policy freeze")
	validateCPU.Flags().StringVar(&cpuSizePath, "sample-size", "", "pilot sample-size freeze")
	validateCPU.Flags().StringVar(&cpuRenderedPath, "rendered", "", "rendered workload policy values")
	experiment.AddCommand(validateCPU)
}

// validateAnyPlan recompiles the supplied design and checks its complete content.
// Execution paths retain their narrower smoke-only validation.
func validateAnyPlan(path string) (kind, digest string, resultErr error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}

	var got map[string]any

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	if err := decoder.Decode(&got); err != nil {
		return "", "", err
	}

	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return "", "", fmt.Errorf("trailing plan data")
	}

	caseID, caseOK := got["case"].(string)

	phase, phaseOK := got[fieldPhase].(string)
	if !caseOK || !phaseOK {
		return "", "", fmt.Errorf("invalid case or phase")
	}

	return validatePlanPayload(data, got, caseID, phase)
}

func validatePlanPayload(
	data []byte,
	got map[string]any,
	caseID, phase string,
) (validatedCase, validatedPhase string, resultErr error) {
	var (
		err      error
		expected []byte
	)

	if caseID == phase8CaseID {
		var input phase8.Plan
		if err := json.Unmarshal(data, &input); err != nil {
			return "", "", err
		}

		var compiled phase8.Plan

		compiled, err = phase8.Compile(input.Factors, input.Config)
		if err == nil {
			expected, err = json.Marshal(compiled)
		}
	} else {
		seed, ok := got["seed"].(json.Number)
		if !ok {
			return "", "", fmt.Errorf("invalid seed")
		}

		var value int64

		value, err = seed.Int64()
		if err != nil {
			return "", "", fmt.Errorf("invalid seed: %w", err)
		}

		var lock []byte

		lock, err = readLock()
		if err == nil {
			expected, err = plan.Compile(caseID, phase, value, lock)
		}
	}

	if err != nil {
		return "", "", err
	}

	var want map[string]any

	decoder := json.NewDecoder(bytes.NewReader(expected))
	decoder.UseNumber()

	if err := decoder.Decode(&want); err != nil {
		return "", "", err
	}

	if !reflect.DeepEqual(got, want) {
		return "", "", fmt.Errorf("unsupported or altered design")
	}

	return caseID, phase, nil
}
