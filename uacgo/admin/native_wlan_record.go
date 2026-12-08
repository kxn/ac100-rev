package admin

import (
	"encoding/binary"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"uacgo/cweng"
)

// NativeWLANState retains the checksum's217-byte service core. The PSK bytes
// are removed before storage and reconstructed from Service.Passphrase. Known
// tracks source bytes, including padding which cannot be inferred from bools.
type NativeWLANState struct {
	Core     [217]byte `json:"core"`
	Known    [28]byte  `json:"known"`
	MLO      uint32    `json:"mlo"`
	MLOKnown bool      `json:"mlo_known"`

	RestoredMulticast bool `json:"restored_multicast,omitempty"`
}

func (s *NativeWLANState) put(at int, value byte) {
	i := at - 300
	s.Core[i] = value
	s.Known[i/8] |= 1 << (i % 8)
}

func (s *NativeWLANState) put16(at int, value int) {
	s.put(at, byte(uint16(value)>>8))
	s.put(at+1, byte(value))
}

func (s *NativeWLANState) put32(at int, value int) {
	for i := range 4 {
		s.put(at+i, byte(uint32(value)>>uint(24-i*8)))
	}
}

func (s NativeWLANState) has(at, n int) bool {
	for i := at - 300; i < at-300+n; i++ {
		if s.Known[i/8]&(1<<(i%8)) == 0 {
			return false
		}
	}
	return true
}

func (s *NativeWLANState) forget(at, n int) {
	for i := at - 300; i < at-300+n; i++ {
		s.Core[i] = 0
		s.Known[i/8] &^= 1 << (i % 8)
	}
}

func (s *NativeWLANState) putString(at, n int, value string) {
	if i := strings.IndexByte(value, 0); i >= 0 {
		value = value[:i]
	}
	for i := range n {
		var b byte
		if i < len(value) {
			b = value[i]
		}
		s.put(at+i, b)
	}
}

func (s *NativeWLANState) putBool32(at int, value bool) {
	if s.has(at, 4) && value == (binary.BigEndian.Uint32(s.Core[at-300:at-296]) == 1) {
		return
	}
	s.put32(at, int(boolean(value)))
}

func (s *NativeWLANState) putBool8(at int, value bool) {
	if s.has(at, 1) && value == (s.Core[at-300] == 1) {
		return
	}
	s.put(at, boolean(value))
}

func nativeWLANSecurityType(s Service) (int, error) {
	switch s.Security {
	case "open":
		return 0, nil
	case "wpa-psk", "wpa2-psk", "wpa-wpa2-psk":
		return 1, nil
	case "wpa2-wpa3-psk":
		return 4, nil
	default:
		return 0, fmt.Errorf("unsupported native WLAN security %q", s.Security)
	}
}

// Projection is read-only: absent settings and padding keep their retained
// source/unknown state. Creating/editing a DB record is a separate operation.
func projectNativeWLANState(service Service) (NativeWLANState, error) {
	var s NativeWLANState
	if service.NativeWLAN != nil {
		s = *service.NativeWLAN
	}
	o := serviceOptions(service)
	encoding := 1
	if o.Encoding == "gbk" {
		encoding = 0
	}
	if !s.has(300, 4) || (binary.BigEndian.Uint32(s.Core[:4]) == 0) != (encoding == 0) {
		s.put32(300, encoding)
	}
	s.putString(304, 49, service.SSID)
	s.putBool32(354, o.Isolate)
	s.putBool32(358, !service.Hidden)
	security, err := nativeWLANSecurityType(service)
	if err != nil {
		return s, err
	}
	s.put32(362, security)
	if security != 0 {
		s.put32(366, o.Auth)
		s.put32(370, o.Cipher)
		s.put32(374, o.KeyUpdate)
		s.putString(378, 64, service.Passphrase)
	}
	if l := o.RateLimit; l != nil {
		s.put32(494, l.Upload/8)
		s.put32(498, l.Download/8)
		s.putBool8(502, l.Enabled)
		mode := byte(1)
		if l.Mode == "ssid" {
			mode = 0
		}
		s.put(503, mode)
	}
	if x := o.Multicast; x != nil {
		s.putBool8(506, x.GlobalSnooping)
		s.putBool8(507, x.DropUnknown)
		s.put16(508, x.Rate2G)
		s.put16(510, x.Rate5G)
		s.put16(512, x.QueryInterval)
		s.put(514, byte(x.MaxResponse))
		s.putBool8(515, x.Snooping)
		s.putBool8(516, x.Query)
	}
	if s.MLOKnown && o.MLO != (s.MLO == 1) {
		s.MLO = uint32(boolean(o.MLO))
	}
	return s, nil
}

func storedNativeWLANState(s NativeWLANState, security int) *NativeWLANState {
	if security != 0 {
		// Never retain a second copy of a credential in opaque metadata.
		s.forget(378, 64)
	}
	return &s
}

func vendorWLANState(service Service, row vendorRow) (*NativeWLANState, error) {
	s := NativeWLANState{MLO: uint32(row.n("mlo_switch")), MLOKnown: true, RestoredMulticast: true}
	for at := 300; at < 517; at++ {
		s.put(at, 0) // Original SQL callback memset's the entire517-byte entry.
	}
	s.put32(300, row.n("ssid_code_type"))
	s.put32(354, row.n("isolate"))
	s.put32(358, row.n("ssidbrd"))
	s.put(502, byte(row.n("bw_ctrl_enable")))
	s.put(507, byte(row.n("igmp_drop_unknown")))
	service.NativeWLAN = &s
	s, err := projectNativeWLANState(service)
	if err != nil {
		return nil, err
	}
	security, _ := nativeWLANSecurityType(service)
	return storedNativeWLANState(s, security), nil
}

// JCS overwrites the SSID terminator and zeroes the128-byte security union.
// For PSK it then copies80 bytes, including three uninitialized stack bytes.
// These bytes must not be guessed from a previous record or assumed zero.
func editedNativeWLANState(previous *Service, next Service) (*NativeWLANState, error) {
	var s NativeWLANState
	if previous != nil && previous.NativeWLAN != nil {
		s = *previous.NativeWLAN
	}
	if previous == nil {
		// JCS add clears its entire517-byte record before parsing. A
		// modify with missing history cannot borrow this fresh baseline.
		for at := 300; at < 517; at++ {
			s.put(at, 0)
		}
	}
	s.put(353, 0)
	for at := 366; at < 494; at++ {
		s.put(at, 0)
	}
	security, err := nativeWLANSecurityType(next)
	if err != nil {
		return nil, err
	}
	if security != 0 {
		s.forget(443, 3)
	}
	o := serviceOptions(next)
	s.MLO, s.MLOKnown = uint32(boolean(o.MLO)), true
	s.put32(300, 1)
	if o.Encoding == "gbk" {
		s.put32(300, 0)
	}
	s.put32(354, int(boolean(o.Isolate)))
	s.put32(358, int(boolean(!next.Hidden)))
	if l := o.RateLimit; l != nil {
		s.put(502, boolean(l.Enabled))
	}
	if x := o.Multicast; x != nil {
		s.put(507, boolean(x.DropUnknown))
	}
	next.NativeWLAN = &s
	s, err = projectNativeWLANState(next)
	if err != nil {
		return nil, err
	}
	s.RestoredMulticast = previous != nil && nativeWLANRestoredMulticastMatches(*previous) &&
		bytesEqualNativeMulticast(previous.NativeWLAN, &s)
	return storedNativeWLANState(s, security), nil
}

func bytesEqualNativeMulticast(a, b *NativeWLANState) bool {
	return a.has(508, 7) && b.has(508, 7) &&
		[7]byte(a.Core[208:215]) == [7]byte(b.Core[208:215])
}

// SQL accepts restored query/rate bytes even when the UI would reject that
// combination. Only the matching, retained native record permits this state.
func nativeWLANRestoredMulticastMatches(service Service) bool {
	s := service.NativeWLAN
	x := serviceOptions(service).Multicast
	if s == nil || !s.RestoredMulticast || !s.has(508, 7) || x == nil || x.RateType2G != 0 || x.RateType5G != 0 {
		return false
	}
	u16 := func(at int) int { return int(binary.BigEndian.Uint16(s.Core[at-300 : at-298])) }
	return x.Rate2G == u16(508) && x.Rate5G == u16(510) && x.QueryInterval == u16(512) && x.MaxResponse == int(s.Core[214])
}

// Go persists typed configuration rather than SQL. Rebuild the same source
// bytes that SQL restore would produce, including zero padding and byte masks.
func restoreNativeWLANConfig(cfg *Config) (bool, error) {
	changed := false
	cfg.Services = slices.Clone(cfg.Services)
	for i, old := range cfg.Services {
		service := old
		var s NativeWLANState
		if old.NativeWLAN != nil {
			s = *old.NativeWLAN
		}
		s.put(353, 0)
		for at := 366; at < 494; at++ {
			s.put(at, 0)
		}
		if !s.MLOKnown {
			s.MLO, s.MLOKnown = uint32(boolean(serviceOptions(service).MLO)), true
		}
		for _, at := range []int{508, 510, 512} {
			if s.has(at, 2) {
				s.put(at, 0) // Retain only the low byte, as the SQL callback does.
			}
		}
		o := serviceOptions(service)
		if o.Multicast != nil {
			x := *o.Multicast
			x.Rate2G, x.Rate5G, x.QueryInterval = x.Rate2G&255, x.Rate5G&255, x.QueryInterval&255
			x.MaxResponse = int(uint8(x.MaxResponse))
			o.Multicast = &x
			service.Options = &o
		}
		service.NativeWLAN = &s
		s, err := projectNativeWLANState(service)
		if err != nil {
			return false, err
		}
		s.RestoredMulticast = true
		security, _ := nativeWLANSecurityType(service)
		service.NativeWLAN = storedNativeWLANState(s, security)
		changed = changed || !reflect.DeepEqual(old, service)
		cfg.Services[i] = service
	}
	return changed, nil
}

func nativeWLANChecksumService(service Service, igmp, mlo bool) (cweng.V4ChecksumService, error) {
	var out cweng.V4ChecksumService
	s, err := projectNativeWLANState(service)
	if err != nil {
		return out, err
	}
	end := 506
	if igmp {
		end = 517
	}
	for at := 300; at < end; at++ {
		if at == 504 || at == 505 {
			continue // The serializer always replaces these with binding VLAN.
		}
		if !s.has(at, 1) {
			return out, fmt.Errorf("service %s lacks native WLAN source byte %d", service.ID, at)
		}
	}
	if mlo && !s.MLOKnown {
		return out, fmt.Errorf("service %s lacks native MLO source", service.ID)
	}
	out.Used = true
	binary.BigEndian.PutUint32(out.Entry[0x11b:0x11f], uint32(boolean(service.Enabled)))
	binary.BigEndian.PutUint32(out.Entry[0x128:0x12c], s.MLO)
	copy(out.Entry[300:], s.Core[:])
	return out, nil
}
