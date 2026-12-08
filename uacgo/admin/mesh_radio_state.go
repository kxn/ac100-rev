package admin

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"
	"uacgo/cweng"
)

// The native Mesh callback mutates a persistent child RD database row. When
// a band stops following the CAP, copyFlag0 leaves its last RF values in
// place. Keep only those fields, with a fingerprint of the independent RF
// input, so later explicit child/template RF edits still take precedence.
type MeshRadioState struct {
	Detached       bool   `json:"detached,omitempty"`
	Parent         string `json:"parent,omitempty"`
	CommonBaseline string `json:"common_baseline,omitempty"`
	Enabled        *bool  `json:"enabled,omitempty"`
	MaxClients     *int   `json:"max_clients,omitempty"`
	AP             string `json:"ap_id"`
	Radio          uint8  `json:"radio_id"`
	Baseline       string `json:"baseline"`
	ModelID        uint32 `json:"model_id,omitempty"`
	Hardware       string `json:"hardware_version,omitempty"`
	Channel        *int   `json:"channel,omitempty"`
	NativeChannel  *int   `json:"native_channel,omitempty"`
	Power          *int   `json:"power_dbm,omitempty"`
	PowerLevel     *int   `json:"power_level,omitempty"`
	Mode           int    `json:"mode"`
	Bandwidth      int    `json:"bandwidth"`
}

func meshRadioBaseline(r RadioSetting) string {
	mode, width := 0, 0
	if r.Advanced != nil {
		mode, width = r.Advanced.Mode, r.Advanced.Bandwidth
	}
	var nativeAuto *int
	if r.Channel != nil && *r.Channel == 0 {
		nativeAuto = retainedNativeRFChannelPointer(r)
	}
	raw, _ := json.Marshal(struct {
		Channel, Power, Level *int
		Mode, Width           int
		NativeAuto            *int `json:",omitempty"`
	}{r.Channel, r.Power, r.PowerLevel, mode, width, nativeAuto})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func meshCommonBaseline(r RadioSetting) string {
	clients := 0
	if r.Advanced != nil {
		clients = r.Advanced.MaxClients
	}
	return configurationKey(struct {
		RF      string
		Enabled *bool
		Clients int
	}{meshRadioBaseline(r), r.Enabled, clients}, time.Time{})[:64]
}

func meshRadioStateMatches(state MeshRadioState, r RadioSetting, ap cweng.APStatus) bool {
	if state.AP != r.AP || state.Radio != r.Radio || state.ModelID != ap.ModelID || state.Hardware != ap.HardwareVersion {
		return false
	}
	if state.CommonBaseline != "" {
		return state.CommonBaseline == meshCommonBaseline(r)
	}
	return state.Baseline == meshRadioBaseline(r)
}

func retainedMeshRadio(states []MeshRadioState, r RadioSetting, ap cweng.APStatus) RadioSetting {
	for _, state := range states {
		if !meshRadioStateMatches(state, r, ap) {
			continue
		}
		r.Channel, r.Power, r.PowerLevel = state.Channel, state.Power, state.PowerLevel
		if state.NativeChannel != nil {
			setNativeRFChannel(&r, *state.NativeChannel)
		} else if state.Channel != nil {
			// Older frozen facts have public auto0 but no native0/-1
			// provenance. A positive channel is still unambiguous.
			copyNativeRFChannel(&r, RadioSetting{Channel: state.Channel})
		}
		if state.Enabled != nil {
			r.Enabled = state.Enabled
		}
		if r.Advanced != nil {
			a := *r.Advanced
			a.Mode, a.Bandwidth = state.Mode, state.Bandwidth
			if state.MaxClients != nil {
				a.MaxClients = *state.MaxClients
			}
			r.Advanced = &a
		}
		break
	}
	return r
}

func retainMeshRadioState(old, next Config, inventory map[string]cweng.APStatus) Config {
	if meshBackhaulMode(old.Mesh) == meshBackhaulMode(next.Mesh) {
		return next
	}
	old.meshInventory, next.meshInventory = inventory, inventory
	next.MeshRadioState = append([]MeshRadioState(nil), next.MeshRadioState...)
	for _, ap := range inventory {
		if meshRadioDetached(old, ap) {
			continue
		}
		role := roamingRole(ap)
		if role != 4 && role != 5 && role != 6 && role != 8 {
			continue
		}
		before := effectiveRadioConfig(old, ap)
		oldBase, newBase := effectiveRadioConfigBase(old, ap), effectiveRadioConfigBase(next, ap)
		for _, applied := range before.Radios {
			if applied.AP != ap.ID || applied.Advanced == nil {
				continue
			}
			band := radioBand(ap, applied.Radio)
			if band != 0 && band != 1 {
				continue
			}
			var previous, current string
			for _, base := range oldBase.Radios {
				if base.AP == ap.ID && base.Radio == applied.Radio {
					previous = meshRadioBaseline(base)
				}
			}
			for _, base := range newBase.Radios {
				if base.AP == ap.ID && base.Radio == applied.Radio {
					current = meshRadioBaseline(base)
				}
			}
			// A simultaneous explicit RF edit is authoritative.
			if previous == "" || current != previous {
				continue
			}
			applied = cloneRadio(applied)
			state := MeshRadioState{AP: ap.ID, Radio: applied.Radio, Baseline: current,
				ModelID: ap.ModelID, Hardware: ap.HardwareVersion,
				Channel: applied.Channel, Power: applied.Power, PowerLevel: applied.PowerLevel,
				NativeChannel: retainedNativeRFChannelPointer(applied),
				Mode:          applied.Advanced.Mode, Bandwidth: applied.Advanced.Bandwidth}
			found := false
			for i, row := range next.MeshRadioState {
				if row.AP == ap.ID && row.Radio == applied.Radio {
					next.MeshRadioState[i], found = state, true
					break
				}
			}
			if !found {
				next.MeshRadioState = append(next.MeshRadioState, state)
			}
		}
	}
	return next
}

func validateMeshRadioState(rows []MeshRadioState) error {
	if len(rows) > 32768 {
		return fmt.Errorf("Mesh 射频状态超过容量")
	}
	seen := map[radioSlot]bool{}
	for _, row := range rows {
		slot := radioSlot{row.AP, row.Radio}
		if row.AP == "" || row.Radio == 0 || row.Radio > 31 || len(row.Baseline) != 64 || row.Mode < 0 || row.Mode > 13 || row.Bandwidth < 0 || row.Bandwidth > 6 || seen[slot] {
			return fmt.Errorf("Mesh 射频状态无效或重复")
		}
		if row.CommonBaseline != "" && len(row.CommonBaseline) != 64 || row.Detached && (row.CommonBaseline == "" || row.Enabled == nil || row.MaxClients == nil) || row.MaxClients != nil && (*row.MaxClients < 1 || *row.MaxClients > 65535) {
			return fmt.Errorf("Mesh 射频保留状态无效")
		}
		if row.Channel != nil && (*row.Channel < 0 || *row.Channel > 233) || row.Power != nil && (*row.Power < -100 || *row.Power > 100) || row.PowerLevel != nil && (*row.PowerLevel < 1 || *row.PowerLevel > 10) {
			return fmt.Errorf("Mesh 射频状态参数无效")
		}
		if row.NativeChannel != nil {
			channel := *row.NativeChannel
			if channel < -1 || channel > 233 || row.Channel == nil || channel != *row.Channel && !(channel == -1 && *row.Channel == 0) {
				return fmt.Errorf("Mesh 原生信道状态与射频状态不一致")
			}
		}
		seen[slot] = true
	}
	return nil
}
