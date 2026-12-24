package config

import (
	"errors"
	"net"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// net.Interfaces followed by Interface.Addrs repeats GetAdaptersAddresses for
// every adapter on Windows. One live enumeration preserves the same selection
// rules without caching network state or delaying address changes.
func lanInterfaceAddresses() ([]net.Addr, error) {
	candidates, err := lanInterfaceCandidates()
	if err != nil {
		return nil, err
	}
	addresses := make([]net.Addr, 0, len(candidates))
	for _, c := range candidates {
		addresses = append(addresses, &net.IPNet{IP: c.ip, Mask: net.CIDRMask(32, 32)})
	}
	return addresses, nil
}

func lanInterfaceCandidates() ([]lanAddressCandidate, error) {
	size := uint32(15_000)
	for {
		buffer := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buffer[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, windows.GAA_FLAG_INCLUDE_PREFIX, 0, first, &size)
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) && size > uint32(len(buffer)) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var candidates []lanAddressCandidate
		if size == 0 {
			return candidates, nil
		}
		for adapter := first; adapter != nil; adapter = adapter.Next {
			if adapter.OperStatus != windows.IfOperStatusUp || adapter.IfType == windows.IF_TYPE_SOFTWARE_LOOPBACK {
				continue
			}
			name := windows.UTF16PtrToString(adapter.FriendlyName)
			if desc := windows.UTF16PtrToString(adapter.Description); desc != "" {
				if name != "" {
					name += " " + desc
				} else {
					name = desc
				}
			}
			p2p := adapter.IfType == windows.IF_TYPE_TUNNEL || adapter.IfType == windows.IF_TYPE_PPP
			for unicast := adapter.FirstUnicastAddress; unicast != nil; unicast = unicast.Next {
				address, err := unicast.Address.Sockaddr.Sockaddr()
				if err != nil {
					return nil, err
				}
				if ipv4, ok := address.(*syscall.SockaddrInet4); ok {
					candidates = append(candidates, lanAddressCandidate{
						name:         name,
						ip:           net.IPv4(ipv4.Addr[0], ipv4.Addr[1], ipv4.Addr[2], ipv4.Addr[3]),
						pointToPoint: p2p,
					})
				}
			}
		}
		return candidates, nil
	}
}
