package compat

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type outputError struct{ value string }

func (e outputError) Error() string {
	trimmed := strings.TrimSpace(e.value)
	if trimmed != e.value && (trimmed == tableFormat || trimmed == jsonFormat) {
		return fmt.Sprintf(
			"error: invalid value '%s' for '--output <OUTPUT>'\n  [possible values: table, json]\n\n  tip: a similar value exists: '%s'\n\nFor more information, try '--help'.",
			e.value,
			trimmed,
		)
	}

	return fmt.Sprintf(
		"error: invalid value '%s' for '--output <OUTPUT>'\n  [possible values: table, json]\n\nFor more information, try '--help'.",
		e.value,
	)
}

type outputRequiredError struct{}

func (outputRequiredError) Error() string {
	return "error: a value is required for '--output <OUTPUT>' but none was supplied\n  [possible values: table, json]\n\nFor more information, try '--help'."
}

type outputValue string

func (v *outputValue) String() string { return string(*v) }
func (v *outputValue) Set(s string) error {
	if s == "" {
		return outputRequiredError{}
	}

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

		if required, ok := errors.AsType[outputRequiredError](err); ok {
			return previous(c, required)
		}

		if required, ok := errors.AsType[*pflag.ValueRequiredError](err); ok && required.GetSpecifiedName() == "output" {
			return previous(c, outputRequiredError{})
		}

		return previous(c, err)
	})
}
