// Package bootstrap contains offline management bootstrap transformations.
package bootstrap

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

const (
	HostEndpoint = "host.containers.internal"
	startMarker  = "# BEGIN k8labs host API endpoint"
	endMarker    = "# END k8labs host API endpoint"
)

func safeAddress(raw string) (netip.Addr, error) {
	a, err := netip.ParseAddr(raw)
	if err != nil || !a.Is4() || a.IsUnspecified() || a.IsLoopback() || a.IsMulticast() {
		return netip.Addr{}, errors.New("unsafe host endpoint address")
	}

	return a, nil
}

func ParseHostEndpoint(text string) (string, error) {
	addresses := map[netip.Addr]bool{}

	for _, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "#")

		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		found := false

		for _, name := range fields[1:] {
			if name == HostEndpoint {
				found = true
			}
		}

		if !found {
			continue
		}

		a, err := safeAddress(fields[0])
		if err != nil {
			return "", err
		}

		addresses[a] = true
	}

	if len(addresses) != 1 {
		return "", errors.New("host endpoint must have exactly one IPv4 address")
	}

	for addr := range addresses {
		return addr.String(), nil
	}

	return "", errors.New("missing host endpoint")
}

var (
	hostsPlugin = regexp.MustCompile(`(?m)^\s*hosts(?:\s|\{)`)
	rootServer  = regexp.MustCompile(`(?m)^\s*\.:53\s*\{[^\S\n]*$`)
)

func Corefile(text, address string) (string, error) {
	a, err := safeAddress(address)
	if err != nil {
		return "", err
	}

	block := fmt.Sprintf(
		"%s\n    hosts {\n        %s %s\n        fallthrough\n    }\n    %s",
		startMarker,
		a.String(),
		HostEndpoint,
		endMarker,
	)

	start, end := strings.Index(text, startMarker), strings.Index(text, endMarker)
	if (start < 0) != (end < 0) || start >= 0 && end < start || strings.Count(text, startMarker) > 1 ||
		strings.Count(text, endMarker) > 1 {
		return "", errors.New("malformed managed host endpoint block")
	}

	if start >= 0 {
		line := strings.LastIndex(text[:start], "\n") + 1

		end += len(endMarker)
		if n := strings.Index(text[end:], "\n"); n >= 0 {
			end += n + 1
		} else {
			end = len(text)
		}

		return text[:line] + block + "\n" + text[end:], nil
	}

	return checkCorefileDirectives(text, a, block)
}

func checkCorefileDirectives(text string, a netip.Addr, block string) (string, error) {
	for _, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "#")

		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		for _, name := range fields[1:] {
			if name == HostEndpoint {
				if fields[0] == a.String() {
					return text, nil
				}

				return "", errors.New("conflicting unmanaged host endpoint mapping")
			}
		}
	}

	if hostsPlugin.MatchString(text) {
		return "", errors.New("unmanaged hosts plugin")
	}

	loc := rootServer.FindStringIndex(text)
	if loc == nil {
		return "", errors.New("CoreDNS root server block missing")
	}

	return text[:loc[1]] + "\n" + block + text[loc[1]:], nil
}
