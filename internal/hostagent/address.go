package hostagent

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/netip"
)

// Address derives the explicitly selected HostAgent IPv4 address from a Kind
// network inspection payload. It performs no host or network operations.
func Address(raw []byte, override string) (string, error) {
	var networks []struct {
		Subnets []struct {
			Subnet  string `json:"subnet"`
			Gateway string `json:"gateway"`
		} `json:"subnets"`
	}
	if err := json.Unmarshal(raw, &networks); err != nil || len(networks) != 1 {
		return "", errors.New("invalid Kind network inspection")
	}

	for _, subnet := range networks[0].Subnets {
		prefix, err := netip.ParsePrefix(subnet.Subnet)
		if err != nil {
			return "", err
		}

		if !prefix.Addr().Is4() {
			continue
		}

		network := prefix.Masked().Addr()
		first := network.As4()
		last := binary.BigEndian.Uint32(first[:]) | (^uint32(0) >> prefix.Bits())

		var broadcastBytes [4]byte
		binary.BigEndian.PutUint32(broadcastBytes[:], last)
		broadcast := netip.AddrFrom4(broadcastBytes)

		gateway, err := netip.ParseAddr(subnet.Gateway)
		if invalidGateway(prefix, err, network, gateway) || gateway == broadcast {
			return "", errors.New("invalid Kind gateway")
		}

		address := gateway.Next()
		if override != "" {
			address, err = netip.ParseAddr(override)
			if err != nil {
				return "", err
			}
		}

		return validateSelectedAddress(prefix, network, broadcast, gateway, address)
	}

	return "", errors.New("no IPv4 subnet in the Kind network")
}

func invalidGateway(prefix netip.Prefix, err error, network, gateway netip.Addr) bool {
	return err != nil || !gateway.Is4() || !prefix.Contains(gateway) || gateway == network
}

func validateSelectedAddress(prefix netip.Prefix, network, broadcast, gateway, address netip.Addr) (string, error) {
	if !address.Is4() || !prefix.Contains(address) || address == gateway || address == network || address == broadcast ||
		address.IsUnspecified() ||
		address.IsLoopback() ||
		address.IsMulticast() {
		return "", errors.New("HostAgent address must be a non-gateway IPv4 address on the Kind network")
	}

	return address.String(), nil
}
