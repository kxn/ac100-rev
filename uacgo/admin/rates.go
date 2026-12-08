package admin

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

type LegacyRateSet struct {
	Basic     []float64 `json:"basic_mbps"`
	Supported []float64 `json:"supported_mbps"`
	Multicast float64   `json:"multicast_mbps"`
}
type MCSRateSet struct {
	Basic     int `json:"basic"`
	Supported int `json:"supported"`
	Multicast int `json:"multicast"`
}
type RatePolicy struct {
	packetMulticast *[2]byte      // rdmngr g_multi_rate cache; not the native rate DB/checksum
	Enabled         bool          `json:"enabled"`
	APs             []string      `json:"aps"`
	Groups          []string      `json:"groups"`
	A               LegacyRateSet `json:"11a"`
	B               LegacyRateSet `json:"11b"`
	G               LegacyRateSet `json:"11g"`
	N               MCSRateSet    `json:"11n"`
	AC              MCSRateSet    `json:"11ac"`
	AX              MCSRateSet    `json:"11ax"`
}

func defaultRatePolicy() RatePolicy {
	return RatePolicy{Enabled: true, A: LegacyRateSet{[]float64{6, 12, 24}, []float64{9, 18, 36, 48, 54}, -1}, B: LegacyRateSet{[]float64{1, 2}, []float64{5.5, 11}, -1}, G: LegacyRateSet{[]float64{1, 2, 5.5, 11}, []float64{6, 9, 12, 18, 24, 36, 48, 54}, -1}, N: MCSRateSet{-1, 23, -1}, AC: MCSRateSet{-1, 11, -1}, AX: MCSRateSet{-1, 23, -1}}
}

// Both packet creation and checksum projection read the same selected DB
// policy. The AP/group scope is a standalone extension around that native DB.
func effectiveRatePolicy(cfg Config, ap cweng.APStatus) RatePolicy {
	p := defaultRatePolicy()
	if cfg.Rates != nil && cfg.Rates.Enabled && serviceTargets(Service{APs: cfg.Rates.APs, Groups: cfg.Rates.Groups}, ap.ID, cfg) {
		p = *cfg.Rates
	}
	if x, err := multicastGlobalOptions(cfg); err == nil {
		p.packetMulticast = &[2]byte{byte(x.Rate2G), byte(x.Rate5G)}
	}
	return p
}

// transfer_rate_db_to_rate_md5@55cb78 projects the native rate database into
// 18 big-endian words. The native rate position table is 6d1670; it differs
// from the ordering of the per-family packet arrays.
func nativeRateChecksum(p RatePolicy) [72]byte {
	var b [72]byte
	put := func(at, value int) { binary.BigEndian.PutUint32(b[at:at+4], uint32(int32(value))) }
	positions := []float64{1, 2, 5.5, 6, 9, 11, 12, 18, 24, 36, 48, 54}
	for i, family := range []LegacyRateSet{p.A, p.B, p.G} {
		for j, values := range [][]float64{family.Basic, family.Supported} {
			var bitmap uint32
			for _, rate := range values {
				for k, allowed := range positions {
					if rate == allowed {
						bitmap |= 1 << k
					}
				}
			}
			binary.BigEndian.PutUint32(b[i*12+j*4:], bitmap)
		}
		multicast := -1
		if family.Multicast >= 0 {
			multicast = int(family.Multicast * 2)
		}
		put(i*12+8, multicast)
	}
	for i, family := range []MCSRateSet{p.N, p.AC, p.AX} {
		for j, v := range []int{family.Basic, family.Supported, family.Multicast} {
			put(36+i*12+j*4, v)
		}
	}
	return b
}

func validateRates(p RatePolicy) error {
	for _, row := range []struct {
		r       LegacyRateSet
		allowed []float64
		limit   int
	}{{p.A, []float64{6, 9, 12, 18, 24, 36, 48, 54}, 8}, {p.B, []float64{1, 2, 5.5, 11}, 4}, {p.G, []float64{1, 2, 5.5, 6, 9, 11, 12, 18, 24, 36, 48, 54}, 12}} {
		allowed := map[float64]bool{}
		for _, v := range row.allowed {
			allowed[v] = true
		}
		seen := map[float64]bool{}
		if len(row.r.Basic) > row.limit || len(row.r.Supported) > row.limit {
			return fmt.Errorf("速率表容量超限")
		}
		for _, list := range [][]float64{row.r.Basic, row.r.Supported} {
			for _, v := range list {
				if !allowed[v] || seen[v] {
					return fmt.Errorf("基础/支持速率无效或重复")
				}
				seen[v] = true
			}
		}
		if row.r.Multicast != -1 && !allowed[row.r.Multicast] {
			return fmt.Errorf("组播速率无效")
		}
	}
	for _, row := range []struct {
		r   MCSRateSet
		max int
	}{{p.N, 31}, {p.AC, 11}, {p.AX, 23}} {
		for _, v := range []int{row.r.Basic, row.r.Supported, row.r.Multicast} {
			if v < -1 || v > row.max {
				return fmt.Errorf("MCS/NSS 速率索引无效")
			}
		}
	}
	return nil
}
func legacyRateValue(p RatePolicy, radio uint8) []byte {
	b := make([]byte, 55)
	b[0] = radio
	fill := func(start int, v []float64) {
		for i, r := range v {
			b[start+i] = byte(r * 2)
		}
	}
	fill(1, p.A.Basic)
	fill(9, p.A.Supported)
	fill(18, p.B.Basic)
	fill(22, p.B.Supported)
	fill(27, p.G.Basic)
	fill(39, p.G.Supported)
	for _, row := range []struct {
		offset int
		value  float64
	}{{17, p.A.Multicast}, {26, p.B.Multicast}, {51, p.G.Multicast}} {
		if row.value >= 0 {
			b[row.offset] = byte(row.value * 2)
		}
	}
	b[52], b[53], b[54] = byte(p.N.Basic), byte(p.N.Supported), byte(p.N.Multicast)
	return b
}

// rdmngr_packet_create@614988 reads g_multi_rate only when capability43 is
// present. This changes the packet, not rate_cfg or its MD5 contribution.
// The native code removes a supported entry only when it appends a new
// mandatory entry. Preserve that order, including writes at the array edge.
func legacyRadioRateValue(p RatePolicy, ap cweng.APStatus, radio uint8) []byte {
	b := legacyRateValue(p, radio)
	if !ap.HasCapability(43) || p.packetMulticast == nil {
		return b
	}
	for _, row := range []struct {
		basic, supported, capacity, multicast, count int
		rate                                         byte
	}{
		{1, 9, 8, 17, len(p.A.Basic), p.packetMulticast[1]},
		{18, 22, 4, 26, len(p.B.Basic), p.packetMulticast[0]},
		{27, 39, 12, 51, len(p.G.Basic), p.packetMulticast[0]},
	} {
		rate := (row.rate & 0x7f) << 1
		b[row.multicast] = rate
		found := false
		for i := 0; i < row.count; i++ {
			if b[row.basic+i] == rate {
				found = true
				break
			}
		}
		if found {
			continue
		}
		b[row.basic+row.count] = rate
		for i := 0; i < row.capacity; i++ {
			if b[row.supported+i] != rate {
				continue
			}
			copy(b[row.supported+i:row.supported+row.capacity-1], b[row.supported+i+1:row.supported+row.capacity])
			b[row.supported+row.capacity-1] = 0
			break
		}
	}
	return b
}
func mcsRateValue(r MCSRateSet, radio uint8) []byte {
	basic := r.Basic
	if basic < 0 {
		basic = 0
	}
	return []byte{radio, byte(basic), byte(r.Supported), byte(r.Multicast)}
}

// Both a full radio update and an edited rate policy use the original
// rdmngr_wtp_pkt_send predicates: AC on 5GHz with AC support; AX on main70.
func radioRateElements(p RatePolicy, ap cweng.APStatus, c cweng.RadioCapability) []capwap.Element {
	out := []capwap.Element{privateSetting(0xa, legacyRadioRateValue(p, ap, c.RadioID))}
	if c.Band == "5 GHz" && c.SupportAC {
		out = append(out, privateSetting(0x2b, mcsRateValue(p.AC, c.RadioID)))
	}
	if ap.HasCapability(70) {
		out = append(out, privateSetting(0xa0, mcsRateValue(p.AX, c.RadioID)))
	}
	return out
}
func rateElements(p RatePolicy, ap cweng.APStatus) []capwap.Element {
	var out []capwap.Element
	for _, c := range ap.Capabilities {
		out = append(out, radioRateElements(p, ap, c)...)
	}
	return out
}
func (m *Manager) applyRates(ctx context.Context, ap cweng.APStatus, cfg Config) {
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return
	}
	configured := cfg.Rates != nil && serviceTargets(Service{APs: cfg.Rates.APs, Groups: cfg.Rates.Groups}, ap.ID, cfg)
	if !configured && !m.policyOwned(ap.ID, "rates") {
		return
	}
	p := effectiveRatePolicy(cfg, ap)
	key := ap.ID + "/rates"
	version := configurationKey(p, ap.ConnectedAt)
	m.mu.Lock()
	st := m.status[key]
	done := m.applied[key] == version && (m.masterRateCurrentLocked(ap, version) || st.State != "failed" || time.Since(st.At) < 30*time.Second)
	m.mu.Unlock()
	if done {
		return
	}
	err := validateRates(p)
	if err == nil && len(ap.Capabilities) == 0 {
		err = fmt.Errorf("AP 尚未上报射频能力")
	}
	if err == nil {
		err = m.touchPolicy(ap.ID, "rates")
	}
	if err == nil {
		if !m.dirtyConfiguration(ap, generation) {
			return
		}
		for _, el := range rateElements(p, ap) {
			if _, err = m.requestMasterPolicy(ctx, ap, []capwap.Element{el}); err != nil {
				break
			}
		}
	}
	st = ApplyStatus{AP: ap.ID, Service: "rates", State: "acknowledged", At: time.Now()}
	if err != nil {
		st.State = "failed"
		st.Error = err.Error()
	}
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return
	}
	m.applied[key] = version
	m.status[key] = st
	m.mu.Unlock()
}
func (m *Manager) rateRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/rates", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		p := m.config.Rates
		if p == nil {
			v := defaultRatePolicy()
			v.Enabled = false
			p = &v
		}
		jsonReply(w, 200, p)
	})
	mux.HandleFunc("POST /api/rates", func(w http.ResponseWriter, r *http.Request) {
		var p RatePolicy
		if err := decodeManagement(w, r, &p); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if err := validateRates(p); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		next := m.config
		next.Rates = &p
		if err := m.saveManagement(next); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		jsonReply(w, 202, map[string]string{"status": "saved"})
	})
}
