package compat

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type outputError struct{ value string }

func (e outputError) Error() string {
	return fmt.Sprintf(
		"error: invalid value '%s' for '--output <OUTPUT>'\n  [possible values: table, json]\n\nFor more information, try '--help'.",
		e.value,
	)
}

type outputValue string

func (v *outputValue) String() string { return string(*v) }
func (v *outputValue) Set(s string) error {
	if s != tableFormat && s != jsonFormat {
		return outputError{s}
	}

	*v = outputValue(s)

	return nil
}
func (*outputValue) Type() string { return "string" }
func outputFlag(f *pflag.FlagSet) { v := new(outputValue); f.Var(v, "output", "table or json") }
func installOutputErrors(root *cobra.Command) {
	previous := root.FlagErrorFunc()
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		if invalid, ok := errors.AsType[outputError](err); ok {
			return previous(c, invalid)
		}

		return previous(c, err)
	})
}
