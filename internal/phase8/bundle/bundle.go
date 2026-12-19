package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Validate checks a complete bundle and its self-hash; the hash is not an authenticity proof.
func Validate(raw []byte) error {
	doc, err := Decode(raw)
	if err != nil {
		return err
	}

	return validate(doc)
}

// Build adds the schema and self-hash to a caller-supplied bundle body.
// It does not derive or fit response values.
func Build(raw []byte) ([]byte, error) {
	doc, err := Decode(raw)
	if err != nil {
		return nil, err
	}

	if _, exists := doc["model_hash"]; exists {
		return nil, errors.New("model_hash is generated")
	}

	if _, exists := doc["schema_version"]; exists {
		return nil, errors.New("schema_version is generated")
	}

	doc["schema_version"] = "cpu-limit-model/v1"

	digest, err := modelHash(doc)
	if err != nil {
		return nil, err
	}

	doc["model_hash"] = digest
	if err := validate(doc); err != nil {
		return nil, err
	}

	return CanonicalJSON(doc)
}

func modelHash(doc map[string]any) (string, error) {
	value := make(map[string]any, len(doc))
	for key, item := range doc {
		if key != "model_hash" {
			value[key] = item
		}
	}

	encoded, err := CanonicalJSON(value)
	if err != nil {
		return "", err
	}

	hash := sha256.Sum256(encoded)

	return "sha256:" + hex.EncodeToString(hash[:]), nil
}

func mapping(value any, field string, allowed ...string) (map[string]any, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an object", field)
	}

	permitted := map[string]bool{}
	for _, key := range allowed {
		permitted[key] = true
	}

	for key := range object {
		if !permitted[key] {
			return nil, fmt.Errorf("%s contains unsupported field %s", field, key)
		}
	}

	return object, nil
}

func text(value any, field string) (string, error) {
	s, ok := value.(string)
	if !ok || s == "" {
		return "", fmt.Errorf("%s must be a non-empty string", field)
	}

	return s, nil
}

func number(value any, field string) (float64, error) {
	n, ok := value.(json.Number)
	if !ok {
		return 0, fmt.Errorf("%s must be a number", field)
	}

	f, err := n.Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("%s must be finite", field)
	}

	return f, nil
}

func integer(value any, field string, minimum int64) (int64, error) {
	n, ok := value.(json.Number)
	if !ok || strings.ContainsAny(n.String(), ".eE") {
		return 0, fmt.Errorf("%s must be an integer", field)
	}

	v, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil || v < minimum {
		return 0, fmt.Errorf("%s must be at least %d", field, minimum)
	}

	return v, nil
}

func list(value any, field string, nonempty bool) ([]any, error) {
	v, ok := value.([]any)
	if !ok || (nonempty && len(v) == 0) {
		return nil, fmt.Errorf("%s must be an array", field)
	}

	return v, nil
}

func validate(doc map[string]any) error {
	allowed := []string{
		"schema_version",
		"model_id",
		"model_hash",
		"created_at",
		"provenance",
		"workload",
		"telemetry",
		"factors",
		"slo",
		"policy_defaults",
		"response",
		"exclusions",
	}
	if _, err := mapping(doc, "bundle", allowed...); err != nil {
		return err
	}

	for _, key := range allowed {
		if _, ok := doc[key]; !ok {
			return fmt.Errorf("missing required field %s", key)
		}
	}

	if doc["schema_version"] != "cpu-limit-model/v1" {
		return errors.New("unsupported schema_version")
	}

	id, err := text(doc["model_id"], "model_id")
	if err != nil || len(id) > 128 {
		return errors.New("invalid model_id")
	}

	if _, err := text(doc["created_at"], "created_at"); err != nil {
		return err
	}

	digest, err := modelHash(doc)
	if err != nil {
		return err
	}

	if doc["model_hash"] != digest {
		return errors.New("model_hash does not match canonical content")
	}

	return validateSections(doc)
}

func validateSections(doc map[string]any) error {
	if err := validateProvenance(doc["provenance"]); err != nil {
		return err
	}

	if err := validateWorkload(doc["workload"]); err != nil {
		return err
	}

	if err := validateTelemetry(doc["telemetry"]); err != nil {
		return err
	}

	if err := validateFactors(doc["factors"]); err != nil {
		return err
	}

	if err := validateSLO(doc["slo"]); err != nil {
		return err
	}

	if err := validatePolicy(doc["policy_defaults"]); err != nil {
		return err
	}

	rows, err := list(doc["response"], "response", true)
	if err != nil {
		return err
	}

	for i, row := range rows {
		if err := validateRow(row, i); err != nil {
			return err
		}
	}

	_, err = list(doc["exclusions"], "exclusions", false)

	return err
}

func validateProvenance(value any) error {
	p, err := mapping(
		value,
		"provenance",
		"generator",
		"campaign_id",
		"protocol_version",
		"git_revision",
		"trials_total",
		"trials_usable",
		"cluster_baseline",
	)
	if err != nil {
		return err
	}

	for _, k := range []string{"generator", "campaign_id", "protocol_version"} {
		if _, err := text(p[k], "provenance."+k); err != nil {
			return err
		}
	}

	total, err := integer(p["trials_total"], "provenance.trials_total", 0)
	if err != nil {
		return err
	}

	usable, err := integer(p["trials_usable"], "provenance.trials_usable", 0)
	if err != nil {
		return err
	}

	if usable > total {
		return errors.New("trials_usable cannot exceed trials_total")
	}

	return validateClusterBaseline(p)
}

func validateClusterBaseline(p map[string]any) error {
	if v, ok := p["cluster_baseline"]; ok {
		b, err := mapping(v, "cluster_baseline", "kubernetes_version", "container_runtime")
		if err != nil {
			return err
		}

		for _, k := range []string{"kubernetes_version", "container_runtime"} {
			if _, ok := b[k].(string); !ok {
				return fmt.Errorf("cluster_baseline.%s required", k)
			}
		}
	}

	return nil
}

func validateWorkload(value any) error {
	w, err := mapping(value, "workload", "profile", "contract_version", "containers")
	if err != nil {
		return err
	}

	if _, ok := w["profile"]; !ok {
		return errors.New("workload.profile required")
	}

	if w["contract_version"] != "db-cache-mixed/v1" {
		return errors.New("unsupported workload contract")
	}

	containers, err := list(w["containers"], "workload.containers", true)
	if err != nil {
		return err
	}

	return validateContainers(containers)
}

func validateContainers(containers []any) error {
	names := map[string]bool{}

	for _, v := range containers {
		c, err := mapping(v, "workload.container", "name", "role")
		if err != nil {
			return err
		}

		name, err := text(c["name"], "container.name")
		if err != nil {
			return err
		}

		if names[name] {
			return errors.New("duplicate container name")
		}

		names[name] = true

		if c["role"] != "app" && c["role"] != "sidecar" {
			return errors.New("invalid container role")
		}
	}

	return nil
}

func validateTelemetry(value any) error {
	t, err := mapping(value, "telemetry", "contract_version", "required_signals")
	if err != nil {
		return err
	}

	if t["contract_version"] != "cpu-limit-telemetry/v1" {
		return errors.New("unsupported telemetry contract")
	}

	signals, err := list(t["required_signals"], "required_signals", true)
	if err != nil {
		return err
	}

	for _, v := range signals {
		s, err := text(v, "signal")
		if err != nil {
			return err
		}

		prefix, _, _ := strings.Cut(s, ".")
		if prefix != "request" && prefix != "dependency" && prefix != "resource" && prefix != "hpa" {
			return errors.New("invalid telemetry signal")
		}
	}

	return nil
}

func validateFactors(value any) error {
	f, err := mapping(
		value,
		"factors",
		"cpu_limit_millicores",
		"replicas",
		"request_rate_per_second",
		"mix",
		"contention",
		"cpu_request_millicores",
		"node_capacity_millicores",
		"postgres_capacity",
		"redis_capacity",
	)
	if err != nil {
		return err
	}

	return validateFactorValues(f)
}

func validateFactorValues(f map[string]any) error {
	for _, k := range []string{"cpu_limit_millicores", "replicas", "request_rate_per_second", "cpu_request_millicores", "node_capacity_millicores"} {
		r, err := mapping(f[k], "factors."+k, "min", "max")
		if err != nil {
			return err
		}

		minValue, err := number(r["min"], k+".min")
		if err != nil {
			return err
		}

		maxValue, err := number(r["max"], k+".max")
		if err != nil {
			return err
		}

		if minValue > maxValue {
			return fmt.Errorf("factors.%s min exceeds max", k)
		}
	}

	for _, k := range []string{"mix", "contention"} {
		levels, err := list(f[k], k, true)
		if err != nil {
			return err
		}

		for _, v := range levels {
			if _, err := text(v, k); err != nil {
				return err
			}
		}
	}

	return nil
}

func validateSLO(value any) error {
	s, err := mapping(
		value,
		"slo",
		"max_p99_latency_ms",
		"min_throughput_rps",
		"max_error_ratio",
		"min_availability_ratio",
	)
	if err != nil {
		return err
	}

	for _, k := range []string{"max_p99_latency_ms", "min_throughput_rps", "max_error_ratio", "min_availability_ratio"} {
		if err := validateSLOValue(s, k); err != nil {
			return err
		}
	}

	return nil
}

func validateSLOValue(s map[string]any, k string) error {
	n, err := number(s[k], "slo."+k)
	if err != nil {
		return err
	}

	if (k == "max_p99_latency_ms" && n <= 0) || (k == "min_throughput_rps" && n < 0) ||
		((k == "max_error_ratio" || k == "min_availability_ratio") && (n < 0 || n > 1)) {
		return fmt.Errorf("invalid slo.%s", k)
	}

	return nil
}

func validatePolicy(value any) error {
	p, err := mapping(
		value,
		"policy_defaults",
		"confidence_level",
		"latency_margin_ratio",
		"headroom_ratio",
		"min_replicas",
		"max_replicas",
	)
	if err != nil {
		return err
	}

	confidence, err := number(p["confidence_level"], "confidence_level")
	if err != nil {
		return err
	}

	return validatePolicyBounds(p, confidence)
}

func validatePolicyBounds(p map[string]any, confidence float64) error {
	if confidence <= 0.5 || confidence > 0.999 {
		return errors.New("invalid confidence_level")
	}

	for _, k := range []string{"latency_margin_ratio", "headroom_ratio"} {
		n, err := number(p[k], k)
		if err != nil {
			return err
		}

		if n < 0 || n > 1 {
			return fmt.Errorf("invalid %s", k)
		}
	}

	minReplicas, err := integer(p["min_replicas"], "min_replicas", 1)
	if err != nil {
		return err
	}

	maxReplicas, err := integer(p["max_replicas"], "max_replicas", 1)
	if err != nil {
		return err
	}

	if minReplicas > maxReplicas {
		return errors.New("invalid replica bounds")
	}

	return nil
}

func validateRow(value any, index int) error {
	field := fmt.Sprintf("response[%d]", index)

	r, err := mapping(
		value,
		field,
		"conditions",
		"cpu_limit_millicores",
		"cpu_request_millicores",
		"replicas",
		"request_rate_per_second",
		"contention",
		"p50_latency_ms",
		"p99_latency_ms",
		"p99_upper_ms",
		"throughput_rps",
		"error_ratio",
		"availability_ratio",
		"cpu_usage_millicores",
		"throttle_ratio",
		"throttled_ms_per_second",
		"dependency_bound",
		"samples",
		"valid",
		"invalid_reason",
	)
	if err != nil {
		return err
	}

	if _, err := integer(r["samples"], field+".samples", 1); err != nil {
		return err
	}

	if _, ok := r["valid"].(bool); !ok {
		return fmt.Errorf("%s.valid must be boolean", field)
	}

	if v, ok := r["dependency_bound"]; ok {
		s, ok := v.(string)
		if !ok || unsupportedDependency(s) {
			return fmt.Errorf("%s dependency bound invalid", field)
		}
	}

	c, err := mapping(
		r["conditions"],
		field+".conditions",
		"mix",
		"postgres_capacity",
		"redis_capacity",
		"node_capacity_millicores",
	)
	if err != nil {
		return err
	}

	for _, k := range []string{"mix", "postgres_capacity", "redis_capacity"} {
		if _, err := text(c[k], field+"."+k); err != nil {
			return err
		}
	}

	return validateResponseConditions(field, r, c)
}

func unsupportedDependency(s string) bool {
	return (s != "no" && s != "postgres" && s != "redis" && s != "load_generator" && s != "unknown")
}

func validateResponseConditions(field string, r, c map[string]any) error {
	if _, err := integer(c["node_capacity_millicores"], field+".node_capacity_millicores", 1); err != nil {
		return err
	}

	for _, k := range []string{"cpu_limit_millicores", "cpu_request_millicores", "replicas"} {
		if _, err := integer(r[k], field+"."+k, 1); err != nil {
			return err
		}
	}

	for _, k := range []string{"request_rate_per_second", "p99_latency_ms", "p99_upper_ms", "throughput_rps", "error_ratio", "availability_ratio"} {
		n, err := number(r[k], field+"."+k)
		if err != nil {
			return err
		}

		if (k == "error_ratio" || k == "availability_ratio") && (n < 0 || n > 1) {
			return fmt.Errorf("%s.%s outside [0,1]", field, k)
		}
	}

	return nil
}
