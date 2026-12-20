package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
	"github.com/moeryomenko/k8labs/internal/experiment/freeze"
	"github.com/moeryomenko/k8labs/internal/experiment/plan"
)

type quotaDesign struct {
	Format     string                `json:"format"`
	SampleSize freeze.SampleSize     `json:"sample_size"`
	Design     plan.FactorialPreview `json:"design"`
}

func validateQuotaDesign(q quotaDesign) error {
	if q.Format != "k8labs.quota-frozen-design/v1" || !strings.HasPrefix(q.Design.Case, "linux-sched/quota-v3/") ||
		q.Design.Protocol == nil ||
		q.SampleSize.Workload != strings.TrimPrefix(q.Design.Case, "linux-sched/quota-v3/") {
		return fmt.Errorf("invalid quota design identity")
	}

	return validateQuotaSampling(q)
}

func validateQuotaSampling(q quotaDesign) error {
	if err := freeze.ValidateSampleSize(q.SampleSize); err != nil {
		return err
	}

	compiled, err := plan.Compile(q.Design.Case, "preview", q.Design.Seed, nil)
	if err != nil {
		return err
	}

	var canonical plan.FactorialPreview
	if err := json.Unmarshal(compiled, &canonical); err != nil {
		return err
	}

	compiled, err = plan.CompileFactorialBlocks(*canonical.Protocol, canonical.Seed, q.SampleSize.Blocks)
	if err != nil {
		return err
	}

	if err := json.Unmarshal(compiled, &canonical); err != nil {
		return err
	}

	if !reflect.DeepEqual(q.Design, canonical) {
		return fmt.Errorf("quota design differs from registered protocol")
	}

	return nil
}

func registerQuota(experiment *cobra.Command) {
	registerQuotaAdmission(experiment)

	var previewPath, sizePath, outputPath string

	build := &cobra.Command{Use: "quota-design", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		return runQuotaDesign(c, previewPath, sizePath, outputPath)
	}}
	build.Flags().StringVar(&previewPath, planCommand, "", "registered quota preview")
	build.Flags().StringVar(&sizePath, "sample-size", "", "separately frozen sample size")
	build.Flags().StringVar(&outputPath, "out", "", "new frozen design path")
	experiment.AddCommand(build)
	registerQuotaValidation(experiment)
}

func runQuotaDesign(c *cobra.Command, previewPath, sizePath, outputPath string) error {
	if previewPath == "" || sizePath == "" || outputPath == "" {
		return UsageError{fmt.Errorf("--plan, --sample-size and --out are required")}
	}

	q, err := prepareQuotaDesign(previewPath, sizePath)
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(q, "", "  ")
	if err != nil {
		return err
	}

	if err := evidence.WriteNewBytes(outputPath, append(data, 10)); err != nil {
		return err
	}

	return json.NewEncoder(c.OutOrStdout()).
		Encode(map[string]any{"blocks": q.SampleSize.Blocks, "cells_per_block": 12, "executable": false})
}

func prepareQuotaDesign(previewPath, sizePath string) (quotaDesign, error) {
	if _, _, err := validateAnyPlan(previewPath); err != nil {
		return quotaDesign{}, err
	}

	preview, size, err := readQuotaDesignInputs(previewPath, sizePath)
	if err != nil {
		return quotaDesign{}, err
	}

	if preview.Protocol == nil {
		return quotaDesign{}, fmt.Errorf("plan has no quota protocol")
	}

	data, err := plan.CompileFactorialBlocks(*preview.Protocol, preview.Seed, size.Blocks)
	if err != nil {
		return quotaDesign{}, err
	}

	if err := json.Unmarshal(data, &preview); err != nil {
		return quotaDesign{}, err
	}

	q := quotaDesign{Format: "k8labs.quota-frozen-design/v1", SampleSize: size, Design: preview}
	if err := validateQuotaDesign(q); err != nil {
		return quotaDesign{}, err
	}

	return q, nil
}

func readQuotaDesignInputs(previewPath, sizePath string) (plan.FactorialPreview, freeze.SampleSize, error) {
	data, err := os.ReadFile(previewPath)
	if err != nil {
		return plan.FactorialPreview{}, freeze.SampleSize{}, err
	}

	var preview plan.FactorialPreview
	if err := json.Unmarshal(data, &preview); err != nil {
		return plan.FactorialPreview{}, freeze.SampleSize{}, err
	}

	data, err = os.ReadFile(sizePath)
	if err != nil {
		return plan.FactorialPreview{}, freeze.SampleSize{}, err
	}

	var size freeze.SampleSize
	if err := json.Unmarshal(data, &size); err != nil {
		return plan.FactorialPreview{}, freeze.SampleSize{}, err
	}

	return preview, size, nil
}

func registerQuotaValidation(experiment *cobra.Command) {
	var designPath, blockID, statusPath string

	validate := &cobra.Command{Use: "validate-quota-block", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if designPath == "" || blockID == "" || statusPath == "" {
			return UsageError{fmt.Errorf("--design, --block and --statuses are required")}
		}

		data, err := os.ReadFile(designPath)
		if err != nil {
			return err
		}

		var q quotaDesign
		if err := json.Unmarshal(data, &q); err != nil {
			return err
		}

		if err := validateQuotaDesign(q); err != nil {
			return err
		}

		data, err = os.ReadFile(statusPath)
		if err != nil {
			return err
		}

		statuses, err := decodeQuotaStatuses(data)
		if err != nil {
			return err
		}

		if err := plan.ValidateQuotaBlock(q.Design, blockID, statuses); err != nil {
			return err
		}

		return json.NewEncoder(c.OutOrStdout()).
			Encode(map[string]any{statusValid: true, "cells": len(statuses), "artifact_provenance_verified": false})
	}}
	validate.Flags().StringVar(&designPath, "design", "", "frozen quota design")
	validate.Flags().StringVar(&blockID, "block", "", "block ID")
	validate.Flags().StringVar(&statusPath, "statuses", "", "per-cell observer statuses JSON")
	experiment.AddCommand(validate)
}

type quotaAdmissionOptions struct {
	designPath, block, statusesPath, quotaPath, bandwidthPath, outputPath string
}

type quotaAdmission struct {
	design    quotaDesign
	statuses  []plan.QuotaCellStatus
	quotas    freeze.Quotas
	bandwidth []freeze.BandwidthEvidence
}

func registerQuotaAdmission(experiment *cobra.Command) {
	var options quotaAdmissionOptions

	cmd := &cobra.Command{Use: "admit-quota-block", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		return runQuotaAdmission(c, options)
	}}
	cmd.Flags().StringVar(&options.designPath, "design", "", "frozen quota design")
	cmd.Flags().StringVar(&options.block, "block", "", "block ID")
	cmd.Flags().StringVar(&options.statusesPath, "statuses", "", "observer statuses")
	cmd.Flags().StringVar(&options.quotaPath, "quota", "", "frozen quota values")
	cmd.Flags().StringVar(&options.bandwidthPath, "bandwidth", "", "scheduler bandwidth evidence")
	cmd.Flags().StringVar(&options.outputPath, "out", "", "new diagnostic record")
	experiment.AddCommand(cmd)
}

func runQuotaAdmission(c *cobra.Command, o quotaAdmissionOptions) error {
	paths, err := quotaAdmissionPaths(o)
	if err != nil {
		return err
	}

	inputs, err := readQuotaAdmissionInputs(paths)
	if err != nil {
		return err
	}

	_, validationErr := validateQuotaAdmission(inputs, o.block)

	data, err := json.MarshalIndent(quotaAdmissionRecord(inputs, o.block, validationErr), "", "  ")
	if err != nil {
		return err
	}

	if err := evidence.WriteNewBytes(o.outputPath, append(data, 10)); err != nil {
		return err
	}

	if validationErr != nil {
		return validationErr
	}

	return json.NewEncoder(c.OutOrStdout()).
		Encode(map[string]any{statusValid: true, pathKey: o.outputPath, fieldLiveExecutionQualified: false})
}

func quotaAdmissionPaths(o quotaAdmissionOptions) ([]string, error) {
	if o.designPath == "" || o.block == "" || o.statusesPath == "" || o.quotaPath == "" || o.bandwidthPath == "" ||
		o.outputPath == "" {
		return nil, UsageError{fmt.Errorf("--design, --block, --statuses, --quota, --bandwidth and --out are required")}
	}

	return []string{o.designPath, o.statusesPath, o.quotaPath, o.bandwidthPath}, nil
}

func readQuotaAdmissionInputs(paths []string) ([]json.RawMessage, error) {
	inputs := make([]json.RawMessage, len(paths))
	for i, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}

		if !json.Valid(data) {
			return nil, fmt.Errorf("invalid JSON input %s", path)
		}

		inputs[i] = data
	}

	return inputs, nil
}

func validateQuotaAdmission(inputs []json.RawMessage, block string) (quotaAdmission, error) {
	var state quotaAdmission
	if err := validateAdmissionDesignAndStatuses(inputs, block, &state); err != nil {
		return state, err
	}

	if err := validateAdmissionQuotaAndBandwidth(inputs, &state); err != nil {
		return state, err
	}

	return state, nil
}

func validateAdmissionDesignAndStatuses(inputs []json.RawMessage, block string, state *quotaAdmission) error {
	if err := json.Unmarshal(inputs[0], &state.design); err != nil {
		return err
	}

	if err := validateQuotaDesign(state.design); err != nil {
		return err
	}

	statuses, err := decodeQuotaStatuses(inputs[1])
	if err != nil {
		return err
	}

	state.statuses = statuses

	return plan.ValidateQuotaBlock(state.design.Design, block, statuses)
}

func decodeQuotaStatuses(raw []byte) ([]plan.QuotaCellStatus, error) {
	if err := evidencefile.ValidateJSON(raw, int64(len(raw))); err != nil {
		return nil, err
	}

	var statuses []plan.QuotaCellStatus
	if err := json.Unmarshal(raw, &statuses); err != nil {
		return nil, err
	}

	if err := validateExplicitObserverFields(raw); err != nil {
		return nil, err
	}

	return statuses, nil
}

func validateAdmissionQuotaAndBandwidth(inputs []json.RawMessage, state *quotaAdmission) error {
	if err := json.Unmarshal(inputs[2], &state.quotas); err != nil {
		return err
	}

	if err := freeze.ValidateQuota(state.quotas); err != nil {
		return err
	}

	if err := json.Unmarshal(inputs[3], &state.bandwidth); err != nil {
		return err
	}

	milli, err := evaluateQuotaLimit(&state.design, &state.quotas)
	if err != nil {
		return err
	}

	return freeze.ValidateBandwidth(state.bandwidth, milli)
}

func quotaAdmissionRecord(inputs []json.RawMessage, block string, validationErr error) map[string]any {
	diagnostic := admissionDiagnostic(validationErr)

	return map[string]any{
		"format":                    "k8labs.quota-admission/v1",
		statusValid:                 validationErr == nil,
		"diagnostic":                diagnostic,
		"block":                     block,
		"design_sha256":             evidence.Hash(inputs[0]),
		"statuses":                  inputs[1],
		"quota":                     inputs[2],
		"bandwidth":                 inputs[3],
		fieldLiveExecutionQualified: false,
	}
}

func admissionDiagnostic(err error) string {
	if err != nil {
		return err.Error()
	}

	return ""
}

func evaluateQuotaLimit(q *quotaDesign, quotas *freeze.Quotas) (int64, error) {
	for _, quota := range quotas.Quotas {
		if quota.Workload != q.SampleSize.Workload {
			continue
		}

		quantity, err := resource.ParseQuantity(quota.CPULimit)
		if err != nil {
			return 0, err
		}

		milli := quantity.MilliValue()

		exact := resource.NewMilliQuantity(milli, resource.DecimalSI)
		if quantity.Cmp(*exact) != 0 {
			return milli, fmt.Errorf("quota is not exact millicores")
		}

		return milli, nil
	}

	return 0, nil
}

func validateExplicitObserverFields(raw []byte) error {
	var cells []struct {
		Observers []map[string]json.RawMessage `json:"observers"`
	}
	if err := json.Unmarshal(raw, &cells); err != nil {
		return err
	}

	for _, cell := range cells {
		for _, observer := range cell.Observers {
			if err := validateObserverFields(observer); err != nil {
				return err
			}
		}
	}

	return nil
}

func validateObserverFields(observer map[string]json.RawMessage) error {
	required := []string{"name", "complete", "lost_events"}

	for key := range observer {
		canonical := strings.ToLower(key)
		if key != canonical && slices.Contains(required, canonical) {
			return fmt.Errorf("noncanonical observer field %s", key)
		}
	}

	for _, key := range required {
		value, ok := observer[key]
		if !ok || string(value) == "null" {
			return fmt.Errorf("missing explicit observer %s", key)
		}
	}

	return nil
}
