//go:build !linux

package cast

import (
	"errors"
	"net"
)

var errSharedMDNSUnsupported = errors.New("shared mDNS listener unsupported on this platform")

func openSharedMDNSConn(_ *net.UDPAddr, _ []byte) (*net.UDPConn, error) {
	return nil, errSharedMDNSUnsupported
}
