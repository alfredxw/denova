package config

import (
	"net"
	"testing"
)

func TestLANAddressMatchesActiveWindowsInterfaces(t *testing.T) {
	interfaces, err := net.Interfaces()
	check(t, err == nil, "net.Interfaces: %v", err)
	var expected []net.Addr
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp != 0 && iface.Flags&net.FlagLoopback == 0 {
			addrs, err := iface.Addrs()
			check(t, err == nil, "iface.Addrs: %v", err)
			expected = append(expected, addrs...)
		}
	}
	addresses, err := lanInterfaceAddresses()
	check(t, err == nil && selectLANAddress(addresses) == selectLANAddress(expected), "LAN address=%s want=%s err=%v", selectLANAddress(addresses), selectLANAddress(expected), err)
}
