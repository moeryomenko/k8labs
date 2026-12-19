// Package network models the workload L2 segment: the gateway bridge, its
// nftables NAT table, and the k8netd user service.
//
// Every host mutation is rendered as a Command and handed to an injected
// Runner. The package reads bridge membership from an injected sysfs root and
// never invokes a shell, so lifecycle behavior is exercisable with fakes and
// temporary directories before a fenced host adapter wires it to a real host.
package network

import (
	"context"
	"fmt"
	"strings"
)

const (
	// IPProgram manages links and addresses.
	IPProgram = "ip"
	// NFTProgram manages the NAT table and rules.
	NFTProgram = "nft"
	// SystemctlProgram manages the k8netd user unit.
	SystemctlProgram = "systemctl"
	// NFTFamily is the nftables family carrying the NAT table.
	NFTFamily = "inet"
	// NFTChain is the postrouting chain that holds the masquerade rule.
	NFTChain = "postrouting"
	// NFTPriority is the priority of the NAT postrouting hook.
	NFTPriority = "100"
)

// Command is one external program invocation without shell interpretation.
type Command struct {
	Program string
	Args    []string
}

// String renders the command for diagnostics.
func (c Command) String() string {
	if len(c.Args) == 0 {
		return c.Program
	}

	return c.Program + " " + strings.Join(c.Args, " ")
}

// Runner executes the commands the network lifecycle needs.
//
// Run returns captured standard output. It must return an error when the
// program is missing, exits non-zero, or the context is canceled.
type Runner interface {
	Run(ctx context.Context, command Command) (stdout string, err error)
}

// execute checks cancellation and runner presence before invoking the runner.
func execute(ctx context.Context, runner Runner, command Command) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if runner == nil {
		return "", fmt.Errorf("%s: missing command runner", command)
	}

	return runner.Run(ctx, command)
}

func runProgram(ctx context.Context, runner Runner, program string, args []string) error {
	_, err := execute(ctx, runner, Command{Program: program, Args: args})

	return err
}
