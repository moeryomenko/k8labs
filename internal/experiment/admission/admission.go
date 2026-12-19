// Package admission validates declared evidence before experimental eligibility.
// These pure checks do not perform fixture mutations or recovery.
package admission

import "errors"

type Observer struct {
	Name       string
	Required   bool
	Complete   bool
	LostEvents uint64
}

// CheckBandwidth prevents silently substituting an unlimited quota arm.
func CheckBandwidth(scheduler, policy string, verified, enabled bool) error {
	if scheduler == "" || (policy != "limited" && policy != "unlimited") {
		return errors.New("invalid scheduler or policy")
	}

	if policy == "limited" && (scheduler == "scx_lavd" || scheduler == "scx_mavd") && (!verified || !enabled) {
		return errors.New("requested scheduler bandwidth not verified")
	}

	return nil
}

// CheckObservers rejects incomplete or lossy required traces.
func CheckObservers(observers []Observer) error {
	if len(observers) == 0 {
		return errors.New("missing observers")
	}

	names := map[string]bool{}
	for _, o := range observers {
		if o.Name == "" || names[o.Name] {
			return errors.New("invalid observer")
		}

		names[o.Name] = true
		if o.Required && (!o.Complete || o.LostEvents > 0) {
			return errors.New("required observer incomplete or lossy")
		}
	}

	return nil
}

// CheckRestore compares captured and observed settings after recovery.
func CheckRestore(before, after map[string]string) error {
	if len(before) == 0 || len(before) != len(after) {
		return errors.New("missing restoration evidence")
	}

	for name, value := range before {
		if name == "" || value == "" || after[name] != value {
			return errors.New("baseline restoration unverified")
		}
	}

	return nil
}
