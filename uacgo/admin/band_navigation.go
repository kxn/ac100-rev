package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// BandNavigation is the original AC's global 5 GHz preference policy, distinct
// from radio RSSI-orientation 0x4c and from multi-AP roaming.
type BandNavigation struct {
	Enabled     bool `json:"enabled"`
	Threshold5G int  `json:"threshold_5g"`
	Difference  int  `json:"difference"`
	MaxFailures int  `json:"max_failures"`
}

func (b BandNavigation) validate() error {
	if b.Threshold5G < 2 || b.Threshold5G > 40 || b.Difference < 1 || b.Difference > 8 || b.MaxFailures < 0 || b.MaxFailures > 100 {
		return fmt.Errorf("5 GHz 客户端门限为 2–40，差值为 1–8，最大失败次数为 0–100")
	}
	return nil
}
func (b BandNavigation) element() capwap.Element {
	return capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x3a, []capwap.PrivElementValue{{Type: 0x3a, Value: []byte{boolean(b.Enabled), byte(b.Threshold5G), byte(b.Difference), byte(b.MaxFailures)}}})}
}
func (m *Manager) readBandNavigation(ctx context.Context, id string) (json.RawMessage, error) {
	return m.engine.RequestJSON(ctx, id, json.RawMessage(`{"method":"get","apmng_band_navigation":{"name":"settings"}}`))
}
func bandModel(b json.RawMessage) (map[string]string, error) {
	var v struct {
		Error  *int `json:"error_code"`
		Module struct {
			Settings map[string]json.RawMessage `json:"settings"`
		} `json:"apmng_band_navigation"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	if v.Error == nil {
		return nil, fmt.Errorf("AP 频段引导回复缺少 error_code")
	}
	if *v.Error != 0 {
		return nil, modelError{*v.Error}
	}
	if _, ok := v.Module.Settings["enable"]; !ok {
		return nil, errNativeModelUnavailable
	}
	out := make(map[string]string, len(v.Module.Settings))
	for key := range v.Module.Settings {
		out[key] = nativeString(v.Module.Settings, key)
	}
	if out["enable"] != "on" && out["enable"] != "off" {
		return nil, fmt.Errorf("AP 频段引导回复缺少有效 enable")
	}
	return out, nil
}
func (m *Manager) applyBandNavigation(ctx context.Context, ap cweng.APStatus, b *BandNavigation) {
	if b == nil || !ap.HasCapability(3) {
		return
	}
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return
	}
	key := ap.ID + "/band-navigation"
	version := configurationKey(b, ap.ConnectedAt)
	m.mu.Lock()
	done := m.applied[key] == version && (m.status[key].State != "failed" || time.Since(m.status[key].At) < 30*time.Second)
	m.mu.Unlock()
	if done {
		return
	}
	c, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	enabled := b.Enabled
	state := ApplyStatus{AP: ap.ID, Service: "band-navigation", State: "acknowledged", At: time.Now(), EffectiveEnabled: &enabled}
	// band_navigation_wtp_packt_send: capability3 selects private3a.
	// A TDCP model probe/write is not part of this production path.
	_, err := m.requestMasterPolicy(c, ap, []capwap.Element{b.element()})
	if err != nil {
		state.State = "failed"
		state.Error = err.Error()
	}
	state.At = time.Now()
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return
	}
	m.status[key] = state
	m.applied[key] = version
	m.mu.Unlock()
}
func (m *Manager) bandNavigationHTTP(w http.ResponseWriter, r *http.Request) {
	var b BandNavigation
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&b); err != nil {
		jsonReply(w, 400, map[string]string{"error": "请求格式无效"})
		return
	}
	if err := b.validate(); err != nil {
		jsonReply(w, 400, map[string]string{"error": err.Error()})
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.config
	next.Version++
	next.BandNavigation = &b
	if err := m.persistConfigLocked(next, managementUser); err != nil {
		jsonReply(w, 500, map[string]string{"error": err.Error()})
		return
	}
	jsonReply(w, 202, map[string]string{"status": "saved"})
}
