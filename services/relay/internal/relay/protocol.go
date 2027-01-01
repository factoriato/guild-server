// Package relay implements the Co-op Sessions UDP relay (TECH_SPEC §11).
package relay

import (
	"encoding/binary"
	"errors"
)

// Protocol constants. The SDKs implement the same header.
const (
	Magic      uint16 = 0x4752 // "GR"
	Version    byte   = 1
	HeaderSize        = 12
	Broadcast  byte   = 0xFF
	NoSlot     byte   = 0xFE // "from" before a member is bound
	MaxPayload        = 1200
	MaxMembers        = 8
)

// Packet types.
const (
	TypeBind        byte = 0x01
	TypeBound       byte = 0x02
	TypeData        byte = 0x03
	TypePing        byte = 0x04
	TypePong        byte = 0x05
	TypePeerJoined  byte = 0x06
	TypePeerLeft    byte = 0x07
	TypeHostChanged byte = 0x08
	TypeLeave       byte = 0x09
	TypeError       byte = 0x0A
	// 0x10–0x1F are reserved for direct P2P (candidate exchange, punch-through).
)

// Error codes carried by TypeError.
const (
	ErrBadToken     = "bad_token"
	ErrSessionFull  = "session_full"
	ErrNotBound     = "not_bound"
	ErrKicked       = "kicked"
	ErrSessionEnded = "session_ended"
	ErrTooLarge     = "too_large"
)

// Header is the fixed 12-byte prefix, little-endian.
type Header struct {
	Type  byte
	From  byte
	To    byte
	Flags uint16
	Seq   uint32
}

var errShort = errors.New("packet too short")

// Encode writes a packet.
func Encode(h Header, body []byte) []byte {
	b := make([]byte, HeaderSize+len(body))
	binary.LittleEndian.PutUint16(b[0:], Magic)
	b[2] = Version
	b[3] = h.Type
	b[4] = h.From
	b[5] = h.To
	binary.LittleEndian.PutUint16(b[6:], h.Flags)
	binary.LittleEndian.PutUint32(b[8:], h.Seq)
	copy(b[HeaderSize:], body)
	return b
}

// Decode parses a packet; the body aliases b.
func Decode(b []byte) (Header, []byte, error) {
	if len(b) < HeaderSize {
		return Header{}, nil, errShort
	}
	if binary.LittleEndian.Uint16(b[0:]) != Magic || b[2] != Version {
		return Header{}, nil, errors.New("bad magic or version")
	}
	h := Header{Type: b[3], From: b[4], To: b[5], Flags: binary.LittleEndian.Uint16(b[6:]), Seq: binary.LittleEndian.Uint32(b[8:])}
	return h, b[HeaderSize:], nil
}
