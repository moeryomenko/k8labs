// Package phase7trace parses historical scheduler trace outputs.
package phase7trace

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"math/bits"
	"regexp"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type Aggregate struct {
	DurationMS         uint64  `json:"duration_ms"`
	Wakeups            uint64  `json:"wakeups"`
	SwitchesIn         uint64  `json:"switches_in"`
	SwitchesOut        uint64  `json:"switches_out"`
	WaitsMeasured      uint64  `json:"waits_measured"`
	WaitsWithoutWakeup uint64  `json:"waits_without_wakeup"`
	WaitTotalUS        uint64  `json:"wait_total_us"`
	WaitMeanUS         float64 `json:"wait_mean_us"`
	WaitMaxUS          uint64  `json:"wait_max_us"`
}
type rawAggregate struct {
	DurationMS         *uint64         `json:"duration_ms"`
	Wakeups            *uint64         `json:"wakeups"`
	SwitchesIn         *uint64         `json:"switches_in"`
	SwitchesOut        *uint64         `json:"switches_out"`
	WaitsMeasured      *uint64         `json:"waits_measured"`
	WaitsWithoutWakeup *uint64         `json:"waits_without_wakeup"`
	WaitTotalUS        *uint64         `json:"wait_total_us"`
	WaitMeanUS         json.RawMessage `json:"wait_mean_us"`
	WaitMaxUS          *uint64         `json:"wait_max_us"`
}

var oneDecimal = regexp.MustCompile(`^(0|[1-9][0-9]*)\.[0-9]$`)

// ParseAggregate accepts the final JSON line from the legacy trace program.
// A comm-filtered aggregate cannot prove target ownership, loss or coverage.
func ParseAggregate(raw []byte) (Aggregate, error) {
	var zero Aggregate
	if len(raw) == 0 || len(raw) > 4<<20 {
		return zero, errors.New("invalid trace size")
	}
	s := bufio.NewScanner(bytes.NewReader(raw))
	s.Buffer(make([]byte, 4096), 1<<20)
	var candidate string
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if strings.HasPrefix(line, "{") {
			candidate = line
		}
	}
	if err := s.Err(); err != nil {
		return zero, err
	}
	if candidate == "" {
		return zero, errors.New("trace aggregate JSON missing")
	}
	if err := evidencefile.ValidateJSON([]byte(candidate), 1<<20); err != nil {
		return zero, err
	}
	var v rawAggregate
	d := json.NewDecoder(strings.NewReader(candidate))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return zero, err
	}
	if v.DurationMS == nil || v.Wakeups == nil || v.SwitchesIn == nil || v.SwitchesOut == nil || v.WaitsMeasured == nil || v.WaitsWithoutWakeup == nil || v.WaitTotalUS == nil || len(v.WaitMeanUS) == 0 || v.WaitMaxUS == nil {
		return zero, errors.New("trace aggregate has missing or null fields")
	}
	if *v.DurationMS == 0 || *v.WaitsMeasured > *v.SwitchesIn || *v.WaitsMeasured > *v.Wakeups || *v.WaitsWithoutWakeup != *v.SwitchesIn-*v.WaitsMeasured || !oneDecimal.Match(v.WaitMeanUS) {
		return zero, errors.New("inconsistent trace aggregate")
	}
	if *v.WaitsMeasured == 0 && (*v.WaitTotalUS != 0 || string(v.WaitMeanUS) != "0.0" || *v.WaitMaxUS != 0) {
		return zero, errors.New("wait values without observations")
	}
	if *v.WaitsMeasured > 0 {
		if *v.WaitMaxUS > *v.WaitTotalUS || *v.WaitTotalUS / *v.WaitsMeasured > *v.WaitMaxUS {
			return zero, errors.New("wait maximum and total are inconsistent")
		}
		whole := *v.WaitTotalUS / *v.WaitsMeasured
		rem := *v.WaitTotalUS % *v.WaitsMeasured
		hi, lo := bits.Mul64(rem, 10)
		tenth, _ := bits.Div64(hi, lo, *v.WaitsMeasured)
		expected := strconv.FormatUint(whole, 10) + "." + strconv.FormatUint(tenth, 10)
		if string(v.WaitMeanUS) != expected {
			return zero, errors.New("wait mean does not match truncated total")
		}
	}
	mean, err := strconv.ParseFloat(string(v.WaitMeanUS), 64)
	if err != nil {
		return zero, err
	}
	return Aggregate{*v.DurationMS, *v.Wakeups, *v.SwitchesIn, *v.SwitchesOut, *v.WaitsMeasured, *v.WaitsWithoutWakeup, *v.WaitTotalUS, mean, *v.WaitMaxUS}, nil
}
