package cast

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
)

const (
	ProtocolVersionCastV2 = 0
	PayloadTypeString     = 0
	PayloadTypeBinary     = 1
	maxFrameSize          = 1 << 20 // 1 MiB safety limit

	NamespaceConnection = "urn:x-cast:com.google.cast.tp.connection"
	NamespaceHeartbeat  = "urn:x-cast:com.google.cast.tp.heartbeat"
	NamespaceReceiver   = "urn:x-cast:com.google.cast.receiver"
	NamespaceMedia      = "urn:x-cast:com.google.cast.media"
)

type CastMessage struct {
	ProtocolVersion int32
	SourceID        string
	DestinationID   string
	Namespace       string
	PayloadType     int32
	PayloadUTF8     string
	PayloadBinary   []byte
}

func EncodeMessage(m CastMessage) []byte {
	var body []byte
	body = appendVarintField(body, 1, uint64(m.ProtocolVersion))
	body = appendBytesField(body, 2, []byte(m.SourceID))
	body = appendBytesField(body, 3, []byte(m.DestinationID))
	body = appendBytesField(body, 4, []byte(m.Namespace))
	body = appendVarintField(body, 5, uint64(m.PayloadType))
	if m.PayloadType == PayloadTypeString {
		body = appendBytesField(body, 6, []byte(m.PayloadUTF8))
	} else if len(m.PayloadBinary) > 0 {
		body = appendBytesField(body, 7, m.PayloadBinary)
	}
	return body
}

func DecodeMessage(data []byte) (CastMessage, error) {
	var msg CastMessage
	i := 0
	for i < len(data) {
		tag, n := decodeVarint(data[i:])
		if n <= 0 {
			return msg, fmt.Errorf("invalid protobuf tag at offset %d", i)
		}
		i += n
		fieldNum := tag >> 3
		wireType := tag & 0x7

		switch wireType {
		case 0: // varint
			v, vn := decodeVarint(data[i:])
			if vn <= 0 {
				return msg, fmt.Errorf("invalid varint for field %d", fieldNum)
			}
			i += vn
			switch fieldNum {
			case 1:
				if v > math.MaxInt32 {
					return msg, fmt.Errorf("protocol_version overflow")
				}
				msg.ProtocolVersion = int32(v)
			case 5:
				if v > math.MaxInt32 {
					return msg, fmt.Errorf("payload_type overflow")
				}
				msg.PayloadType = int32(v)
			}
		case 2: // length-delimited
			l, ln := decodeVarint(data[i:])
			if ln <= 0 {
				return msg, fmt.Errorf("invalid length for field %d", fieldNum)
			}
			i += ln
			if l > uint64(len(data)-i) {
				return msg, fmt.Errorf("truncated field %d (len %d > %d)", fieldNum, l, len(data)-i)
			}
			val := data[i : i+int(l)]
			i += int(l)
			switch fieldNum {
			case 2:
				msg.SourceID = string(val)
			case 3:
				msg.DestinationID = string(val)
			case 4:
				msg.Namespace = string(val)
			case 6:
				msg.PayloadUTF8 = string(val)
			case 7:
				cp := make([]byte, len(val))
				copy(cp, val)
				msg.PayloadBinary = cp
			}
		case 1: // 64-bit
			if i+8 > len(data) {
				return msg, fmt.Errorf("truncated 64-bit field %d", fieldNum)
			}
			i += 8
		case 5: // 32-bit
			if i+4 > len(data) {
				return msg, fmt.Errorf("truncated 32-bit field %d", fieldNum)
			}
			i += 4
		default:
			return msg, fmt.Errorf("unsupported wire type %d", wireType)
		}
	}
	return msg, nil
}

func WriteFrame(w io.Writer, msg CastMessage) error {
	payload := EncodeMessage(msg)
	if len(payload) > maxFrameSize {
		return fmt.Errorf("cast frame size %d exceeds max %d", len(payload), maxFrameSize)
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func ReadFrame(r io.Reader) (CastMessage, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return CastMessage{}, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > maxFrameSize {
		return CastMessage{}, fmt.Errorf("invalid cast frame length: %d", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return CastMessage{}, err
	}
	return DecodeMessage(buf)
}

func appendVarintField(dst []byte, field uint64, val uint64) []byte {
	dst = appendVarint(dst, field<<3)
	return appendVarint(dst, val)
}

func appendBytesField(dst []byte, field uint64, val []byte) []byte {
	dst = appendVarint(dst, (field<<3)|2)
	dst = appendVarint(dst, uint64(len(val)))
	return append(dst, val...)
}

func appendVarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

func decodeVarint(src []byte) (uint64, int) {
	var val uint64
	var shift uint
	for i := 0; i < len(src) && i < 10; i++ {
		b := src[i]
		val |= uint64(b&0x7f) << shift
		if b < 0x80 {
			return val, i + 1
		}
		shift += 7
	}
	return 0, 0
}
