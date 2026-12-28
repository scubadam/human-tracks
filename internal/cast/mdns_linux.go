//go:build linux

package cast

import (
	"context"
	"net"
	"syscall"
)

const soReusePort = 15

// openSharedMDNSConn binds a shared UDP :5353 listener (coexisting with avahi-daemon via
// SO_REUSEADDR + SO_REUSEPORT), joins 224.0.0.251 on every active multicast IPv4 interface
// so cross-VLAN mDNS reflector replies are received, and transmits qmQuery on each interface.
func openSharedMDNSConn(raddr *net.UDPAddr, qmQuery []byte) (*net.UDPConn, error) {
	lc := net.ListenConfig{
		Control: func(_, _ string, c syscall.RawConn) error {
			var sockErr error
			if err := c.Control(func(fd uintptr) {
				if err := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
					sockErr = err
					return
				}
				// Best-effort SO_REUSEPORT so we coexist with avahi-daemon or other mDNS listeners.
				_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soReusePort, 1)
			}); err != nil {
				return err
			}
			return sockErr
		},
	}

	pc, err := lc.ListenPacket(context.Background(), "udp4", ":5353")
	if err != nil {
		return nil, err
	}
	conn, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close()
		return nil, net.InvalidAddrError("expected udp4 PacketConn")
	}

	raw, err := conn.SyscallConn()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	mcastIP := [4]byte{224, 0, 0, 251}
	join := func(ifIP [4]byte) {
		_ = raw.Control(func(fd uintptr) {
			mreq := syscall.IPMreq{
				Multiaddr: mcastIP,
				Interface: ifIP,
			}
			_ = syscall.SetsockoptIPMreq(int(fd), syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, &mreq)
		})
	}

	// Always join on default route interface as well.
	join([4]byte{0, 0, 0, 0})

	var sentAny bool
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			var ifIP [4]byte
			copy(ifIP[:], ip4)
			join(ifIP)
			if len(qmQuery) > 0 {
				var setErr error
				if err := raw.Control(func(fd uintptr) {
					setErr = syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, ifIP)
				}); err == nil && setErr == nil {
					if _, err := conn.WriteToUDP(qmQuery, raddr); err == nil {
						sentAny = true
					}
				}
			}
		}
	}

	if !sentAny && len(qmQuery) > 0 {
		_, _ = conn.WriteToUDP(qmQuery, raddr)
	}
	return conn, nil
}
