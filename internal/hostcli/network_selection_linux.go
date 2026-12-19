//go:build linux

package hostcli

import (
	"fmt"
	"net/netip"

	"github.com/moeryomenko/k8labs/internal/config"
)

type networkSelection struct {
	Cluster    string
	BridgeName string
	Gateway    string
}

func (s networkSelection) bridgeLabel() string {
	return fmt.Sprintf("%s (%s)", s.BridgeName, s.Gateway)
}

func resolveNetworkSelection(o Options) (networkSelection, error) {
	c, _, err := load(o)
	if err != nil {
		return networkSelection{}, err
	}

	return networkSelectionFromConfig(c, o)
}

func networkSelectionFromConfig(c config.Config, o Options) (networkSelection, error) {
	name := o.Cluster
	if name == "" && !o.ClusterExplicit {
		name = c.DefaultCluster
	}

	cl, ok := c.Clusters[name]
	if !ok {
		return networkSelection{}, fmt.Errorf("unknown cluster %q", name)
	}

	prefix, err := netip.ParsePrefix(cl.Network.CIDR)
	if err != nil {
		return networkSelection{}, err
	}

	return networkSelection{
		Cluster:    name,
		BridgeName: cl.Network.BridgeName,
		Gateway:    fmt.Sprintf("%s/%d", cl.Network.Gateway, prefix.Bits()),
	}, nil
}
