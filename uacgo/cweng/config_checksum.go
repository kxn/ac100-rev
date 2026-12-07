package cweng

import (
	"crypto/md5"
	"encoding/binary"
	"slices"
)

// V4ChecksumDatabase is a snapshot of the native V4 configuration database,
// before packet serialization. Entries retain the native big-endian packed
// layout, including padding: RFEntry84, WServConfig517 and IPEntry32.
//
// This is the checksum serializer, not a conversion from admin.Config. The
// runtime commit path must not use it until that database projection is ready.
type V4ChecksumDatabase struct {
	Role         uint32
	Capability43 bool
	Capability63 bool
	Capability65 bool
	SSIDMLO      bool
	Region       byte
	Radios       []V4ChecksumRadio
	Rates        [72]byte
	Services     []V4ChecksumService
	Bindings     []V4ChecksumBinding
	IPs          [32][32]byte
}

type V4ChecksumRadio struct {
	Number    uint8
	Used      bool
	SupportAC bool
	Entry     [84]byte
}

type V4ChecksumService struct {
	Used  bool
	Entry [517]byte
}

type V4ChecksumBinding struct {
	Radio   uint8
	Slot    uint8
	Service int
	VLAN    uint16
}

// Checksum matches the retained native checksum callbacks on a valid database
// snapshot. Lookup/allocator failures and callback retry orchestration belong
// to the database adapter; they cannot be represented as a valid snapshot.
func (d V4ChecksumDatabase) Checksum() [16]byte {
	h := md5.New()
	for _, b := range d.checksumContributions() {
		_, _ = h.Write(b)
	}
	var sum [16]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

func (d V4ChecksumDatabase) checksumContributions() [][]byte {
	var out [][]byte
	add := func(b []byte) { out = append(out, slices.Clone(b)) }
	radios := slices.Clone(d.Radios)
	slices.SortStableFunc(radios, func(a, b V4ChecksumRadio) int { return int(a.Number) - int(b.Number) })
	enabled := map[uint8]bool{}
	count := 0
	for _, r := range radios {
		if !r.Used || binary.BigEndian.Uint32(r.Entry[:4]) == ^uint32(0) || r.Entry[72] == 0 {
			continue
		}
		enabled[r.Number] = true
		// Native RF iteration collects at most eight enabled records.
		if count == 8 {
			continue
		}
		count++
		add(r.Entry[8:58])
		add(d.Rates[:48])
		if r.Entry[8] == 1 && r.SupportAC {
			add(d.Rates[48:60])
		}
	}
	// The WLAN callback alone excludes the wrapped subdevice role5. RF
	// contributions above still participate, even on that role.
	if d.Role == 5 {
		return out
	}
	bindings := slices.Clone(d.Bindings)
	slices.SortStableFunc(bindings, func(a, b V4ChecksumBinding) int {
		if a.Radio != b.Radio {
			return int(a.Radio) - int(b.Radio)
		}
		return int(a.Slot) - int(b.Slot)
	})
	for _, b := range bindings {
		if !enabled[b.Radio] || b.Service < 0 || b.Service >= len(d.Services) {
			continue
		}
		s := d.Services[b.Service]
		on := binary.BigEndian.Uint32(s.Entry[0x11b:0x11f]) != 0
		if !d.Capability63 && (!s.Used || !on) {
			continue
		}
		if d.Capability63 {
			add(s.Entry[0x11b:0x11f])
		}
		if d.SSIDMLO {
			add(s.Entry[0x128:0x12c])
		}
		// wserv_db_for_each_entry_bind_ap copies the service, then replaces
		// its VLAN with the radio-local binding before the checksum callback.
		binary.BigEndian.PutUint16(s.Entry[0x1f8:0x1fa], b.VLAN)
		size := 0xce
		if d.Capability43 {
			size = 0xd9
		}
		add(s.Entry[0x12c : 0x12c+size])
		var ordinal [4]byte
		binary.BigEndian.PutUint32(ordinal[:], uint32(b.Radio)-1)
		add(ordinal[:])
		add([]byte{b.Slot})
	}
	if d.Capability43 {
		for _, ip := range d.IPs {
			if ip[0] != 0 {
				add(ip[4:32])
			}
		}
	}
	if d.Capability65 {
		add([]byte{d.Region})
	}
	return out
}
