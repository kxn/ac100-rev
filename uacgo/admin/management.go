package admin

import (
	"fmt"
	"strings"
	"uacgo/cweng"
	"unicode/utf8"
)

// Nil means inherit/leave unchanged, including false and zero overrides.
type APOptions struct {
	TelnetEnabled     *bool            `json:"telnet_enabled,omitempty"`
	RFMode            *APRFMode        `json:"rf_mode,omitempty"`
	USB               *bool            `json:"usb,omitempty"`
	Mesh              *bool            `json:"mesh,omitempty"`
	Radios            []RadioSetting   `json:"radios,omitempty"`
	EchoSeconds       *uint8           `json:"echo_seconds,omitempty"`
	EchoMisses        *uint32          `json:"echo_misses,omitempty"`
	ClientKeepAlive   *uint32          `json:"client_keep_alive,omitempty"`
	ClientIdle        *uint32          `json:"client_idle,omitempty"`
	OfflineSelfManage *bool            `json:"offline_self_manage,omitempty"`
	LED               *bool            `json:"led,omitempty"`
	NativeLEDValue    *uint32          `json:"native_led_value,omitempty"`
	LEDWiFiSync       *bool            `json:"led_wifi_sync,omitempty"`
	Bluetooth         *bool            `json:"bluetooth,omitempty"`
	LEDSchedule       *ServiceSchedule `json:"led_schedule,omitempty"`
	LEDTimer          *APLEDTimer      `json:"led_timer,omitempty"`
	RebootSchedule    *ServiceSchedule `json:"reboot_schedule,omitempty"`
	Trunk             *bool            `json:"trunk,omitempty"`
	FitFatButton      *bool            `json:"fit_fat_button,omitempty"`
	RegionCode        *uint8           `json:"region_code,omitempty"`
	Account           *APAccount       `json:"account,omitempty"`
	LegacyAccount     *APAccount       `json:"legacy_account,omitempty"`
	Ports             []APPort         `json:"ports,omitempty"`
	LAG               *APLAG           `json:"lag,omitempty"`
}
type APRFMode struct {
	Enabled bool  `json:"enabled"`
	ID      uint8 `json:"id"`
}
type APAccount struct {
	Username    string `json:"username"`
	Password    string `json:"password,omitempty"`
	HasPassword bool   `json:"has_password,omitempty"`
}
type APPort struct {
	ID      uint8   `json:"id"`
	VLAN    *uint16 `json:"vlan,omitempty"`
	Enabled *bool   `json:"enabled,omitempty"`
}
type APLAG struct {
	Enabled bool      `json:"enabled"`
	Mode    uint8     `json:"mode"`
	Ports   RadioList `json:"ports"`
}
type APProfile struct {
	AP              string    `json:"ap_id"`
	Name            string    `json:"name"`
	Location        string    `json:"location"`
	Group           string    `json:"group_id"`
	Template        string    `json:"template_id"`
	InitialTemplate string    `json:"initial_template_id,omitempty"`
	Options         APOptions `json:"options"`
}
type APGroup struct {
	ID       string           `json:"id"`
	Name     string           `json:"name"`
	Options  APOptions        `json:"options"`
	Strategy *APGroupStrategy `json:"strategy,omitempty"`
}
type APTemplate struct {
	// nil is a legacy template without a modeled WLAN DB. An explicit empty
	// list is the native empty binding row and must survive JSON round trips.
	WLANBindings []TemplateWLANBinding `json:"wlan_bindings"`
	ID           string                `json:"id"`
	Name         string                `json:"name"`
	Model        string                `json:"model"`
	Hardware     string                `json:"hardware_version"`
	// Model defaults are a separate role from manually assigned templates and
	// imported per-AP snapshots. Original template_get is keyed by model ID.
	ApplyOnJoin bool      `json:"apply_on_join,omitempty"`
	ModelID     uint32    `json:"model_id,omitempty"`
	Group       string    `json:"group_id,omitempty"`
	Options     APOptions `json:"options"`
}

type TemplateWLANBinding struct {
	Service string `json:"service_id"`
	Radio   uint8  `json:"radio_id"`
	WLAN    uint8  `json:"wlan_id"`
	VLAN    int    `json:"vlan"`
}

// Standalone startup choices for settings whose factory values lived in the
// AC's Flash configuration. They remain ordinary editable AP settings; wire
// meanings, model constraints and roaming/RRM defaults are firmware-derived.
func standaloneAPDefaults() APOptions {
	echo, miss, keep, idle, offline := uint8(20), uint32(5), uint32(30), uint32(3600), true
	led := true // apmngr_db_entry_init@53a310 sets entry+1b8 to one.
	return APOptions{EchoSeconds: &echo, EchoMisses: &miss, ClientKeepAlive: &keep, ClientIdle: &idle, OfflineSelfManage: &offline, LED: &led}
}

func mergeOptions(base, override APOptions) APOptions {
	// Only present options override; nested values are atomic replacements.
	out := base
	if override.TelnetEnabled != nil {
		out.TelnetEnabled = override.TelnetEnabled
	}
	if override.RFMode != nil {
		out.RFMode = override.RFMode
	}
	if override.USB != nil {
		out.USB = override.USB
	}
	if override.Mesh != nil {
		out.Mesh = override.Mesh
	}
	if override.EchoSeconds != nil {
		out.EchoSeconds = override.EchoSeconds
	}
	if override.EchoMisses != nil {
		out.EchoMisses = override.EchoMisses
	}
	if override.ClientKeepAlive != nil {
		out.ClientKeepAlive = override.ClientKeepAlive
	}
	if override.ClientIdle != nil {
		out.ClientIdle = override.ClientIdle
	}
	if override.OfflineSelfManage != nil {
		out.OfflineSelfManage = override.OfflineSelfManage
	}
	if override.LED != nil {
		out.LED = override.LED
		out.NativeLEDValue = nil
	}
	if override.NativeLEDValue != nil {
		out.NativeLEDValue = override.NativeLEDValue
		out.LED = nil
	}
	if override.LEDWiFiSync != nil {
		out.LEDWiFiSync = override.LEDWiFiSync
	}
	if override.Bluetooth != nil {
		out.Bluetooth = override.Bluetooth
	}
	if override.LEDSchedule != nil || override.LEDTimer != nil {
		out.LEDSchedule = override.LEDSchedule
		out.LEDTimer = override.LEDTimer
	}
	if override.RebootSchedule != nil {
		out.RebootSchedule = override.RebootSchedule
	}
	if override.Trunk != nil {
		out.Trunk = override.Trunk
	}
	if override.FitFatButton != nil {
		out.FitFatButton = override.FitFatButton
	}
	if override.RegionCode != nil {
		out.RegionCode = override.RegionCode
	}
	if override.Account != nil {
		out.Account = override.Account
	}
	if override.LegacyAccount != nil {
		out.LegacyAccount = override.LegacyAccount
	}
	if override.LAG != nil {
		out.LAG = override.LAG
	}
	if len(override.Radios) > 0 {
		out.Radios = override.Radios
	}
	if len(override.Ports) > 0 {
		out.Ports = override.Ports
	}
	return cloneOptions(out)
}
func effectiveAPOptions(cfg Config, ap cweng.APStatus) (APOptions, error) {
	o, err := desiredAPOptions(cfg, ap)
	if row, ok := cfg.APRegionDB[ap.ID]; ok && row.EntryID == ap.EntryID {
		o.RegionCode = clonePtr(&row.Region)
	}
	if row, ok := cfg.APManagementDB[ap.ID]; ok && row.EntryID == ap.EntryID {
		o = replaceAPManagementBlock(o, supportedInheritedOptions(row.Options, ap))
	}
	return o, err
}

func desiredAPOptions(cfg Config, ap cweng.APStatus) (APOptions, error) {
	defaults := mergeOptions(standaloneAPDefaults(), cfg.APDefaults)
	o := inheritedRadioOptions(supportedInheritedOptions(defaults, ap), ap)
	for _, p := range cfg.APProfiles {
		if p.AP != ap.ID {
			continue
		}
		for _, t := range cfg.Templates {
			if t.ID == p.Template {
				if t.Model != "" && t.Model != ap.Model || t.Hardware != "" && t.Hardware != ap.HardwareVersion {
					return APOptions{}, fmt.Errorf("模板 %s 与 AP 型号/硬件不兼容", t.Name)
				}
				o = mergeOptions(o, inheritedRadioOptions(supportedInheritedOptions(t.Options, ap), ap))
			}
		}
		for _, g := range cfg.Groups {
			if g.ID == p.Group {
				o = mergeOptions(o, inheritedRadioOptions(supportedInheritedOptions(g.Options, ap), ap))
			}
		}
		o = mergeOptions(o, p.Options)
	}
	return o, validateAPOptions(o)
}
func serviceTargets(s Service, ap string, cfg Config) bool {
	for _, id := range cfg.RetiredAPs {
		if id == ap {
			return false
		}
	}
	if b, ok := apServiceBinding(s, ap); ok {
		return len(b.Radios) > 0
	}
	if len(s.APs) == 0 && len(s.Groups) == 0 {
		return true
	}
	for _, id := range s.APs {
		if id == ap {
			return true
		}
	}
	for _, p := range cfg.APProfiles {
		if p.AP == ap {
			for _, g := range s.Groups {
				if g == p.Group {
					return true
				}
			}
		}
	}
	return false
}
func validLabel(s string, max int) bool {
	return utf8.ValidString(s) && len([]byte(s)) <= max && !strings.ContainsAny(s, "\x00\r\n")
}
func validateAPOptions(o APOptions) error {
	seenRadios := map[uint8]bool{}
	for _, r := range o.Radios {
		if r.Frequency != nil && (*r.Frequency < 0 || *r.Frequency > 1) {
			return fmt.Errorf("模板射频频段必须为 0（2.4 GHz）或 1（5 GHz）")
		}
		if r.AP != "" || r.Radio == 0 || r.Radio > 31 || seenRadios[r.Radio] {
			return fmt.Errorf("继承射频编号无效或重复，模板中不能指定 AP")
		}
		seenRadios[r.Radio] = true
		if r.Channel != nil && (*r.Channel < 0 || *r.Channel > 233) || r.Bandwidth != nil && (*r.Bandwidth < 0 || *r.Bandwidth > 7) || r.Power != nil && (*r.Power < 0 || *r.Power > 100) || r.PowerLevel != nil && (*r.PowerLevel < 1 || *r.PowerLevel > 10) {
			return fmt.Errorf("模板射频信道/功率无效")
		}
	}
	if o.EchoSeconds != nil && (*o.EchoSeconds < 5 || *o.EchoSeconds > 120) {
		return fmt.Errorf("AP 心跳为 5–120 秒")
	}
	if o.EchoMisses != nil && (*o.EchoMisses < 1 || *o.EchoMisses > 20) {
		return fmt.Errorf("心跳超时次数为 1–20")
	}
	if o.ClientKeepAlive != nil && (*o.ClientKeepAlive < 5 || *o.ClientKeepAlive > 65535) {
		return fmt.Errorf("客户端保活为 5–65535 秒")
	}
	if o.ClientIdle != nil && (*o.ClientIdle < 30 || *o.ClientIdle > 86400) {
		return fmt.Errorf("客户端空闲为 30–86400 秒")
	}
	if err := o.LEDSchedule.validate(); err != nil {
		return err
	}
	if err := o.LEDTimer.validate(); err != nil {
		return err
	}
	if err := o.RebootSchedule.validate(); err != nil {
		return err
	}
	if o.RebootSchedule != nil && o.RebootSchedule.Enabled && o.RebootSchedule.Action != "on" {
		return fmt.Errorf("重启计划必须在时段内执行")
	}
	if o.Account != nil && (!validLabel(o.Account.Username, 63) || o.Account.Username == "" || !validLabel(o.Account.Password, 63)) {
		return fmt.Errorf("AP 账号为 1–63 字节，密码最多 63 字节")
	}
	if o.LegacyAccount != nil && (!validLabel(o.LegacyAccount.Username, 31) || !validLabel(o.LegacyAccount.Password, 15)) {
		return fmt.Errorf("AP 旧版账号最多 31 字节，密码最多 15 字节")
	}
	seen := map[uint8]bool{}
	for _, p := range o.Ports {
		if p.ID == 0 || seen[p.ID] || p.VLAN != nil && *p.VLAN > 4094 {
			return fmt.Errorf("AP 端口或 VLAN 无效")
		}
		seen[p.ID] = true
	}
	if o.LAG != nil {
		if o.LAG.Mode > 1 || len(o.LAG.Ports) > 16 || o.LAG.Enabled && len(o.LAG.Ports) < 2 {
			return fmt.Errorf("链路聚合模式/端口无效")
		}
		seen = map[uint8]bool{}
		for _, p := range o.LAG.Ports {
			if p == 0 || seen[p] {
				return fmt.Errorf("聚合端口无效")
			}
			seen[p] = true
		}
	}
	return nil
}
func validateManagement(cfg Config) error {
	if err := validateGroupStrategies(cfg.Groups); err != nil {
		return err
	}
	if err := validateAPOptions(cfg.APDefaults); err != nil {
		return err
	}
	groups, templates, aps := map[string]bool{}, map[string]bool{}, map[string]bool{}
	groupNames, templateNames := map[string]bool{}, map[string]bool{}
	modelDefaults := map[uint32]bool{}
	for _, g := range cfg.Groups {
		if g.ID == "" || groups[g.ID] || !validLabel(g.Name, 52) || strings.TrimSpace(g.Name) == "" || groupNames[g.Name] {
			return fmt.Errorf("AP 分组编号/名称无效或重复")
		}
		groups[g.ID] = true
		groupNames[g.Name] = true
		if err := validateAPOptions(g.Options); err != nil {
			return err
		}
	}
	for _, t := range cfg.Templates {
		if t.ID == "" || templates[t.ID] || !validLabel(t.Name, 52) || strings.TrimSpace(t.Name) == "" || templateNames[t.Name] || !validLabel(t.Model, 128) || !validLabel(t.Hardware, 32) {
			return fmt.Errorf("AP 模板无效或重复")
		}
		templates[t.ID] = true
		templateNames[t.Name] = true
		if err := validateAPOptions(t.Options); err != nil {
			return err
		}
		if err := validateTemplateWLANBindings(t.WLANBindings, cfg.Services); err != nil {
			return err
		}
		if t.ApplyOnJoin {
			if t.ModelID == 0 || t.Group != "" && !groups[t.Group] {
				return fmt.Errorf("新 AP 型号模板需要型号 ID 和有效分组")
			}
			if modelDefaults[t.ModelID] {
				return fmt.Errorf("同一型号只能有一个新 AP 默认模板")
			}
			modelDefaults[t.ModelID] = true
		}
	}
	for _, p := range cfg.APProfiles {
		if p.AP == "" || aps[p.AP] || !validStoredAPName(p.Name) || !validLabel(p.Location, 200) || p.Group != "" && !groups[p.Group] || p.Template != "" && !templates[p.Template] {
			return fmt.Errorf("AP 设置引用无效或重复")
		}
		aps[p.AP] = true
		if err := validateAPOptions(p.Options); err != nil {
			return err
		}
	}
	for _, s := range cfg.Services {
		for _, p := range s.BindingRefreshPending {
			if p.Template != "" && !templates[p.Template] {
				return fmt.Errorf("无线绑定待办引用不存在的模板")
			}
		}
		for _, g := range s.Groups {
			if !groups[g] {
				return fmt.Errorf("无线服务引用不存在的 AP 分组")
			}
		}
	}
	return nil
}

func redactAPOptions(o APOptions) APOptions {
	if o.LegacyAccount != nil {
		a := *o.LegacyAccount
		a.HasPassword, a.Password = a.Password != "", ""
		o.LegacyAccount = &a
	}
	if o.Account != nil {
		a := *o.Account
		a.HasPassword = a.Password != ""
		a.Password = ""
		o.Account = &a
	}
	return o
}
func publicManagement(cfg Config) Config {
	cfg.APRegionDB, cfg.RegionRadios = nil, nil
	cfg.APManagementDB = nil // Internal DB snapshots can contain AP credentials.
	cfg.EDCAState = nil
	cfg.Mesh = publicMesh(cfg.Mesh)
	cfg.APDefaults = redactAPOptions(cfg.APDefaults)
	cfg.APProfiles = append([]APProfile{}, cfg.APProfiles...)
	for i := range cfg.APProfiles {
		cfg.APProfiles[i].Options = redactAPOptions(cfg.APProfiles[i].Options)
	}
	cfg.Groups = append([]APGroup{}, cfg.Groups...)
	for i := range cfg.Groups {
		cfg.Groups[i].Options = redactAPOptions(cfg.Groups[i].Options)
	}
	cfg.Templates = append([]APTemplate{}, cfg.Templates...)
	for i := range cfg.Templates {
		cfg.Templates[i].Options = redactAPOptions(cfg.Templates[i].Options)
	}
	return cfg
}

func serviceVersion(s Service, ap cweng.APStatus, cfg Config) string {
	s = wlanPacketPolicyService(s)
	s.BindingRefreshPending = nil
	s.NativeWLAN = nil
	return configurationKey(struct {
		Service      Service
		Target       bool
		Capabilities []cweng.RadioCapability
		General      []uint32
		Sub          map[uint16]uint32
	}{s, serviceTargets(s, ap.ID, cfg), ap.Capabilities, ap.GeneralCapabilities, ap.SubCapabilities}, ap.ConnectedAt)
}
