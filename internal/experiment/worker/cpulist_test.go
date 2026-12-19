package worker

import (
	"reflect"
	"testing"
)

func TestCPUListRanges(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  []int
	}{{"0-1,4", []int{0, 1, 4}}, {"3", []int{3}}, {"", []int{}}} {
		got, err := ParseCPUList(tc.input)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%q: %v %v", tc.input, got, err)
		}
	}

	for _, input := range []string{"1-0", "1,1", "-1", "0-1048576", "1,,2"} {
		if _, err := ParseCPUList(input); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
}
