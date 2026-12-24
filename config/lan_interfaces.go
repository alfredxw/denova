//go:build !windows

package config

import "net"

func lanInterfaceAddresses() ([]net.Addr, error) {
	candidates, err := lanInterfaceCandidates()
	if err != nil {
		return nil, err
	}
	addrs := make([]net.Addr, 0, len(candidates))
	for _, c := range candidates {
		addrs = append(addrs, &net.IPNet{IP: c.ip, Mask: net.CIDRMask(32, 32)})
	}
	return addrs, nil
}

func lanInterfaceCandidates() ([]lanAddressCandidate, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var candidates []lanAddressCandidate
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		p2p := iface.Flags&net.FlagPointToPoint != 0
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addresses {
			if ipNet, ok := a.(*net.IPNet); ok {
				candidates = append(candidates, lanAddressCandidate{
					name:         iface.Name,
					ip:           ipNet.IP,
					pointToPoint: p2p,
				})
			}
		}
	}
	return candidates, nil
}
