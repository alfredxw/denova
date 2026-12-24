package main

import (
	"net"
	"strconv"
	"testing"

	"denova/config"
)

func TestFrontendPortProbeRejectsOccupiedPort(t *testing.T) {
	for _, host := range []string{config.LocalHTTPHost, config.LANHTTPHost} {
		t.Run(host, func(t *testing.T) {
			listener, err := listenOnPort(host, "0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			port := listener.Addr().(*net.TCPAddr).Port
			preferred := strconv.Itoa(port)

			t.Run("preferred port", func(t *testing.T) {
				if got := selectFrontendPort(host, preferred); got == preferred {
					t.Fatalf("selected occupied frontend port %s", preferred)
				}
			})
			t.Run("fallback port", func(t *testing.T) {
				if got, err := findAvailablePort(host, strconv.Itoa(port-1), 1); err == nil || got != "" {
					t.Fatalf("fallback frontend port = %s, %v; want no available port", got, err)
				}
			})
		})
	}
}

func TestFrontendPortProbeIgnoresOtherLocalAddresses(t *testing.T) {
	// A listener on another local address must not force a loopback-only
	// frontend to change ports. Probe only the address the frontend will use.
	listener, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skipf("Alternate loopback address is unavailable: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	port := listener.Addr().(*net.TCPAddr).Port
	preferred := strconv.Itoa(port)

	t.Run("preferred port", func(t *testing.T) {
		if got := selectFrontendPort(config.LocalHTTPHost, preferred); got != preferred {
			t.Fatalf("selected frontend port = %s, want %s", got, preferred)
		}
	})
	t.Run("fallback port", func(t *testing.T) {
		got, err := findAvailablePort(config.LocalHTTPHost, strconv.Itoa(port-1), 1)
		if err != nil || got != preferred {
			t.Fatalf("fallback frontend port = %s, %v; want %s", got, err, preferred)
		}
	})
}

func TestSelectFrontendPortSkipsReservedBackendPort(t *testing.T) {
	listener, err := listenOnPort(config.LocalHTTPHost, "0")
	if err != nil {
		t.Fatal(err)
	}
	preferred := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if got := selectFrontendPort(config.LocalHTTPHost, preferred, preferred); got == preferred {
		t.Fatalf("selected reserved backend port %s for the frontend", preferred)
	}
}

func TestReserveDesktopBackendListener(t *testing.T) {
	t.Run("local-only uses ephemeral loopback port", func(t *testing.T) {
		ln, port, err := reserveDesktopBackendListener(&config.Config{AllowLANAccess: false, BackendPort: 7789})
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		addr := ln.Addr().(*net.TCPAddr)
		if !addr.IP.IsLoopback() || port == "" || port == "0" {
			t.Fatalf("addr=%v port=%q; want ephemeral loopback listener", addr, port)
		}
	})

	t.Run("LAN access binds stable configured port and shifts if occupied", func(t *testing.T) {
		probe, err := listenOnPort(config.LANHTTPHost, "0")
		if err != nil {
			t.Fatal(err)
		}
		targetPort := probe.Addr().(*net.TCPAddr).Port
		_ = probe.Close()

		ln, port, err := reserveDesktopBackendListener(&config.Config{AllowLANAccess: true, BackendPort: targetPort})
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		if port != strconv.Itoa(targetPort) {
			t.Fatalf("LAN desktop port = %q, want stable %d", port, targetPort)
		}

		ln2, port2, err := reserveDesktopBackendListener(&config.Config{AllowLANAccess: true, BackendPort: targetPort})
		if err != nil {
			t.Fatal(err)
		}
		defer ln2.Close()
		if port2 == port {
			t.Fatalf("occupied LAN desktop port reused %q", port2)
		}
	})
}
