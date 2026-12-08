package admin

import (
	"encoding/binary"
	"fmt"
	"reflect"
	"slices"
	"uacgo/cweng"
)

const nativeRFAllKnown = uint64(1)<<50 - 1

// NativeRFState retains the native checksum's RFEntry[8:58], including the
// error ratio and padding. Known describes each byte's
// provenance; a pre-existing Go bool profile cannot invent missing bytes.
type NativeRFState struct {
	Raw   [50]byte `json:"raw"`
	Known uint64   `json:"known"`
}

func retainedRSSIRadio(cfg Config, ap string, previous RadioSetting) RadioSetting {
	for _, r := range inheritedRadioSettings(cfg, ap) {
		if r.Radio == previous.Radio && r.Advanced != nil && previous.Advanced != nil {
			a := *previous.Advanced
			a.RSSIRestrict, a.RSSIThreshold = r.Advanced.RSSIRestrict, r.Advanced.RSSIThreshold
			a.RSSIKick, a.RSSIKickThreshold = r.Advanced.RSSIKick, r.Advanced.RSSIKickThreshold
			previous.Advanced = &a
			break
		}
	}
	return previous
}

func (s *NativeRFState) put(at int, value byte) {
	i := at - 8
	s.Raw[i] = value
	s.Known |= uint64(1) << i
}

func (s *NativeRFState) put16(at int, value int) {
	s.put(at, byte(uint16(value)>>8))
	s.put(at+1, byte(value))
}

func (s NativeRFState) has(at, size int) bool {
	mask := (uint64(1)<<size - 1) << (at - 8)
	return s.Known&mask == mask
}

func retainedNativeRFChannel(r RadioSetting) (int, bool) {
	if r.Channel != nil && *r.Channel != 0 {
		return *r.Channel, true
	}
	if r.NativeRF != nil && r.NativeRF.has(12, 2) {
		channel := int(int16(binary.BigEndian.Uint16(r.NativeRF.Raw[4:6])))
		if r.Channel == nil || channel == 0 || channel == -1 {
			return channel, true
		}
	}
	return 0, false
}

func nativeRFChannel(r RadioSetting) int {
	if channel, known := retainedNativeRFChannel(r); known {
		return channel
	}
	return -1
}

func retainedNativeRFChannelPointer(r RadioSetting) *int {
	if channel, known := retainedNativeRFChannel(r); known {
		return &channel
	}
	return nil
}

func setNativeRFChannel(r *RadioSetting, channel int) {
	s := NativeRFState{}
	if r.NativeRF != nil {
		s = *r.NativeRF
	}
	s.put16(12, channel)
	r.NativeRF = &s
}

func copyNativeRFChannel(target *RadioSetting, source RadioSetting) {
	if channel, known := retainedNativeRFChannel(source); known {
		setNativeRFChannel(target, channel)
	} else if target.NativeRF != nil {
		s := *target.NativeRF
		s.Known &^= uint64(3) << 4
		target.NativeRF = &s
	}
}

// This consumes the retained, unfiltered RF database profile, not the
// capability-filtered wire view. Unsupported stored preferences participate
// in native MD5 too. Unknown source bytes remain unknown until a proven write.
func projectNativeRFState(r RadioSetting) (NativeRFState, error) {
	var s NativeRFState
	if r.NativeRF != nil {
		s = *r.NativeRF
	}
	if r.Frequency != nil {
		s.put(8, byte(*r.Frequency))
	}
	if r.Channel != nil {
		if channel, known := retainedNativeRFChannel(r); known {
			s.put16(12, channel)
		} else {
			// Public auto0 alone cannot identify the original DB value.
			s.Known &^= uint64(3) << 4
		}
	}
	if r.PowerLevel != nil {
		s.put(25, byte(*r.PowerLevel))
	} else if r.Power != nil {
		return s, fmt.Errorf("native RF projection needs a retained power level, not absolute dBm")
	}
	if a := r.Advanced; a != nil {
		s.put(9, byte(a.Mode))
		s.put(10, byte(a.Bandwidth))
		s.put16(26, a.MaxClients)
		s.put(28, byte(a.Antenna))
		s.put16(30, a.Fragmentation)
		s.put16(32, a.Beacon)
		s.put16(34, int(boolean(a.Airtime)))
		s.put16(36, a.RTS)
		for i, value := range []byte{byte(a.DTIM), boolean(a.WMM), boolean(a.BroadcastProbe), byte(a.ManagementRate), boolean(a.ShortGI), boolean(a.RSSIRestrict), byte(a.RSSIThreshold), boolean(a.RSSIKick), byte(a.RSSIKickThreshold)} {
			s.put(38+i, value)
		}
		if d := a.DCS; d != nil {
			s.put(14, byte(d.Mode))
			s.put16(16, d.Interval)
			s.put16(18, d.Occupancy)
			s.put16(22, d.Tolerance)
			s.put(24, boolean(d.Online))
		}
		if x := a.Reject; x != nil {
			s.put(47, byte(x.Threshold))
			s.put(48, boolean(x.Enabled))
			s.put(49, byte(x.Difference))
		}
		for i, value := range nativeRadioAXBytes(*a) {
			s.put(50+i, value)
		}
	}
	if r.Bandwidth != nil {
		s.put(10, byte(*r.Bandwidth))
	}
	return s, nil
}

func nativeRFChecksumRadio(r RadioSetting, ap cweng.APStatus, c cweng.RadioCapability) (cweng.V4ChecksumRadio, error) {
	var out cweng.V4ChecksumRadio
	s, err := projectNativeRFState(r)
	if err != nil {
		return out, err
	}
	if s.Known != nativeRFAllKnown {
		return out, fmt.Errorf("radio %d lacks native RF source bytes (known %013x)", r.Radio, s.Known)
	}
	if r.Enabled == nil || r.Radio == 0 || r.Radio > 8 {
		return out, fmt.Errorf("radio %d lacks a valid native RF identity/enable state", r.Radio)
	}
	out.Number, out.Used, out.SupportAC = r.Radio, true, c.SupportAC
	rdid := uint32(ap.EntryID)<<4 | uint32(r.Radio)
	binary.BigEndian.PutUint32(out.Entry[:4], rdid)
	binary.BigEndian.PutUint32(out.Entry[4:8], rdid)
	copy(out.Entry[8:58], s.Raw[:])
	out.Entry[72] = boolean(*r.Enabled)
	return out, nil
}

func vendorRFState(r RadioSetting, sourceChannel int) (*NativeRFState, error) {
	// The original SQLite callback memset's its local record before parsing;
	// padding and ignored columns therefore have a proven zero baseline.
	s := NativeRFState{Known: nativeRFAllKnown}
	s.put16(12, sourceChannel)
	r.NativeRF = &s
	next, err := projectNativeRFState(r)
	return &next, err
}

// init_comPara leaves RSSI bytes and padding alone, but resets the DCS
// settings and error ratio. Keep missing history unknown, not fabricated0.
func modelResetRFState(previous RadioSetting, next *RadioSetting) {
	s := NativeRFState{}
	if previous.NativeRF != nil {
		s = *previous.NativeRF
	}
	if old := previous.Advanced; old != nil {
		values := []byte{boolean(old.RSSIRestrict), byte(old.RSSIThreshold), boolean(old.RSSIKick), byte(old.RSSIKickThreshold)}
		for i, value := range values {
			s.put(43+i, value)
		}
	}
	a := next.Advanced
	if s.has(43, 4) {
		a.RSSIRestrict, a.RSSIThreshold = s.Raw[35] == 1, int(int8(s.Raw[36]))
		a.RSSIKick, a.RSSIKickThreshold = s.Raw[37] == 1, int(int8(s.Raw[38]))
	}
	s.put16(12, -1)
	s.put(14, 0)
	s.put16(16, 8)
	s.put16(18, 50)
	s.put16(20, 0)
	s.put16(22, 20)
	s.put(24, 0)
	s.put(47, byte(196))
	s.put(48, 1)
	s.put(49, 6)
	next.NativeRF = &s
	if value, err := projectNativeRFState(*next); err == nil {
		next.NativeRF = &value
	}
}

// Fresh rdmngr_db_ap_connect rows are memset before init_comPara. This is
// different from a model reset, which preserves the previous record's bytes.
func newNativeRadio(ap cweng.APStatus, c cweng.RadioCapability, enabled bool) RadioSetting {
	return modelResetRadio(ap, c, enabled, RadioSetting{NativeRF: &NativeRFState{Known: nativeRFAllKnown}})
}

// Original SQL reload clears the local RF record, ignores chErrFrameRatio
// and rf_chnl_reselect, then parses persisted fields. Only those proven bytes
// get a zero baseline; old Go auto-channel/power provenance stays unknown.
func restoreNativeRFConfig(cfg *Config) bool {
	changed := false
	radios := func(rows []RadioSetting) []RadioSetting {
		rows = slices.Clone(rows)
		for i, old := range rows {
			if old.NativeRF == nil && old.Advanced == nil {
				continue // A scalar inheritance draft is not a stored native RF row.
			}
			r := cloneRadio(old)
			s := NativeRFState{}
			if old.NativeRF != nil {
				s = *old.NativeRF
			}
			for _, at := range []int{11, 15, 20, 21, 29} {
				s.put(at, 0)
			}
			r.NativeRF = &s
			if r.Advanced != nil && r.Advanced.DCS != nil {
				r.Advanced.DCS.Reselect = false
			}
			// Keep retained fields consistent with parsed/normalized values,
			// notably AX raw2 -> SQL "on" ->1. An absolute-power-only legacy
			// draft remains unresolved rather than failing configuration load.
			if projected, err := projectNativeRFState(r); err == nil {
				r.NativeRF = &projected
			}
			changed = changed || !reflect.DeepEqual(old, r)
			rows[i] = r
		}
		return rows
	}
	cfg.Radios = radios(cfg.Radios)
	cfg.APDefaults.Radios = radios(cfg.APDefaults.Radios)
	cfg.APProfiles = slices.Clone(cfg.APProfiles)
	for i := range cfg.APProfiles {
		cfg.APProfiles[i].Options.Radios = radios(cfg.APProfiles[i].Options.Radios)
	}
	cfg.Templates = slices.Clone(cfg.Templates)
	for i := range cfg.Templates {
		cfg.Templates[i].Options.Radios = radios(cfg.Templates[i].Options.Radios)
	}
	cfg.Groups = slices.Clone(cfg.Groups)
	for i := range cfg.Groups {
		cfg.Groups[i].Options.Radios = radios(cfg.Groups[i].Options.Radios)
	}
	return changed
}
