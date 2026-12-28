package cast

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/scubadam/human-tracks/internal/engine"
)

func TestProtoRoundTrip(t *testing.T) {
	in := CastMessage{
		ProtocolVersion: ProtocolVersionCastV2,
		SourceID:        "sender-0",
		DestinationID:   "receiver-0",
		Namespace:       NamespaceReceiver,
		PayloadType:     PayloadTypeString,
		PayloadUTF8:     `{"type":"GET_STATUS","requestId":1}`,
	}
	got, err := DecodeMessage(EncodeMessage(in))
	if err != nil {
		t.Fatalf("DecodeMessage error = %v", err)
	}
	if got.SourceID != in.SourceID || got.DestinationID != in.DestinationID ||
		got.Namespace != in.Namespace || got.PayloadUTF8 != in.PayloadUTF8 {
		t.Fatalf("round trip mismatch: got %+v, want %+v", got, in)
	}
}

func TestParseMDNSResponse(t *testing.T) {
	encodeName := func(name string) []byte {
		var out []byte
		for _, p := range strings.Split(name, ".") {
			out = append(out, byte(len(p)))
			out = append(out, p...)
		}
		return append(out, 0x00)
	}
	var pkt []byte
	pkt = append(pkt, 0, 0, 0x84, 0x00) // response flags
	pkt = append(pkt, 0, 0, 0, 4)       // QDCOUNT=0, ANCOUNT=4
	pkt = append(pkt, 0, 0, 0, 0)       // NS=0, AR=0

	inst := "Living-Room._googlecast._tcp.local"
	target := "speaker.local"

	// PTR
	ptrData := encodeName(inst)
	pkt = append(pkt, encodeName(castServiceName)...)
	pkt = append(pkt, 0, 12, 0, 1, 0, 0, 0, 120)
	pkt = binary.BigEndian.AppendUint16(pkt, uint16(len(ptrData)))
	pkt = append(pkt, ptrData...)

	// SRV
	var srvData []byte
	srvData = append(srvData, 0, 0, 0, 0, 0x1F, 0x49) // port 8009
	srvData = append(srvData, encodeName(target)...)
	pkt = append(pkt, encodeName(inst)...)
	pkt = append(pkt, 0, 33, 0, 1, 0, 0, 0, 120)
	pkt = binary.BigEndian.AppendUint16(pkt, uint16(len(srvData)))
	pkt = append(pkt, srvData...)

	// A record (RFC 5737 documentation IP 192.0.2.50)
	pkt = append(pkt, encodeName(target)...)
	pkt = append(pkt, 0, 1, 0, 1, 0, 0, 0, 120, 0, 4, 192, 0, 2, 50)

	// TXT
	txtEntries := []string{"fn=Living Room Speaker", "md=Nest Audio", "id=uuid-test-1"}
	var txtData []byte
	for _, s := range txtEntries {
		txtData = append(txtData, byte(len(s)))
		txtData = append(txtData, s...)
	}
	pkt = append(pkt, encodeName(inst)...)
	pkt = append(pkt, 0, 16, 0, 1, 0, 0, 0, 120)
	pkt = binary.BigEndian.AppendUint16(pkt, uint16(len(txtData)))
	pkt = append(pkt, txtData...)

	devs := ParseMDNSResponse(pkt, "")
	if len(devs) != 1 {
		t.Fatalf("got %d devices, want 1", len(devs))
	}
	d := devs[0]
	if d.FriendlyName != "Living Room Speaker" || d.Host != "192.0.2.50" || d.Port != 8009 || d.ID != "uuid-test-1" {
		t.Fatalf("unexpected device: %+v", d)
	}
}

func TestClientMockCastV2SpeakerSkipsAITrack(t *testing.T) {
	cert := selfSignedCert(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	queueNextCh := make(chan map[string]any, 2)
	pongCh := make(chan struct{}, 2)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		// Read CONNECT & GET_STATUS from client.
		_, _ = ReadFrame(conn)
		_, _ = ReadFrame(conn)

		// Send heartbeat PING.
		_ = WriteFrame(conn, CastMessage{
			ProtocolVersion: ProtocolVersionCastV2,
			SourceID:        "receiver-0",
			DestinationID:   senderID,
			Namespace:       NamespaceHeartbeat,
			PayloadType:     PayloadTypeString,
			PayloadUTF8:     `{"type":"PING"}`,
		})

		// Send RECEIVER_STATUS showing YouTube Music running.
		_ = WriteFrame(conn, CastMessage{
			ProtocolVersion: ProtocolVersionCastV2,
			SourceID:        "receiver-0",
			DestinationID:   senderID,
			Namespace:       NamespaceReceiver,
			PayloadType:     PayloadTypeString,
			PayloadUTF8:     `{"type":"RECEIVER_STATUS","status":{"applications":[{"displayName":"YouTube Music","transportId":"ytm-session-1"}]}}`,
		})

		// Read transport CONNECT + media GET_STATUS (and PONG).
		mediaSent := false
		for {
			msg, err := ReadFrame(conn)
			if err != nil {
				return
			}
			var payload map[string]any
			_ = json.Unmarshal([]byte(msg.PayloadUTF8), &payload)
			if msg.Namespace == NamespaceHeartbeat && payload["type"] == "PONG" {
				pongCh <- struct{}{}
				continue
			}
			if msg.Namespace == NamespaceMedia && payload["type"] == "QUEUE_UPDATE" {
				queueNextCh <- payload
				continue
			}
			if msg.Namespace == NamespaceMedia && payload["type"] == "GET_STATUS" && !mediaSent {
				mediaSent = true
				// 1) Human track (should NOT trigger QUEUE_UPDATE)
				_ = WriteFrame(conn, CastMessage{
					ProtocolVersion: ProtocolVersionCastV2,
					SourceID:        "ytm-session-1",
					DestinationID:   senderID,
					Namespace:       NamespaceMedia,
					PayloadType:     PayloadTypeString,
					PayloadUTF8:     `{"type":"MEDIA_STATUS","status":[{"mediaSessionId":42,"playerState":"PLAYING","media":{"metadata":{"artist":"Real Human Band","title":"Actual Song"}}}]}`,
				})
				// 2) Voice-session packed "Artist - Title" for AI track (SHOULD trigger QUEUE_UPDATE jump:1)
				_ = WriteFrame(conn, CastMessage{
					ProtocolVersion: ProtocolVersionCastV2,
					SourceID:        "ytm-session-1",
					DestinationID:   senderID,
					Namespace:       NamespaceMedia,
					PayloadType:     PayloadTypeString,
					PayloadUTF8:     `{"type":"MEDIA_STATUS","status":[{"mediaSessionId":42,"playerState":"PLAYING","media":{"metadata":{"title":"AI Slop Farm - Generated Loop"}}}]}`,
				})
			}
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var seenTracks []string
	client := NewClient(DiscoveredDevice{ID: "mock-1", FriendlyName: "Mock Speaker", Host: host, Port: port}, []string{"YouTube Music"}, 5*time.Second,
		func(_ context.Context, _ DiscoveredDevice, _ string, tr engine.TrackInput, skipFn func() error) {
			seenTracks = append(seenTracks, tr.Artist+"|"+tr.Title)
			if strings.Contains(tr.Title, "AI Slop Farm") {
				_ = skipFn()
			}
		}, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = client.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case <-pongCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for Cast heartbeat PONG")
	}

	select {
	case cmd := <-queueNextCh:
		if jump, _ := cmd["jump"].(float64); jump != 1 {
			t.Fatalf("expected QUEUE_UPDATE jump=1, got %+v", cmd)
		}
		if sid, _ := cmd["mediaSessionId"].(float64); sid != 42 {
			t.Fatalf("expected mediaSessionId=42, got %+v", cmd)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for Cast QUEUE_UPDATE skip command")
	}
	if len(seenTracks) != 2 {
		t.Fatalf("expected 2 tracks evaluated (human + AI), got %v", seenTracks)
	}
}

func TestMDNSQUBitAndIPv6AddrAndDeviceFilter(t *testing.T) {
	pkt := BuildPTRQuery(castServiceName)
	if len(pkt) < 4 {
		t.Fatal("PTR query too short")
	}
	qclass := binary.BigEndian.Uint16(pkt[len(pkt)-2:])
	if qclass != 0x8001 {
		t.Fatalf("expected RFC 6762 QU bit qclass 0x8001, got 0x%04x", qclass)
	}

	dev := DiscoveredDevice{Host: "fe80::1", Port: 8009, FriendlyName: "Living Room"}
	if got := dev.Addr(); got != "[fe80::1]:8009" {
		t.Fatalf("Addr() = %q, want [fe80::1]:8009", got)
	}

	w := &Watcher{}
	w.cfg.IncludeDevices = []string{"", "  "}
	w.cfg.ExcludeDevices = []string{""}
	if !w.deviceAllowed(dev) {
		t.Fatal("blank include/exclude entries must be ignored")
	}

	qm := BuildPTRQueryQM(castServiceName)
	if len(qm) < 4 {
		t.Fatal("QM PTR query too short")
	}
	if got := binary.BigEndian.Uint16(qm[len(qm)-2:]); got != 0x0001 {
		t.Fatalf("expected QM qclass 0x0001, got 0x%04x", got)
	}
	if got := ParseMDNSResponse(qm, "192.0.2.1"); len(got) != 0 {
		t.Fatalf("expected DNS query frame (QR=0) to be ignored, got %+v", got)
	}
	if !appAllowed("YouTube Music Cast", []string{"YouTube Music"}) {
		t.Fatal("expected substring appAllowed match for YouTube Music Cast")
	}
	if appAllowed("Netflix", []string{"YouTube Music", "YouTube"}) {
		t.Fatal("expected Netflix to be rejected by appAllowed")
	}
	if !appAllowed("Anything", []string{"", "  "}) {
		t.Fatal("blank app allowList entries must be ignored")
	}

	// Ensure unrelated mDNS SRV records (e.g. _matter._tcp.local) are ignored on shared :5353 sockets.
	encodeDNS := func(name string) []byte {
		var out []byte
		for _, p := range strings.Split(name, ".") {
			out = append(out, byte(len(p)))
			out = append(out, p...)
		}
		return append(out, 0x00)
	}
	var matterPkt []byte
	matterPkt = append(matterPkt, 0, 0, 0x84, 0x00, 0, 0, 0, 1, 0, 0, 0, 0)
	var mSrv []byte
	mSrv = append(mSrv, 0, 0, 0, 0, 0x15, 0xA4) // port 5540
	mSrv = append(mSrv, encodeDNS("device.local")...)
	matterPkt = append(matterPkt, encodeDNS("node-1._matter._tcp.local")...)
	matterPkt = append(matterPkt, 0, 33, 0, 1, 0, 0, 0, 120)
	matterPkt = binary.BigEndian.AppendUint16(matterPkt, uint16(len(mSrv)))
	matterPkt = append(matterPkt, mSrv...)
	if got := ParseMDNSResponse(matterPkt, "192.0.2.99"); len(got) != 0 {
		t.Fatalf("expected non-googlecast SRV record to be ignored, got %+v", got)
	}
}

func selfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "mock-cast.example.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}
