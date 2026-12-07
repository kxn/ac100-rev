package admin

import (
	"fmt"
	"strings"
	"uacgo/cweng"
)

// apmngr_db_entry_cfg_set@53abd0 preserves the entry's stored name when
// the input already equals its base. Otherwise it appends the peer's last
// three bytes and flips the last byte for the edited half. It does not
// derive suffixes from MAC order or rewrite any peer configuration fields.
func hdapConfigNames(own, peer, base string) (string, string, error) {
	if len(own) >= 3 && base == own[:len(own)-3] {
		return own, peer, nil
	}
	if len(peer) < 3 {
		return "", "", fmt.Errorf("关联 HDAP 名称缺少三字节后缀")
	}
	other := base + peer[len(peer)-3:]
	if !validLabel(other, 153) {
		return "", "", fmt.Errorf("HDAP 名称加后缀后最多 153 字节")
	}
	name := []byte(other)
	if name[len(name)-1] == '1' {
		name[len(name)-1] = '2'
	} else {
		name[len(name)-1] = '1'
	}
	return string(name), other, nil
}

func configuredAPName(cfg Config, ap cweng.APStatus) string {
	for _, p := range cfg.APProfiles {
		if p.AP == ap.ID && p.Name != "" {
			return p.Name
		}
	}
	return ap.Name
}

// m.mu held. Go editors submit the displayed name, while native UAC's
// setter receives the base from Lua. Accept the same displayed suffix and
// strip it once; a direction suffix cannot be changed by a rename.
func (m *Manager) hdapRenameBaseLocked(cfg Config, id, requested string) (string, error) {
	ap, paired := m.known[id]
	if !paired || ap.HDAPPeerID == nil {
		return requested, nil
	}
	current := configuredAPName(cfg, ap)
	for _, suffix := range []string{"_01", "_02"} {
		if strings.HasSuffix(requested, suffix) {
			if !strings.HasSuffix(current, suffix) {
				return "", fmt.Errorf("HDAP 改名不能改变设备后缀")
			}
			return strings.TrimSuffix(requested, suffix), nil
		}
	}
	return requested, nil
}

func (m *Manager) validAPRenameLocked(cfg Config, id, requested string) bool {
	if ap, ok := m.known[id]; ok && ap.HDAPPeerID != nil && requested == configuredAPName(cfg, ap) {
		return validStoredAPName(requested)
	}
	base, err := m.hdapRenameBaseLocked(cfg, id, requested)
	return err == nil && validAPName(base)
}

func (m *Manager) setAPNameLocked(cfg *Config, id, requested string) error {
	base, err := m.hdapRenameBaseLocked(*cfg, id, requested)
	if err != nil {
		return err
	}
	return m.setAPBaseNameLocked(cfg, id, base)
}

func (m *Manager) setAPBaseNameLocked(cfg *Config, id, base string) error {
	ap, exists := m.known[id]
	if !exists || ap.HDAPPeerID == nil {
		setAPName(cfg, id, base)
		return nil
	}
	var peer cweng.APStatus
	for _, candidate := range m.known {
		if candidate.EntryID == *ap.HDAPPeerID && candidate.ID != id {
			peer = candidate
			break
		}
	}
	if peer.ID == "" {
		return fmt.Errorf("HDAP 关联身份不存在，无法同步名称")
	}
	name, other, err := hdapConfigNames(configuredAPName(*cfg, ap), configuredAPName(*cfg, peer), base)
	if err != nil {
		return err
	}
	setAPName(cfg, id, name)
	setAPName(cfg, peer.ID, other)
	return nil
}
