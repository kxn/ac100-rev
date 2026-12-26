package capwap

import (
	"encoding/binary"
	"errors"
)

// PrivVapInfoList is private element 0x8c ("private vap info list"). The
// original Join listener uses entries whose Flags contain 0x40 to reverse
// lookup the wireless parent AP by the reported MAC.
type PrivVapInfoList []PrivVapInfoEntry

// PrivVapInfoEntry follows cw_priv_vap_info_list_parse: MAC(6), two u8
// identifiers, u16 field, u32 flags, u16 detail flag, then an optional
// detail node (u16 kind, u16 length, raw bytes).
type PrivVapInfoEntry struct {
	MAC       [6]byte
	RadioID   uint8
	WLANID    uint8
	Field     uint16
	Flags     uint32
	DetailTag uint16
	DetailID  uint16
	Detail    []byte
}

func (l PrivVapInfoList) AssembleValue() []byte {
	if len(l) > 255 {
		l = l[:255]
	}
	b := make([]byte, 0, 1+len(l)*32)
	b = append(b, byte(len(l)))
	for _, e := range l {
		b = append(b, e.MAC[:]...)
		b = append(b, e.RadioID, e.WLANID)
		b = binary.BigEndian.AppendUint16(b, e.Field)
		b = binary.BigEndian.AppendUint32(b, e.Flags)
		tag := e.DetailTag
		if tag == 0 && (len(e.Detail) > 0 || e.DetailID != 0) {
			tag = 1
		}
		b = binary.BigEndian.AppendUint16(b, tag)
		if tag != 0 {
			b = binary.BigEndian.AppendUint16(b, e.DetailID)
			b = binary.BigEndian.AppendUint16(b, uint16(len(e.Detail)))
			b = append(b, e.Detail...)
		}
	}
	return b
}

// ParsePrivVapInfoList decodes private element 0x8c, retaining the optional
// detail blob so callers can consume the same wire shape the AP sent.
func ParsePrivVapInfoList(v []byte) (PrivVapInfoList, error) {
	if len(v) < 1 {
		return nil, errors.New("short private vap info list")
	}
	count := int(v[0])
	v = v[1:]
	out := make(PrivVapInfoList, 0, count)
	for i := 0; i < count; i++ {
		if len(v) < 16 {
			return nil, errors.New("short private vap info entry")
		}
		var e PrivVapInfoEntry
		copy(e.MAC[:], v[:6])
		e.RadioID, e.WLANID = v[6], v[7]
		e.Field = binary.BigEndian.Uint16(v[8:10])
		e.Flags = binary.BigEndian.Uint32(v[10:14])
		e.DetailTag = binary.BigEndian.Uint16(v[14:16])
		v = v[16:]
		if e.DetailTag != 0 {
			if len(v) < 4 {
				return nil, errors.New("short private vap info detail")
			}
			e.DetailID = binary.BigEndian.Uint16(v[:2])
			n := int(binary.BigEndian.Uint16(v[2:4]))
			v = v[4:]
			if n > len(v) {
				return nil, errors.New("truncated private vap info detail")
			}
			e.Detail = append([]byte(nil), v[:n]...)
			v = v[n:]
		}
		out = append(out, e)
	}
	return out, nil
}
