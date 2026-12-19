package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	outputFlagName    = "output"
	outputTableFormat = "table"
	unknownValueIndex = -1
)

type flagInventory struct {
	long  map[string]bool
	short map[byte]bool
}

func (inv flagInventory) add(flag *pflag.Flag) {
	if flag == nil {
		return
	}

	inv.long[flag.Name] = true
	if flag.Shorthand != "" {
		inv.short[flag.Shorthand[0]] = true
	}
}

func knownCommandFlags(root *cobra.Command) flagInventory {
	inv := flagInventory{long: map[string]bool{}, short: map[byte]bool{}}

	var walk func(*cobra.Command)

	walk = func(cmd *cobra.Command) {
		cmd.Flags().VisitAll(func(flag *pflag.Flag) { inv.add(flag) })
		cmd.PersistentFlags().VisitAll(func(flag *pflag.Flag) { inv.add(flag) })

		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)

	return inv
}

// validateArgvFlags rejects flags that are known to another command but appear
// before that command can parse them, mirroring clap's placement rules.
func validateArgvFlags(root *cobra.Command, argv []string) error {
	inventory := knownCommandFlags(root)
	current := root
	descending := true

	for index := 0; index < len(argv); index++ {
		arg := argv[index]
		if arg == "--" {
			return nil
		}

		if !strings.HasPrefix(arg, "-") || arg == "-" {
			if descending {
				if child := childCommand(current, arg); child != nil {
					current = child
				} else {
					descending = false
				}
			}

			continue
		}

		next, err := validateFlagToken(current, argv, index, inventory)
		if err != nil || next < 0 {
			return err
		}

		index = next
	}

	return nil
}

func childCommand(cmd *cobra.Command, name string) *cobra.Command {
	for _, child := range cmd.Commands() {
		if child.Name() == name {
			return child
		}

		for _, alias := range child.Aliases {
			if alias == name {
				return child
			}
		}
	}

	return nil
}

func validateFlagToken(
	cmd *cobra.Command,
	argv []string,
	index int,
	inventory flagInventory,
) (int, error) {
	if strings.HasPrefix(argv[index], "--") {
		return validateLongFlag(cmd, argv, index, inventory)
	}

	return validateShortFlag(cmd, argv, index, inventory)
}

func validateLongFlag(
	cmd *cobra.Command,
	argv []string,
	index int,
	inventory flagInventory,
) (int, error) {
	name, attached, hasAttached := strings.Cut(strings.TrimPrefix(argv[index], "--"), "=")
	if name == "" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "=") {
		return index, nil
	}

	if name == "help" || name == "version" {
		return unknownValueIndex, nil
	}

	flag := lookupLongFlag(cmd, name)
	if flag == nil {
		if inventory.long[name] {
			return index, unexpectedArgumentError("--" + name)
		}

		return unknownValueIndex, nil
	}

	if hasAttached {
		return index, validateOutputFlagValue(flag, attached)
	}

	if flag.NoOptDefVal != "" {
		return index, nil
	}

	return longFlagValueIndex(flag, argv, index)
}

func lookupLongFlag(cmd *cobra.Command, name string) *pflag.Flag {
	if flag := cmd.Flags().Lookup(name); flag != nil {
		return flag
	}

	if flag := cmd.PersistentFlags().Lookup(name); flag != nil {
		return flag
	}

	for parent := cmd.Parent(); parent != nil; parent = parent.Parent() {
		if flag := parent.PersistentFlags().Lookup(name); flag != nil {
			return flag
		}
	}

	return nil
}

func longFlagValueIndex(flag *pflag.Flag, argv []string, index int) (int, error) {
	if index+1 >= len(argv) {
		if flag.Name == outputFlagName {
			return index, requiredOutputError()
		}

		return index, nil
	}

	value := argv[index+1]
	if err := validateOutputFlagValue(flag, value); err != nil {
		return index, err
	}

	return index + 1, nil
}

func validateShortFlag(
	cmd *cobra.Command,
	argv []string,
	index int,
	inventory flagInventory,
) (int, error) {
	shorthands := argv[index][1:]

	for position := 0; position < len(shorthands); position++ {
		char := shorthands[position]
		if char == '=' || char == 'h' || char == 'V' {
			return unknownValueIndex, nil
		}

		flag := lookupShortFlag(cmd, char)
		if flag == nil {
			if inventory.short[char] {
				return index, unexpectedArgumentError("-" + string(char))
			}

			return unknownValueIndex, nil
		}

		if flag.NoOptDefVal != "" {
			continue
		}

		return shortFlagValueIndex(flag, argv, index, shorthands[position+1:])
	}

	return index, nil
}

func lookupShortFlag(cmd *cobra.Command, char byte) *pflag.Flag {
	name := string(char)
	if flag := cmd.Flags().ShorthandLookup(name); flag != nil {
		return flag
	}

	if flag := cmd.PersistentFlags().ShorthandLookup(name); flag != nil {
		return flag
	}

	for parent := cmd.Parent(); parent != nil; parent = parent.Parent() {
		if flag := parent.PersistentFlags().ShorthandLookup(name); flag != nil {
			return flag
		}
	}

	return nil
}

func shortFlagValueIndex(
	flag *pflag.Flag,
	argv []string,
	index int,
	remainder string,
) (int, error) {
	if remainder != "" {
		value := strings.TrimPrefix(remainder, "=")

		return index, validateOutputFlagValue(flag, value)
	}

	if index+1 >= len(argv) {
		if flag.Name == outputFlagName {
			return index, requiredOutputError()
		}

		return index, nil
	}

	value := argv[index+1]
	if err := validateOutputFlagValue(flag, value); err != nil {
		return index, err
	}

	return index + 1, nil
}

func validateOutputFlagValue(flag *pflag.Flag, value string) error {
	if flag.Name != outputFlagName {
		return nil
	}

	if value == "" {
		return requiredOutputError()
	}

	if value == outputTableFormat || value == jsonFormat {
		return nil
	}

	return invalidOutputError(value)
}

type usageTextError string

func (e usageTextError) Error() string { return string(e) }

func requiredOutputError() error {
	return usageTextError(
		"error: a value is required for '--output <OUTPUT>' but none was supplied\n  [possible values: table, json]\n\nFor more information, try '--help'.",
	)
}

func invalidOutputError(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed != value && (trimmed == outputTableFormat || trimmed == jsonFormat) {
		return usageTextError(fmt.Sprintf(
			"error: invalid value '%s' for '--output <OUTPUT>'\n  [possible values: table, json]\n\n  tip: a similar value exists: '%s'\n\nFor more information, try '--help'.",
			value,
			trimmed,
		))
	}

	return usageTextError(fmt.Sprintf(
		"error: invalid value '%s' for '--output <OUTPUT>'\n  [possible values: table, json]\n\nFor more information, try '--help'.",
		value,
	))
}

func unexpectedArgumentError(display string) error {
	return usageTextError(fmt.Sprintf(
		"error: unexpected argument '%s' found\n\nFor more information, try '--help'.",
		display,
	))
}
