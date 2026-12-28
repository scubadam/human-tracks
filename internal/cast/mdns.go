package cast

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	mdnsMulticastAddr = "224.0.0.251:5353"
	castServiceName   = "_googlecast._tcp.local"
)

type DiscoveredDevice struct {
	ID           string `json:"id"`
	FriendlyName string `json:"friendly_name"`
	Model        string `json:"model,omitempty"`
	Host         string `json:"host"`
	Port         int    `json:"port"`
}

func (d DiscoveredDevice) Addr() string {
	return net.JoinHostPort(d.Host, fmt.Sprintf("%d", d.Port))
}

// DiscoverMDNS sends multicast PTR queries for _googlecast._tcp.local. and collects responses.
// It transmits both a QU (unicast-reply) query from an ephemeral socket and, on Linux, a QM
// (multicast-reply) query on a shared :5353 socket so cross-VLAN mDNS reflectors are discovered.
func DiscoverMDNS(ctx context.Context, timeout time.Duration) ([]DiscoveredDevice, error) {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	raddr, err := net.ResolveUDPAddr("udp4", mdnsMulticastAddr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	conns := []*net.UDPConn{conn}
	_, _ = conn.WriteToUDP(BuildPTRQuery(castServiceName), raddr)

	if mconn, merr := openSharedMDNSConn(raddr, BuildPTRQueryQM(castServiceName)); merr == nil && mconn != nil {
		defer mconn.Close()
		conns = append(conns, mconn)
	}

	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	stopCancels := make([]func() bool, 0, len(conns))
	for _, c := range conns {
		_ = c.SetReadDeadline(deadline)
		cc := c
		stopCancels = append(stopCancels, context.AfterFunc(ctx, func() {
			_ = cc.Close()
		}))
	}
	defer func() {
		for _, stop := range stopCancels {
			stop()
		}
	}()

	type rawPacket struct {
		data       []byte
		fallbackIP string
	}
	pkts := make(chan rawPacket, 64)
	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Add(1)
		go func(uc *net.UDPConn) {
			defer wg.Done()
			buf := make([]byte, 8192)
			for {
				if ctx.Err() != nil {
					return
				}
				n, src, err := uc.ReadFromUDP(buf)
				if err != nil {
					return
				}
				cp := make([]byte, n)
				copy(cp, buf[:n])
				select {
				case pkts <- rawPacket{data: cp, fallbackIP: src.IP.String()}:
				case <-ctx.Done():
					return
				}
			}
		}(c)
	}

	go func() {
		wg.Wait()
		close(pkts)
	}()

	byKey := make(map[string]DiscoveredDevice)
	for rp := range pkts {
		devices := ParseMDNSResponse(rp.data, rp.fallbackIP)
		for _, dev := range devices {
			key := dev.ID
			if key == "" {
				key = dev.Addr()
			}
			byKey[key] = dev
		}
	}

	out := make([]DiscoveredDevice, 0, len(byKey))
	for _, dev := range byKey {
		out = append(out, dev)
	}
	return out, nil
}

// BuildPTRQuery encodes a DNS PTR query with RFC 6762 QU bit (unicast reply) set.
func BuildPTRQuery(serviceName string) []byte {
	return buildPTRQueryWithClass(serviceName, 0x8001)
}

// BuildPTRQueryQM encodes a standard DNS PTR query requesting multicast (QM) replies.
func BuildPTRQueryQM(serviceName string) []byte {
	return buildPTRQueryWithClass(serviceName, 0x0001)
}

func buildPTRQueryWithClass(serviceName string, qclass uint16) []byte {
	pkt := make([]byte, 12)
	// Flags = 0 (standard query), QDCOUNT = 1
	binary.BigEndian.PutUint16(pkt[4:6], 1)
	for _, label := range strings.Split(strings.Trim(serviceName, "."), ".") {
		if len(label) == 0 || len(label) > 63 {
			continue
		}
		pkt = append(pkt, byte(len(label)))
		pkt = append(pkt, label...)
	}
	pkt = append(pkt, 0x00) // root terminator
	var tail [4]byte
	binary.BigEndian.PutUint16(tail[0:2], 12)     // QTYPE PTR
	binary.BigEndian.PutUint16(tail[2:4], qclass) // QCLASS IN (+ optional QU bit)
	return append(pkt, tail[:]...)
}

// ParseMDNSResponse parses DNS PTR/SRV/A/TXT records from a Cast mDNS reply.
func ParseMDNSResponse(pkt []byte, fallbackIP string) []DiscoveredDevice {
	if len(pkt) < 12 || pkt[2]&0x80 == 0 {
		return nil
	}
	qdCount := int(binary.BigEndian.Uint16(pkt[4:6]))
	anCount := int(binary.BigEndian.Uint16(pkt[6:8]))
	nsCount := int(binary.BigEndian.Uint16(pkt[8:10]))
	arCount := int(binary.BigEndian.Uint16(pkt[10:12]))

	offset := 12
	for i := 0; i < qdCount; i++ {
		_, next, ok := readDNSName(pkt, offset)
		if !ok || next+4 > len(pkt) {
			return nil
		}
		offset = next + 4
	}

	totalRR := anCount + nsCount + arCount
	type srvInfo struct {
		target string
		port   int
	}
	var instances []string
	srvs := make(map[string]srvInfo)
	txts := make(map[string]map[string]string)
	ips := make(map[string]string)

	for i := 0; i < totalRR && offset < len(pkt); i++ {
		name, next, ok := readDNSName(pkt, offset)
		if !ok || next+10 > len(pkt) {
			break
		}
		rtype := binary.BigEndian.Uint16(pkt[next : next+2])
		rdlen := int(binary.BigEndian.Uint16(pkt[next+8 : next+10]))
		rdataStart := next + 10
		rdataEnd := rdataStart + rdlen
		if rdataEnd > len(pkt) {
			break
		}
		offset = rdataEnd

		lowerName := strings.ToLower(strings.TrimSuffix(name, "."))
		switch rtype {
		case 12: // PTR
			if lowerName == castServiceName {
				if inst, _, ok := readDNSName(pkt, rdataStart); ok {
					instances = append(instances, strings.ToLower(strings.TrimSuffix(inst, ".")))
				}
			}
		case 33: // SRV
			if rdlen >= 6 {
				port := int(binary.BigEndian.Uint16(pkt[rdataStart+4 : rdataStart+6]))
				if target, _, ok := readDNSName(pkt, rdataStart+6); ok {
					srvs[lowerName] = srvInfo{target: strings.ToLower(strings.TrimSuffix(target, ".")), port: port}
				}
			}
		case 1: // A
			if rdlen == 4 {
				ips[lowerName] = net.IP(pkt[rdataStart:rdataEnd]).String()
			}
		case 16: // TXT
			kv := txts[lowerName]
			if kv == nil {
				kv = make(map[string]string)
				txts[lowerName] = kv
			}
			pos := rdataStart
			for pos < rdataEnd {
				slen := int(pkt[pos])
				pos++
				if pos+slen > rdataEnd {
					break
				}
				entry := string(pkt[pos : pos+slen])
				pos += slen
				if k, v, ok := strings.Cut(entry, "="); ok {
					kv[k] = v
				}
			}
		}
	}

	if len(instances) == 0 {
		suffix := "." + castServiceName
		for inst := range srvs {
			if strings.HasSuffix(inst, suffix) {
				instances = append(instances, inst)
			}
		}
	}

	seen := make(map[string]struct{})
	var out []DiscoveredDevice
	for _, inst := range instances {
		if _, dup := seen[inst]; dup {
			continue
		}
		seen[inst] = struct{}{}
		srv, ok := srvs[inst]
		if !ok || srv.port <= 0 {
			continue
		}
		host := ips[srv.target]
		if host == "" {
			host = fallbackIP
		}
		if host == "" {
			continue
		}
		kv := txts[inst]
		fn := kv["fn"]
		if fn == "" {
			fn = strings.TrimSuffix(inst, "."+castServiceName)
		}
		out = append(out, DiscoveredDevice{
			ID:           kv["id"],
			FriendlyName: fn,
			Model:        kv["md"],
			Host:         host,
			Port:         srv.port,
		})
	}
	return out
}

func readDNSName(pkt []byte, offset int) (string, int, bool) {
	var labels []string
	cur := offset
	nextOffset := -1
	jumped := false

	for jumps := 0; jumps < 16; jumps++ {
		if cur >= len(pkt) {
			return "", 0, false
		}
		length := int(pkt[cur])
		if length == 0 {
			if !jumped {
				nextOffset = cur + 1
			}
			return strings.Join(labels, "."), nextOffset, true
		}
		if length&0xC0 == 0xC0 {
			if cur+1 >= len(pkt) {
				return "", 0, false
			}
			ptr := int(binary.BigEndian.Uint16(pkt[cur:cur+2]) & 0x3FFF)
			if !jumped {
				nextOffset = cur + 2
				jumped = true
			}
			cur = ptr
			continue
		}
		cur++
		if cur+length > len(pkt) {
			return "", 0, false
		}
		labels = append(labels, string(pkt[cur:cur+length]))
		cur += length
	}
	return "", 0, false
}
