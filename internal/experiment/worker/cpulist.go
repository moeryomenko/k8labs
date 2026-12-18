package worker

import (
	"errors"
	"strconv"
	"strings"
)

// ParseCPUList decodes Linux CPU ranges with an explicit size bound.
func ParseCPUList(input string) ([]int, error) {
	if input == "" {
		return []int{}, nil
	}
	var result []int
	previous := -1
	for _, part := range strings.Split(input, ",") {
		bits := strings.Split(part, "-")
		if len(bits) < 1 || len(bits) > 2 || bits[0] == "" {
			return nil, errors.New("invalid CPU list")
		}
		start, err := strconv.Atoi(bits[0])
		if err != nil || start < 0 || start > 1048575 || start <= previous {
			return nil, errors.New("invalid CPU range")
		}
		end := start
		if len(bits) == 2 {
			end, err = strconv.Atoi(bits[1])
			if err != nil || end < start || end > 1048575 {
				return nil, errors.New("invalid CPU range")
			}
		}
		if len(result)+end-start+1 > 1048576 {
			return nil, errors.New("CPU list too large")
		}
		for i := start; i <= end; i++ {
			result = append(result, i)
		}
		previous = end
	}
	return result, nil
}
