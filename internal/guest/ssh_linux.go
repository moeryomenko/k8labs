//go:build linux

package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/execx"
)

var sshTarget = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*@[A-Za-z0-9][A-Za-z0-9.-]*$`)

// SSH invokes a fixed helper with strict host-key checking. It never accepts a
// remote command or executable snippet from the request.
type SSH struct {
	Binary, KnownHosts, PrivateKey, Target string
	Run                                    func(context.Context, execx.Request) (execx.Result, error)
}

func (s SSH) Call(ctx context.Context, req Request) (Response, error) {
	var zero Response
	if invalidCommandSettings(s) {
		return zero, errors.New("invalid SSH configuration")
	}

	if err := req.Validate(time.Now()); err != nil {
		return zero, err
	}

	if err := ctx.Err(); err != nil {
		return zero, err
	}

	deadline, ok := ctx.Deadline()
	if !ok || deadline.After(req.Deadline) {
		return zero, errors.New("SSH deadline exceeds request deadline")
	}

	return callSSHTransport(s, ctx, req, zero)
}

func invalidCommandSettings(s SSH) bool {
	return s.Run == nil || !filepath.IsAbs(s.Binary) || !filepath.IsAbs(s.KnownHosts) || !filepath.IsAbs(s.PrivateKey) ||
		!sshTarget.MatchString(s.Target) ||
		strings.ContainsAny(s.KnownHosts+s.PrivateKey, "\r\n\x00")
}

func callSSHTransport(s SSH, ctx context.Context, req Request, zero Response) (Response, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return zero, err
	}

	args := []string{
		"-F",
		"/dev/null",
		"-o",
		"BatchMode=yes",
		"-o",
		"StrictHostKeyChecking=yes",
		"-o",
		"GlobalKnownHostsFile=/dev/null",
		"-o",
		"UserKnownHostsFile=" + s.KnownHosts,
		"-o",
		"IdentitiesOnly=yes",
		"-o",
		"ClearAllForwardings=yes",
		"-o",
		"ProxyCommand=none",
		"-i",
		s.PrivateKey,
		"--",
		s.Target,
		"/usr/local/bin/k8labs-guest",
	}

	result, err := s.Run(ctx, execx.Request{Path: s.Binary, Args: args, Stdin: data, OutputLimit: 1 << 20})
	if err != nil {
		return zero, err
	}

	if result.ExitCode != 0 {
		return zero, errors.New("guest helper failed")
	}

	dec := json.NewDecoder(bytes.NewReader(result.Stdout))
	dec.DisallowUnknownFields()

	var resp Response
	if err := dec.Decode(&resp); err != nil {
		return zero, err
	}

	var extra any
	if err = dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return zero, errors.New("invalid guest response")
	}

	if resp.Version != Version || resp.Identity != req.Identity || resp.State == "" {
		return zero, errors.New("guest response identity mismatch")
	}

	if err := validateArtifacts(resp.Evidence); err != nil {
		return zero, err
	}

	return resp, nil
}
