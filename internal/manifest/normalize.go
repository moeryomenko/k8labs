// Package manifest normalizes documented shell-style defaults without evaluation.
package manifest

import "regexp"

var defaults = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*:=([^}]*)\}`)

func Normalize(data []byte) []byte {
	return defaults.ReplaceAllFunc(data, func(b []byte) []byte { return defaults.FindSubmatch(b)[1] })
}
