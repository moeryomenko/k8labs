package phase7trace

import (
	"strings"
	"testing"
)

func TestAggregateStrictAndUnqualifiedInputs(t *testing.T) {
	raw := `{"duration_ms":1000,"wakeups":3,"switches_in":3,"switches_out":2,"waits_measured":2,"waits_without_wakeup":1,"wait_total_us":11,"wait_mean_us":5.5,"wait_max_us":8}`

	got, err := ParseAggregate([]byte("bpftrace warning\n" + raw + "\n"))
	if err != nil || got.WaitsMeasured != 2 || got.WaitMeanUS != "5.5" {
		t.Fatalf("%+v %v", got, err)
	}

	cases := []string{
		strings.Replace(
			raw,
			`"waits_measured":2`,
			`"waits_measured":null`,
			1,
		), strings.Replace(raw, `"wakeups":3`, `"wakeups":3,"wakeups":4`, 1), strings.Replace(raw, `"waits_without_wakeup":1`, `"waits_without_wakeup":2`, 1), strings.Replace(raw, `"wait_mean_us":5.5`, `"wait_mean_us":7`, 1), raw + "\n{bad",
		strings.Replace(raw, `"wakeups":3`, `"wakeups":1`, 1),
		strings.Replace(raw, `"wait_max_us":8`, `"wait_max_us":12`, 1),
		strings.Replace(raw, `"wait_max_us":8`, `"wait_max_us":4`, 1),
		strings.Replace(raw, `"wait_mean_us":5.5`, `"wait_mean_us":5.4`, 1),
		strings.Replace(raw, `"wait_mean_us":5.5`, `"wait_mean_us":5.50`, 1),
	}
	for _, bad := range cases {
		if _, err := ParseAggregate([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}

	submicro := `{"duration_ms":1,"wakeups":2,"switches_in":2,"switches_out":2,"waits_measured":2,"waits_without_wakeup":0,"wait_total_us":1,"wait_mean_us":0.5,"wait_max_us":0}`
	if _, err := ParseAggregate([]byte(submicro)); err != nil {
		t.Fatalf("valid flooring rejected: %v", err)
	}

	large := `{"duration_ms":1,"wakeups":1,"switches_in":1,"switches_out":1,"waits_measured":1,"waits_without_wakeup":0,"wait_total_us":18446744073709551615,"wait_mean_us":18446744073709551615.0,"wait_max_us":18446744073709551615}`

	got, err = ParseAggregate([]byte(large))
	if err != nil || got.WaitMeanUS != "18446744073709551615.0" {
		t.Fatalf("large value lost: %+v %v", got, err)
	}
}
