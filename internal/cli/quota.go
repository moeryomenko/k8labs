package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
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
		if previewPath == "" || sizePath == "" || outputPath == "" {
			return UsageError{fmt.Errorf("--plan, --sample-size and --out are required")}
		}
		if _, _, err := validateAnyPlan(previewPath); err != nil {
			return err
		}
		data, err := os.ReadFile(previewPath)
		if err != nil {
			return err
		}
		var preview plan.FactorialPreview
		if err := json.Unmarshal(data, &preview); err != nil {
			return err
		}
		data, err = os.ReadFile(sizePath)
		if err != nil {
			return err
		}
		var size freeze.SampleSize
		if err := json.Unmarshal(data, &size); err != nil {
			return err
		}
		if preview.Protocol == nil {
			return fmt.Errorf("plan has no quota protocol")
		}
		data, err = plan.CompileFactorialBlocks(*preview.Protocol, preview.Seed, size.Blocks)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &preview); err != nil {
			return err
		}
		q := quotaDesign{Format: "k8labs.quota-frozen-design/v1", SampleSize: size, Design: preview}
		if err := validateQuotaDesign(q); err != nil {
			return err
		}
		data, err = json.MarshalIndent(q, "", "  ")
		if err != nil {
			return err
		}
		if err := evidence.WriteNewBytes(outputPath, append(data, 10)); err != nil {
			return err
		}
		return json.NewEncoder(c.OutOrStdout()).
			Encode(map[string]any{"blocks": size.Blocks, "cells_per_block": 12, "executable": false})
	}}
	build.Flags().StringVar(&previewPath, planCommand, "", "registered quota preview")
	build.Flags().StringVar(&sizePath, "sample-size", "", "separately frozen sample size")
	build.Flags().StringVar(&outputPath, "out", "", "new frozen design path")
	experiment.AddCommand(build)
	registerQuotaValidation(experiment)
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
		var statuses []plan.QuotaCellStatus
		if err := json.Unmarshal(data, &statuses); err != nil {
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

func registerQuotaAdmission(experiment *cobra.Command) {
	var designPath, block, statusesPath, quotaPath, bandwidthPath, outputPath string
	cmd := &cobra.Command{Use: "admit-quota-block", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if designPath == "" || block == "" || statusesPath == "" || quotaPath == "" || bandwidthPath == "" ||
			outputPath == "" {
			return UsageError{fmt.Errorf("--design, --block, --statuses, --quota, --bandwidth and --out are required")}
		}
		paths := []string{designPath, statusesPath, quotaPath, bandwidthPath}
		inputs := make([]json.RawMessage, len(paths))
		for i, path := range paths {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !json.Valid(data) {
				return fmt.Errorf("invalid JSON input %s", path)
			}
			inputs[i] = data
		}
		var q quotaDesign
		var statuses []plan.QuotaCellStatus
		var quotas freeze.Quotas
		var bandwidth []freeze.BandwidthEvidence
		var validationErr error
		if validationErr = json.Unmarshal(inputs[0], &q); validationErr == nil {
			validationErr = validateQuotaDesign(q)
		}
		if validationErr == nil {
			validationErr = json.Unmarshal(inputs[1], &statuses)
		}
		if validationErr == nil {
			validationErr = validateExplicitObserverFields(inputs[1])
		}
		if validationErr == nil {
			validationErr = plan.ValidateQuotaBlock(q.Design, block, statuses)
		}
		if validationErr == nil {
			validationErr = json.Unmarshal(inputs[2], &quotas)
		}
		if validationErr == nil {
			validationErr = freeze.ValidateQuota(quotas)
		}
		if validationErr == nil {
			validationErr = json.Unmarshal(inputs[3], &bandwidth)
		}
		var milli int64
		if validationErr == nil {
			milli, validationErr = evaluateQuotaLimit(&q, &quotas)
		}
		if validationErr == nil {
			validationErr = freeze.ValidateBandwidth(bandwidth, milli)
		}
		diagnostic := ""
		if validationErr != nil {
			diagnostic = validationErr.Error()
		}
		record := map[string]any{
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
		data, err := json.MarshalIndent(record, "", "  ")
		if err != nil {
			return err
		}
		if err := evidence.WriteNewBytes(outputPath, append(data, 10)); err != nil {
			return err
		}
		if validationErr != nil {
			return validationErr
		}
		return json.NewEncoder(c.OutOrStdout()).
			Encode(map[string]any{statusValid: true, pathKey: outputPath, fieldLiveExecutionQualified: false})
	}}
	cmd.Flags().StringVar(&designPath, "design", "", "frozen quota design")
	cmd.Flags().StringVar(&block, "block", "", "block ID")
	cmd.Flags().StringVar(&statusesPath, "statuses", "", "observer statuses")
	cmd.Flags().StringVar(&quotaPath, "quota", "", "frozen quota values")
	cmd.Flags().StringVar(&bandwidthPath, "bandwidth", "", "scheduler bandwidth evidence")
	cmd.Flags().StringVar(&outputPath, "out", "", "new diagnostic record")
	experiment.AddCommand(cmd)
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
			for _, key := range []string{"name", "complete", "lost_events"} {
				value, ok := observer[key]
				if !ok || string(value) == "null" {
					return fmt.Errorf("missing explicit observer %s", key)
				}
			}
		}
	}
	return nil
}
