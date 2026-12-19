package cpulimitsworkload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

// MetricIdentity binds samples to an observed Pod and exact cgroup level.
type MetricIdentity struct{ CellID, PodUID, Node, Namespace, Pod, Container, Level, QoS string }

// MetricRow is one selected collector sample, retaining its original labels.
type MetricRow struct {
	Timestamp  string `json:"timestamp"`
	Source     string `json:"source"`
	Metric     string `json:"metric"`
	Value      string `json:"value"`
	Unit       string `json:"unit"`
	LabelsJSON string `json:"labels_json"`
}

func requiredMetricsDefinition() map[string]dto.MetricType {
	return map[string]dto.MetricType{
		"container_cpu_usage_seconds_total":            dto.MetricType_COUNTER,
		"container_cpu_cfs_periods_total":              dto.MetricType_COUNTER,
		"container_cpu_cfs_throttled_periods_total":    dto.MetricType_COUNTER,
		"container_cpu_cfs_throttled_seconds_total":    dto.MetricType_COUNTER,
		"container_memory_working_set_bytes":           dto.MetricType_GAUGE,
		"container_pressure_cpu_waiting_seconds_total": dto.MetricType_COUNTER,
	}
}

func optionalMetricsDefinition() map[string]dto.MetricType {
	return map[string]dto.MetricType{
		"k8labs_cgroup_cpu_weight":              dto.MetricType_GAUGE,
		"k8labs_cgroup_cpu_max_quota":           dto.MetricType_GAUGE,
		"k8labs_cgroup_cpu_max_period":          dto.MetricType_GAUGE,
		"k8labs_cgroup_cpu_usage_seconds_total": dto.MetricType_COUNTER,
	}
}

// ParseExposition selects one exact identity from bounded Prometheus text.
// It rejects missing required series, ambiguous matches and nonfinite values.
// It does not establish source freshness, authorization or capture continuity.
func ParseExposition(raw []byte, id MetricIdentity, at time.Time) ([]MetricRow, error) {
	requiredMetrics, optionalMetrics := requiredMetricsDefinition(), optionalMetricsDefinition()

	if err := validateExpositionInput(raw, at); err != nil {
		return nil, err
	}

	expected, err := expectedMetricLabels(id)
	if err != nil {
		return nil, err
	}

	families, err := parseExpositionFamilies(raw)
	if err != nil {
		return nil, err
	}

	found := map[string]bool{}

	var rows []MetricRow

	for name, family := range families {
		typ, known := expositionFamilyType(name, requiredMetrics, optionalMetrics)
		if !known {
			continue
		}

		familyRows, err := processExpositionFamily(name, family, typ, expected, found, at)
		if err != nil {
			return nil, err
		}

		rows = append(rows, familyRows...)
	}

	if err := validateRequiredExpositionMetrics(requiredMetrics, found); err != nil {
		return nil, err
	}

	sort.Slice(rows, func(i, j int) bool { return rows[i].Metric < rows[j].Metric })

	return rows, nil
}

func validateExpositionInput(raw []byte, at time.Time) error {
	if len(raw) == 0 || len(raw) > 8<<20 || at.IsZero() {
		return errors.New("invalid exposition or timestamp")
	}

	return nil
}

func expectedMetricLabels(id MetricIdentity) (map[string]string, error) {
	expected := map[string]string{
		"cell_id":   id.CellID,
		"pod_uid":   id.PodUID,
		nodeLabel:   id.Node,
		"namespace": id.Namespace,
		valuePod:    id.Pod,
		"container": id.Container,
		"level":     id.Level,
		"qos":       id.QoS,
	}
	for _, v := range expected {
		if v == "" {
			return nil, errors.New("incomplete metric identity")
		}
	}

	return expected, nil
}

func parseExpositionFamilies(raw []byte) (map[string]*dto.MetricFamily, error) {
	parser := expfmt.NewTextParser(model.LegacyValidation)

	families, err := parser.TextToMetricFamilies(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid exposition: %w", err)
	}

	return families, nil
}

func expositionFamilyType(
	name string,
	requiredMetrics, optionalMetrics map[string]dto.MetricType,
) (dto.MetricType, bool) {
	typ, required := requiredMetrics[name]
	if required {
		return typ, true
	}

	typ, optional := optionalMetrics[name]

	return typ, optional
}

func processExpositionFamily(
	name string,
	family *dto.MetricFamily,
	typ dto.MetricType,
	expected map[string]string,
	found map[string]bool,
	at time.Time,
) ([]MetricRow, error) {
	if family.GetType() != typ {
		return nil, fmt.Errorf("unexpected metric type for %s", name)
	}

	var rows []MetricRow

	for _, sample := range family.Metric {
		row, matched, err := processExpositionSample(name, typ, sample, expected, found, at)
		if err != nil {
			return nil, err
		}

		if matched {
			rows = append(rows, row)
		}
	}

	return rows, nil
}

func processExpositionSample(
	name string,
	typ dto.MetricType,
	sample *dto.Metric,
	expected map[string]string,
	found map[string]bool,
	at time.Time,
) (MetricRow, bool, error) {
	labels := map[string]string{}
	if err := collectMetricLabels(sample, labels); err != nil {
		return MetricRow{}, false, err
	}

	if !metricLabelsMatch(labels, expected) {
		return MetricRow{}, false, nil
	}

	if found[name] {
		return MetricRow{}, false, fmt.Errorf("ambiguous metric %s", name)
	}

	value, valueErr := readMetricValue(name, typ, sample)
	if valueErr != nil {
		return MetricRow{}, false, valueErr
	}

	encoded, err := json.Marshal(labels)
	if err != nil {
		return MetricRow{}, false, err
	}

	row := MetricRow{
		at.UTC().Format(time.RFC3339Nano),
		"collector",
		name,
		strconv.FormatFloat(value, 'g', -1, 64),
		metricUnit(name),
		string(encoded),
	}
	found[name] = true

	return row, true, nil
}

func metricLabelsMatch(labels, expected map[string]string) bool {
	for k, v := range expected {
		if labels[k] != v {
			return false
		}
	}

	return true
}

func metricUnit(name string) string {
	unit := "count"

	switch name {
	case "container_cpu_usage_seconds_total",
		"container_cpu_cfs_throttled_seconds_total",
		"container_pressure_cpu_waiting_seconds_total",
		"k8labs_cgroup_cpu_usage_seconds_total":
		unit = "seconds"
	case "container_memory_working_set_bytes":
		unit = "bytes"
	case "k8labs_cgroup_cpu_max_quota", "k8labs_cgroup_cpu_max_period":
		unit = "microseconds"
	}

	return unit
}

func validateRequiredExpositionMetrics(requiredMetrics map[string]dto.MetricType, found map[string]bool) error {
	for name := range requiredMetrics {
		if !found[name] {
			return fmt.Errorf("missing required metric %s", name)
		}
	}

	return nil
}

func collectMetricLabels(sample *dto.Metric, labels map[string]string) error {
	for _, pair := range sample.Label {
		if pair.Name == nil || pair.Value == nil {
			return errors.New("invalid metric label")
		}

		key := pair.GetName()
		if _, exists := labels[key]; exists {
			return errors.New("duplicate metric label")
		}

		labels[key] = pair.GetValue()
	}

	return nil
}

func readMetricValue(name string, typ dto.MetricType, sample *dto.Metric) (float64, error) {
	var value float64

	switch typ {
	case dto.MetricType_COUNTER:
		if sample.Counter == nil || sample.Counter.Value == nil {
			return 0, errors.New("missing counter value")
		}

		value = sample.Counter.GetValue()
	case dto.MetricType_GAUGE:
		if sample.Gauge == nil || sample.Gauge.Value == nil {
			return 0, errors.New("missing gauge value")
		}

		value = sample.Gauge.GetValue()
	default:
		return 0, errors.New("unsupported metric type")
	}

	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, fmt.Errorf("invalid metric value for %s", name)
	}

	return value, nil
}
