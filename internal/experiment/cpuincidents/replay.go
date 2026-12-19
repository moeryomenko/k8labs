package cpuincidents

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type historical struct {
	Test      string               `json:"test"`
	Topic     string               `json:"topic"`
	Scenarios []historicalScenario `json:"scenarios"`
	Error     *string              `json:"error"`
}
type historicalScenario struct {
	Scenario         string             `json:"scenario"`
	Status           string             `json:"status"`
	Arms             []historicalArm    `json:"arms"`
	Windows          []historicalWindow `json:"windows"`
	HPA              *historicalHPA     `json:"hpa"`
	Recovered        *bool              `json:"recovered_to_3_ready"`
	DrainRC          *int               `json:"drain_rc"`
	CordonRC         *int               `json:"cordon_rc"`
	UncordonRC       *int               `json:"uncordon_rc"`
	SecondsToRecover *float64           `json:"seconds_to_recover"`
	DrainSeconds     *float64           `json:"drain_seconds"`
	DrainNode        string             `json:"drain_node"`
	ReaderNode       string             `json:"reader_node"`
	Victim           string             `json:"victim"`
	PDBMinimum       *int               `json:"pdb_min_available"`
	AllReplicasLeft  *bool              `json:"all_replicas_left_the_node"`
	PodsBefore       json.RawMessage    `json:"pods_before"`
	PodsAfter        json.RawMessage    `json:"pods_after"`
	Error            *string            `json:"error"`
	Reason           *string            `json:"reason"`
}
type historicalHPA struct {
	Status   string             `json:"status"`
	Timeline []historicalWindow `json:"timeline"`
	Error    *string            `json:"error"`
	Reason   *string            `json:"reason"`
}
type historicalArm struct {
	Arm     string             `json:"arm"`
	Status  string             `json:"status"`
	Windows []historicalWindow `json:"windows"`
	Steps   []historicalWindow `json:"steps"`
	Error   *string            `json:"error"`
	Reason  *string            `json:"reason"`
}
type historicalWindow struct {
	Phase              string          `json:"phase"`
	Offered            *float64        `json:"offered_rps"`
	Duration           *float64        `json:"duration_s"`
	Load               *historicalLoad `json:"load"`
	Error              *string         `json:"error"`
	ReadyEndpoints     *int            `json:"ready_endpoints"`
	CPU                json.RawMessage `json:"cpu"`
	Deployment         json.RawMessage `json:"deployment"`
	HPA                json.RawMessage `json:"hpa"`
	ElapsedSinceKill   *float64        `json:"elapsed_since_kill_s"`
	ElapsedSinceCordon *float64        `json:"elapsed_since_cordon_s"`
	Status             *string         `json:"status"`
}
type historicalLoad struct {
	Offered    *float64 `json:"offered_rps"`
	Achieved   *float64 `json:"achieved_rps"`
	P99        *float64 `json:"p99_ms"`
	Dispatched *uint64  `json:"dispatched"`
	Completed  *uint64  `json:"completed"`
	Errors     *uint64  `json:"errors"`
	P50        *float64 `json:"p50_ms"`
	P999       *float64 `json:"p999_ms"`
	Max        *float64 `json:"max_ms"`
	ErrorKinds []string `json:"error_kinds"`
}
type ReplayWindow struct {
	Phase              string          `json:"phase"`
	OfferedRPS         *float64        `json:"offered_rps"`
	AchievedRPS        *float64        `json:"achieved_rps"`
	P99MS              *float64        `json:"p99_ms"`
	Dispatched         *uint64         `json:"dispatched"`
	Completed          *uint64         `json:"completed"`
	Errors             *uint64         `json:"errors"`
	ErrorRate          *float64        `json:"error_rate"`
	MissingReason      string          `json:"missing_reason,omitempty"`
	DurationSeconds    *float64        `json:"duration_seconds"`
	P50MS              *float64        `json:"p50_ms"`
	P999MS             *float64        `json:"p999_ms"`
	MaxMS              *float64        `json:"max_ms"`
	ErrorKinds         []string        `json:"error_kinds"`
	ReadyEndpoints     *int            `json:"ready_endpoints"`
	CPU                json.RawMessage `json:"cpu,omitempty"`
	Deployment         json.RawMessage `json:"deployment,omitempty"`
	HPA                json.RawMessage `json:"hpa,omitempty"`
	ElapsedSinceKill   *float64        `json:"elapsed_since_kill_s"`
	ElapsedSinceCordon *float64        `json:"elapsed_since_cordon_s"`
}
type ReplayArm struct {
	Name    string         `json:"name"`
	Status  string         `json:"status"`
	Windows []ReplayWindow `json:"windows"`
	KneeRPS *float64       `json:"first_below_95_percent_offered_rps"`
	Error   *string        `json:"error,omitempty"`
	Reason  *string        `json:"reason,omitempty"`
}
type ReplayScenario struct {
	Name             string          `json:"name"`
	Status           string          `json:"status"`
	Complete         bool            `json:"complete"`
	Arms             []ReplayArm     `json:"arms"`
	Recovered        *bool           `json:"recovered_to_3_ready"`
	HPAStatus        *string         `json:"hpa_status,omitempty"`
	SecondsToRecover *float64        `json:"seconds_to_recover"`
	DrainSeconds     *float64        `json:"drain_seconds"`
	DrainNode        string          `json:"drain_node,omitempty"`
	ReaderNode       string          `json:"reader_node,omitempty"`
	Victim           string          `json:"victim,omitempty"`
	PDBMinimum       *int            `json:"pdb_min_available"`
	AllReplicasLeft  *bool           `json:"all_replicas_left_the_node"`
	PodsBefore       json.RawMessage `json:"pods_before,omitempty"`
	PodsAfter        json.RawMessage `json:"pods_after,omitempty"`
	DrainRC          *int            `json:"drain_rc"`
	CordonRC         *int            `json:"cordon_rc"`
	UncordonRC       *int            `json:"uncordon_rc"`
	Error            *string         `json:"error,omitempty"`
	Reason           *string         `json:"reason,omitempty"`
	HPAError         *string         `json:"hpa_error,omitempty"`
	HPAReason        *string         `json:"hpa_reason,omitempty"`
}
type ReplayReport struct {
	Format    string           `json:"format"`
	Scope     string           `json:"scope"`
	Scenarios []ReplayScenario `json:"scenarios"`
	Error     *string          `json:"error,omitempty"`
}

// Replay reports only supplied observations. It never authenticates the
// artifact or treats a successful legacy status as proof of clean recovery.
func Replay(raw []byte) (ReplayReport, error) {
	if err := evidencefile.ValidateJSON(raw, 16<<20); err != nil {
		return ReplayReport{}, err
	}

	var input historical
	if err := parseIncidentEvidence(raw, &input); err != nil {
		return ReplayReport{}, err
	}

	out := ReplayReport{
		Format: "k8labs.cpu-incident-replay/v1",
		Scope:  "offline supplied historical observations; provenance and collection completeness are unverified",
		Error:  input.Error,
	}
	seen := map[string]bool{}

	for i := range input.Scenarios {
		s := &input.Scenarios[i]
		if invalidIncidentScenario(seen, s) {
			return ReplayReport{}, errors.New("duplicate scenario or invalid status")
		}

		seen[s.Scenario] = true

		item := ReplayScenario{
			Name:             s.Scenario,
			Status:           s.Status,
			Complete:         s.Status == "ok",
			Recovered:        s.Recovered,
			SecondsToRecover: s.SecondsToRecover,
			DrainSeconds:     s.DrainSeconds,
			DrainNode:        s.DrainNode,
			ReaderNode:       s.ReaderNode,
			Victim:           s.Victim,
			PDBMinimum:       s.PDBMinimum,
			AllReplicasLeft:  s.AllReplicasLeft,
			PodsBefore:       s.PodsBefore,
			PodsAfter:        s.PodsAfter,
			DrainRC:          s.DrainRC,
			CordonRC:         s.CordonRC,
			UncordonRC:       s.UncordonRC,
			Error:            s.Error,
			Reason:           s.Reason,
		}
		if err := validateRecoveryMeasurements(&input, s, &item); err != nil {
			return ReplayReport{}, err
		}

		arms, armsErr := collectIncidentArms(s, &item)
		if armsErr != nil {
			return ReplayReport{}, armsErr
		}

		if s.Status == "ok" && len(arms) == 0 {
			item.Complete = false
		}

		armNames := map[string]bool{}
		expectedPlan, _ := BuildPlan([]string{s.Scenario}, false)

		expectedWindows := expectedPlan.Scenarios[0].Windows
		if err := replayIncidentArms(s, &item, arms, armNames, expectedWindows); err != nil {
			return ReplayReport{}, err
		}

		markMissingIncidentArms(s, &item, armNames)
		markIncompleteRecovery(s, &item)
		out.Scenarios = append(out.Scenarios, item)
	}

	return out, nil
}

func replayIncidentArms(
	s *historicalScenario,
	item *ReplayScenario,
	arms []historicalArm,
	armNames map[string]bool,
	expectedWindows []Window,
) error {
	for _, arm := range arms {
		if invalidIncidentArm(s, armNames, arm) {
			return errors.New("invalid incident arm")
		}

		armNames[arm.Arm] = true

		windows := arm.Windows
		if s.Scenario == rampLabel {
			windows = arm.Steps
		}

		expected := 3
		if s.Scenario == rampLabel {
			expected = 7
		}

		if s.Scenario == commandDrain {
			expected = 2
		}

		a := ReplayArm{Name: arm.Arm, Status: arm.Status, Error: arm.Error, Reason: arm.Reason}
		if arm.Status != "ok" || len(windows) != expected {
			item.Complete = false
		}

		if err := replayIncidentWindows(s, item, expectedWindows, arm, windows, &a); err != nil {
			return err
		}

		item.Arms = append(item.Arms, a)
	}

	return nil
}

func replayIncidentWindows(
	s *historicalScenario,
	item *ReplayScenario,
	expectedWindows []Window,
	arm historicalArm,
	windows []historicalWindow,
	a *ReplayArm,
) error {
	for index := range windows {
		w := &windows[index]

		rw := ReplayWindow{
			Phase:              w.Phase,
			OfferedRPS:         w.Offered,
			DurationSeconds:    w.Duration,
			ReadyEndpoints:     w.ReadyEndpoints,
			CPU:                w.CPU,
			Deployment:         w.Deployment,
			HPA:                w.HPA,
			ElapsedSinceKill:   w.ElapsedSinceKill,
			ElapsedSinceCordon: w.ElapsedSinceCordon,
		}
		if err := validateIncidentWindow(s, item, arm, w, &rw); err != nil {
			return err
		}

		if w.Load == nil {
			if rw.MissingReason == "" {
				rw.MissingReason = "load measurement missing"
			}

			item.Complete = false

			a.Windows = append(a.Windows, rw)

			continue
		}

		l, lErr := matchExpectedWindow(s, item, expectedWindows, index, w, &rw)
		if lErr != nil {
			return lErr
		}

		rw.AchievedRPS = l.Achieved
		rw.P99MS = l.P99
		rw.Dispatched = l.Dispatched
		rw.Completed = l.Completed

		rw.Errors = l.Errors
		if err := validateObservedRequestCounts(item, l); err != nil {
			return err
		}

		rw.P50MS = l.P50
		rw.P999MS = l.P999
		rw.MaxMS = l.Max

		rw.ErrorKinds = l.ErrorKinds
		if err := validateReplayMeasurements(rw); err != nil {
			return err
		}

		if missingLoadMeasurements(&rw, l) {
			item.Complete = false
		} else {
			if *l.Dispatched > 0 {
				v := float64(*l.Errors) / float64(*l.Dispatched)
				rw.ErrorRate = &v
			}

			recordRampKnee(s, a, &rw, l)
		}

		a.Windows = append(a.Windows, rw)
	}

	return nil
}

func validateIncidentWindow(
	s *historicalScenario,
	item *ReplayScenario,
	arm historicalArm,
	w *historicalWindow,
	rw *ReplayWindow,
) error {
	if err := validateWindowStatus(s, item, w, rw); err != nil {
		return err
	}

	markMissingHPAMeasurements(item, arm, w)

	if err := validateHistoricalWindowMeasurements(w); err != nil {
		return err
	}

	if w.Error != nil && *w.Error != "" {
		rw.MissingReason = *w.Error
		item.Complete = false
	}

	return nil
}

func invalidIncidentScenario(seen map[string]bool, s *historicalScenario) bool {
	return seen[s.Scenario] || (s.Status != "ok" && s.Status != statusFailed && s.Status != valueSkipped)
}

func parseIncidentEvidence(raw []byte, input *historical) error {
	if err := json.Unmarshal(raw, input); err != nil {
		return err
	}

	if input.Test != valueIncidents || input.Topic != version77 || len(input.Scenarios) == 0 || len(input.Scenarios) > 4 {
		return errors.New("invalid incident evidence")
	}

	return nil
}

func validateObservedRequestCounts(item *ReplayScenario, l *historicalLoad) error {
	if l.Dispatched != nil &&
		((l.Completed != nil && *l.Completed > *l.Dispatched) || (l.Errors != nil && *l.Errors > *l.Dispatched)) {
		return errors.New("invalid request counts")
	}

	if err := validateRequestCounts(item, l); err != nil {
		return err
	}

	return nil
}

func missingLoadMeasurements(rw *ReplayWindow, l *historicalLoad) bool {
	return l.Dispatched == nil || l.Completed == nil || l.Errors == nil || rw.AchievedRPS == nil || rw.P99MS == nil ||
		rw.OfferedRPS == nil
}

func invalidIncidentArmForScenario(s *historicalScenario, arm historicalArm) bool {
	return ((s.Scenario == spikeLabel || s.Scenario == rampLabel) && arm.Arm != modeLimited && arm.Arm != modeUnlimited && (s.Scenario != rampLabel || arm.Arm != hpaLabel))
}

func recordRampKnee(s *historicalScenario, a *ReplayArm, rw *ReplayWindow, l *historicalLoad) {
	if s.Scenario == rampLabel && a.KneeRPS == nil && rw.MissingReason == "" && *l.Dispatched > 0 && *rw.OfferedRPS > 0 &&
		*rw.AchievedRPS < .95**rw.OfferedRPS {
		v := *rw.OfferedRPS
		a.KneeRPS = &v
	}
}

func markMissingHPAMeasurements(item *ReplayScenario, arm historicalArm, w *historicalWindow) {
	if arm.Arm == hpaLabel &&
		(w.ReadyEndpoints == nil || len(w.HPA) == 0 || string(w.HPA) == "null" || len(w.Deployment) == 0 || string(w.Deployment) == "null") {
		item.Complete = false
	}
}

func matchExpectedWindow(
	s *historicalScenario,
	item *ReplayScenario,
	expectedWindows []Window,
	index int,
	w *historicalWindow,
	rw *ReplayWindow,
) (*historicalLoad, error) {
	l := w.Load
	if w.Offered != nil && l.Offered != nil && *w.Offered != *l.Offered {
		return nil, errors.New("contradictory offered rates")
	}

	if rw.OfferedRPS == nil {
		rw.OfferedRPS = l.Offered
	}

	if index >= len(expectedWindows) || rw.OfferedRPS == nil || *rw.OfferedRPS != float64(expectedWindows[index].Rate) ||
		(s.Scenario != rampLabel && w.Phase != expectedWindows[index].Phase) {
		item.Complete = false
	}

	return l, nil
}

func validateWindowStatus(s *historicalScenario, item *ReplayScenario, w *historicalWindow, rw *ReplayWindow) error {
	if w.Status != nil {
		if *w.Status != "ok" && *w.Status != statusFailed {
			return errors.New("invalid window status")
		}

		if *w.Status == statusFailed {
			item.Complete = false
			rw.MissingReason = "measurement marked failed"
		}
	}

	if s.Scenario == evictionLabel && w.ReadyEndpoints == nil {
		item.Complete = false
	}

	return nil
}

func collectIncidentArms(s *historicalScenario, item *ReplayScenario) ([]historicalArm, error) {
	var arms []historicalArm

	switch s.Scenario {
	case spikeLabel, rampLabel:
		arms = append(arms, s.Arms...)
		if s.Scenario == rampLabel && s.HPA != nil {
			if s.HPA.Status != "ok" && s.HPA.Status != statusFailed && s.HPA.Status != valueSkipped {
				return nil, errors.New("invalid HPA status")
			}

			item.HPAStatus = &s.HPA.Status
			item.HPAError = s.HPA.Error

			item.HPAReason = s.HPA.Reason
			if s.HPA.Status == "ok" {
				arms = append(arms, historicalArm{Arm: hpaLabel, Status: "ok", Steps: s.HPA.Timeline})
			}
		}
	case evictionLabel, commandDrain:
		arms = []historicalArm{{Arm: serviceLabel, Status: s.Status, Windows: s.Windows}}
	default:
		return nil, fmt.Errorf("unknown incident %q", s.Scenario)
	}

	return arms, nil
}

func validateRequestCounts(item *ReplayScenario, l *historicalLoad) error {
	if l.Dispatched != nil && l.Completed != nil && l.Errors != nil {
		if *l.Completed > *l.Dispatched || *l.Errors > *l.Dispatched-*l.Completed {
			return errors.New("invalid request counts")
		}

		if *l.Dispatched == 0 || *l.Errors < *l.Dispatched-*l.Completed {
			item.Complete = false
		}
	}

	return nil
}

func markMissingIncidentArms(s *historicalScenario, item *ReplayScenario, armNames map[string]bool) {
	if s.Scenario == spikeLabel || s.Scenario == rampLabel {
		if !armNames[modeLimited] || !armNames[modeUnlimited] {
			item.Complete = false
		}
	}

	if s.Scenario == rampLabel && (s.HPA == nil || s.HPA.Status != "ok") {
		item.Complete = false
	}
}

func validateRecoveryMeasurements(input *historical, s *historicalScenario, item *ReplayScenario) error {
	if (input.Error != nil && *input.Error != "") || (s.Error != nil && *s.Error != "") {
		item.Complete = false
	}

	for _, v := range []*float64{s.SecondsToRecover, s.DrainSeconds} {
		if v != nil && (!finite(*v) || *v < 0) {
			return errors.New("invalid recovery duration")
		}
	}

	return nil
}

func markIncompleteRecovery(s *historicalScenario, item *ReplayScenario) {
	if s.Scenario == evictionLabel && (s.Recovered == nil || !*s.Recovered) {
		item.Complete = false
	}

	if s.Scenario == commandDrain && incompleteDrain(s) {
		item.Complete = false
	}
}

func incompleteDrain(s *historicalScenario) bool {
	return s.Recovered == nil || !*s.Recovered || s.DrainRC == nil || *s.DrainRC != 0 || s.CordonRC == nil ||
		*s.CordonRC != 0 ||
		s.UncordonRC == nil ||
		*s.UncordonRC != 0
}

func invalidIncidentArm(s *historicalScenario, seen map[string]bool, arm historicalArm) bool {
	return arm.Arm == "" || seen[arm.Arm] ||
		(arm.Status != "ok" && arm.Status != statusFailed && arm.Status != valueSkipped) ||
		invalidIncidentArmForScenario(s, arm)
}

func validateReplayMeasurements(rw ReplayWindow) error {
	for _, v := range []*float64{rw.OfferedRPS, rw.AchievedRPS, rw.P99MS, rw.P50MS, rw.P999MS, rw.MaxMS, rw.ElapsedSinceKill, rw.ElapsedSinceCordon} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0) {
			return errors.New("invalid recorded measurement")
		}
	}

	return nil
}

func validateHistoricalWindowMeasurements(w *historicalWindow) error {
	if w.ReadyEndpoints != nil && *w.ReadyEndpoints < 0 {
		return errors.New("invalid ready endpoint count")
	}

	if w.Duration != nil && (!finite(*w.Duration) || *w.Duration <= 0) {
		return errors.New("invalid window duration")
	}

	for _, v := range []*float64{w.Offered, w.ElapsedSinceKill, w.ElapsedSinceCordon} {
		if v != nil && (!finite(*v) || *v < 0) {
			return errors.New("invalid recorded measurement")
		}
	}

	return nil
}
func finite(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }
