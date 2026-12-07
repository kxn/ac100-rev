package admin

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"unicode/utf8"
)

type MeshConfig struct {
	Members        []MeshMemberPolicy `json:"members"`
	Enabled        bool               `json:"enabled"`
	AutoAdd        bool               `json:"auto_add"`
	SSID           string             `json:"ssid"`
	Key            string             `json:"key,omitempty"`
	Token          string             `json:"token,omitempty"`
	WebPassword    string             `json:"web_password,omitempty"`
	HasKey         bool               `json:"has_key,omitempty"`
	HasToken       bool               `json:"has_token,omitempty"`
	HasWebPassword bool               `json:"has_web_password,omitempty"`
	BackhaulMode   uint8              `json:"backhaul_mode"`
}
type MeshJob struct {
	ID         string    `json:"id"`
	AP         string    `json:"ap_id"`
	Action     string    `json:"action"`
	MACs       []string  `json:"macs"`
	State      string    `json:"state"`
	Error      string    `json:"error,omitempty"`
	Started    time.Time `json:"started"`
	Updated    time.Time `json:"updated"`
	Connection time.Time `json:"connection"`
}

// mesh_wtp_packet_send samples the runtime recovery bit and RE list at a
// master callback. A scan timer changing that bit is not another callback.
type meshMasterSnapshot struct {
	Connection     time.Time
	Generation     uint64
	Recovery       bool
	Members        []string
	Role           uint8
	Parent         string
	Controls       *meshRuntimeControls
	AwaitingResync bool
}

func validateMesh(p *MeshConfig) error {
	if p == nil {
		return nil
	}
	if err := validateMeshMembers(p.Members); err != nil {
		return err
	}
	if !utf8.ValidString(p.SSID) || len(p.SSID) > 32 || strings.ContainsRune(p.SSID, 0) || p.BackhaulMode > 2 {
		return fmt.Errorf("Mesh 名称或回传模式无效")
	}
	// Original Lua check_web_password validates a supplied password even
	// while Mesh is disabled:6..15 ASCII letters/digits/punctuation, no spaces.
	if p.WebPassword != "" {
		if len(p.WebPassword) < 6 || len(p.WebPassword) > 15 {
			return fmt.Errorf("Mesh 管理密码需6–15字节")
		}
		for _, b := range []byte(p.WebPassword) {
			if b < 33 || b > 126 {
				return fmt.Errorf("Mesh 管理密码仅支持字母、数字和ASCII标点")
			}
		}
	}
	if !p.Enabled {
		return nil
	}
	if p.SSID == "" || len(p.Key) < 8 || len(p.Key) > 63 || len(p.Token) < 1 || len(p.Token) > 32 || len(p.WebPassword) < 6 || len(p.WebPassword) > 15 {
		return fmt.Errorf("Mesh 需名称、8–63字节密钥、1–32字节令牌及6–15字节管理密码")
	}
	for _, v := range []string{p.Key, p.Token} {
		for _, b := range []byte(v) {
			if b < 32 || b > 126 {
				return fmt.Errorf("Mesh 密钥、令牌、密码仅支持可打印 ASCII")
			}
		}
	}
	return nil
}
func publicMesh(p *MeshConfig) *MeshConfig {
	if p == nil {
		return nil
	}
	q := *p
	q.HasKey = q.Key != ""
	q.HasToken = q.Token != ""
	q.HasWebPassword = q.WebPassword != ""
	q.Key = ""
	q.Token = ""
	q.WebPassword = ""
	return &q
}
func meshSetting(rows ...capwap.VendorRecord) capwap.Element {
	return privateSetting(0x76, capwap.AssembleVendorList(rows))
}
func meshPolicyElements(p *MeshConfig, ap cweng.APStatus, cfg Config) []capwap.Element {
	enabled := meshPolicyEnabled(p, ap, cfg)
	rows := []capwap.VendorRecord{}
	if enabled {
		bh := make([]byte, 32)
		copy(bh, p.SSID)
		bh = binary.BigEndian.AppendUint16(bh, uint16(len(p.Key)))
		bh = append(bh, p.Key...)
		bh = binary.BigEndian.AppendUint16(bh, uint16(len(p.Token)))
		bh = append(bh, p.Token...)
		pw := binary.BigEndian.AppendUint16(nil, uint16(len(p.WebPassword)))
		pw = append(pw, p.WebPassword...)
		rows = append(rows, capwap.VendorRecord{Type: 10, Value: bh}, capwap.VendorRecord{Type: 15, Value: pw}, capwap.VendorRecord{Type: 14, Value: []byte{boolean(p.AutoAdd), 1}})
		// mesh_pkt_bh_work_mode_send@53f248 selects main44/sub1.
		if ap.SupportsMeshBackhaulMode() {
			rows = append(rows, capwap.VendorRecord{Type: 23, Value: []byte{meshBackhaulMode(p)}})
		}
	}
	rows = append(rows, capwap.VendorRecord{Type: 21, Value: []byte{0, boolean(enabled)}})
	return []capwap.Element{meshSetting(rows...)}
}

// The reviewed AC initializes the mode to1. Preserve an explicit byte,
// including0 in an imported configuration: the native setter forwards it.
func meshBackhaulMode(p *MeshConfig) uint8 {
	if p == nil {
		return 1
	}
	return p.BackhaulMode
}

func meshCredentialRole(ap cweng.APStatus) bool {
	role := roamingRole(ap)
	return role >= 1 && role <= 4 || role == 6 || role == 8
}

func meshBackhaulVersion(p *MeshConfig, connection time.Time) string {
	if p == nil {
		return ""
	}
	return configurationKey(struct{ SSID, Key, Token string }{p.SSID, p.Key, p.Token}, connection)
}

func meshPasswordVersion(p *MeshConfig, connection time.Time) string {
	if p == nil {
		return ""
	}
	return configurationKey(p.WebPassword, connection)
}

func (m *Manager) noteMeshCredentialsLocked(ap cweng.APStatus, p *MeshConfig) {
	if m.meshCredentialVersions == nil {
		m.meshCredentialVersions = map[string]string{}
		m.meshBackhaulVersions = map[string]string{}
		m.meshPasswordVersions = map[string]string{}
	}
	if m.meshBackhaulVersions == nil {
		m.meshBackhaulVersions = map[string]string{}
	}
	if m.meshPasswordVersions == nil {
		m.meshPasswordVersions = map[string]string{}
	}
	m.meshCredentialVersions[ap.ID] = meshCredentialVersion(p, ap.ConnectedAt)
	m.meshBackhaulVersions[ap.ID] = meshBackhaulVersion(p, ap.ConnectedAt)
	m.meshPasswordVersions[ap.ID] = meshPasswordVersion(p, ap.ConnectedAt)
}

// Config Status sends policy/password/backhaul in one response. Runtime JCS
// edits instead send changed backhaul to CAPs, then changed passwords to
// CAPs and REs, as separate ACK requests. A password edit must not reset the
// wireless backhaul by resending its unrelated credentials.
func meshRuntimeCredentials(p *MeshConfig, ap cweng.APStatus, previousBackhaul, previousPassword string) []capwap.Element {
	if p == nil || !meshCredentialRole(ap) {
		return nil
	}
	rows, err := capwap.ParseVendorList(meshCredentials(p, ap, false)[0].Value[10:])
	if err != nil {
		return nil
	}
	var out []capwap.Element
	for _, typ := range []uint16{10, 15} {
		if typ == 10 && (ap.MeshParent != "" || previousBackhaul == meshBackhaulVersion(p, ap.ConnectedAt)) || typ == 15 && previousPassword == meshPasswordVersion(p, ap.ConnectedAt) {
			continue
		}
		for _, row := range rows {
			if row.Type == typ {
				out = append(out, meshSetting(row))
			}
		}
	}
	return out
}

// The global switch, inherited AP switch and product capability are distinct.
// Share the policy computation with inventory instead of labelling capability
// metadata (MeshDevice) as an enabled configuration.
func meshPolicyEnabled(p *MeshConfig, ap cweng.APStatus, cfg Config) bool {
	enabled := p != nil && p.Enabled
	for _, id := range cfg.RetiredAPs {
		if id == ap.ID {
			return false
		}
	}
	// mesh_wtp_packet_send forces CAP-XVR/CAP-router (roles2/3) on
	// whenever the global switch is on. Only ordinary CAPs use the local
	// AP switch without that override. Retired standalone identities above
	// remain explicitly denied.
	role := roamingRole(ap)
	if role == 2 || role == 3 {
		return enabled
	}
	if o, err := effectiveAPOptions(cfg, ap); err == nil && o.Mesh != nil {
		enabled = enabled && *o.Mesh
	}
	return enabled
}

// handle_global_mesh_switch walks the CAP database, including offline entries.
// Closing clears their stored local bit. Reopening only forces roles2/3 on;
// an ordinary CAP must not recover its old true bit from before the closure.
// Keep this in the same durable write as the global transition so restart and
// a later master callback see the same database state as the native setter.
func (m *Manager) prepareMeshGlobalSwitchLocked(next Config, source managementWrite) Config {
	if source != managementMesh || next.Mesh == nil {
		return next
	}
	oldEnabled := m.config.Mesh != nil && m.config.Mesh.Enabled
	if oldEnabled == next.Mesh.Enabled {
		return next
	}
	next.APProfiles = append([]APProfile{}, next.APProfiles...)
	ids := make([]string, 0, len(m.known))
	for id, ap := range m.known {
		role := roamingRole(ap)
		if role >= 1 && role <= 3 && (!next.Mesh.Enabled || role == 2 || role == 3) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		idx := -1
		for i := range next.APProfiles {
			if next.APProfiles[i].AP == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			next.APProfiles = append(next.APProfiles, APProfile{AP: id})
			idx = len(next.APProfiles) - 1
		}
		enabled := next.Mesh.Enabled
		next.APProfiles[idx].Options.Mesh = &enabled
	}
	return next
}

func meshEditedLocalSwitch(cfg Config, ap cweng.APStatus, old, requested *bool) *bool {
	// apmngr_ap_edit_mesh_switch exits before the setter while global is
	// off; an omitted field otherwise starts from the stored entry byte.
	if cfg.Mesh == nil || !cfg.Mesh.Enabled {
		return old
	}
	if role := roamingRole(ap); role == 2 || role == 3 {
		on := true
		return &on
	}
	if requested == nil {
		return old
	}
	return requested
}

func meshCredentials(p *MeshConfig, ap cweng.APStatus, policy bool) []capwap.Element {
	if p == nil {
		return nil
	}
	enabled := *p
	enabled.Enabled = true
	elements := meshPolicyElements(&enabled, ap, Config{})
	rows, err := capwap.ParseVendorList(elements[0].Value[10:])
	if err != nil {
		return nil
	}
	var credentials []capwap.VendorRecord
	if policy && ap.SubCapabilities[44]&(1<<5) != 0 {
		credentials = append(credentials, capwap.VendorRecord{Type: 27, Value: []byte{0, 0, 0, 0x3f, 0, 0, 0, 0x19}})
	}
	for _, typ := range []uint16{15, 10} {
		for _, r := range rows {
			if r.Type == typ {
				credentials = append(credentials, r)
				break
			}
		}
	}
	return []capwap.Element{meshSetting(credentials...)}
}
func meshCredentialVersion(p *MeshConfig, connection time.Time) string {
	if p == nil {
		return ""
	}
	return configurationKey(struct{ SSID, Key, Token, Password string }{p.SSID, p.Key, p.Token, p.WebPassword}, connection)
}
func (m *Manager) meshConfigure(ap cweng.APStatus) []capwap.Element {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.config.Mesh == nil || !meshCredentialRole(ap) {
		return nil
	}
	m.noteMeshCredentialsLocked(ap, m.config.Mesh)
	return meshCredentials(m.config.Mesh, ap, true)
}

func (m *Manager) meshAuthorize(parent string, connection time.Time, child string, kind uint8) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.meshAuthorizeLocked(parent, connection, child, kind)
}

func (m *Manager) meshAuthorizeLocked(parent string, connection time.Time, child string, kind uint8) bool {
	p := m.config.Mesh
	if p == nil || !p.Enabled {
		return false
	}
	ap, ok := m.known[parent]
	if !ok || ap.ConnectedAt != connection {
		return false
	}
	if o, err := effectiveAPOptions(m.config, ap); err != nil || o.Mesh != nil && !*o.Mesh {
		return false
	}
	for _, id := range m.config.RetiredAPs {
		if id == child || id == parent {
			return false
		}
	}
	// Latest explicit membership intent wins. Completed pairing remains an
	// authorization across program/parent restarts, even before child Join.
	var latest *MeshJob
	for _, j := range m.meshJobs {
		if j.AP != parent || (j.Action != "pair" && j.Action != "add" && j.Action != "unpair" && j.Action != "delete") {
			continue
		}
		legacyCompleted := p.Members == nil && j.State == "completed"
		if !legacyCompleted && !((j.State == "sending" || j.State == "waiting_report") && time.Since(j.Started) < 5*time.Minute) {
			continue
		}
		for _, mac := range j.MACs {
			if mac == child && (latest == nil || j.Started.After(latest.Started)) {
				copy := j
				latest = &copy
			}
		}
	}
	if latest != nil {
		return latest.Action == "pair" || latest.Action == "add"
	}
	for _, member := range p.Members {
		if member.Parent == parent && member.MAC == child {
			return member.Allowed
		}
	}
	// V4 4c2b74: a known candidate is permitted for query-kind1, or
	// global automatic RE roaming, or the current CAP's temporary window.
	// The kind byte is not a <=1 product-type limit. Explicit standalone
	// member denials above remain authoritative.
	_, known := m.known[child]
	root := parent
	if ap.MeshParent != "" {
		root = ap.MeshParent
	}
	return known && (kind == 1 || p.AutoAdd || m.engine.MeshTemporaryRoaming(root))
}
func (m *Manager) applyMesh(ctx context.Context, ap cweng.APStatus, cfg Config) {
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return
	}
	m.mu.Lock()
	plan := m.planMeshRuntimeLocked(ap, cfg, generation)
	if plan == nil && m.masterPolicyCurrentLocked(ap, generation) {
		_ = m.queueMeshWANLocked(ctx, ap, false)
	}
	m.mu.Unlock()
	if plan != nil {
		m.applyMeshRuntime(ctx, plan)
	}
}

func (m *Manager) planMeshRuntimeLocked(ap cweng.APStatus, cfg Config, generation uint64) *meshRuntimePlan {
	if !ap.HasCapability(44) || !m.masterPolicyCurrentLocked(ap, generation) {
		return nil
	}
	if m.meshMasterSnapshots == nil {
		m.meshMasterSnapshots = map[string]meshMasterSnapshot{}
	}
	master, have := m.meshMasterSnapshots[ap.ID]
	if !have || !master.Connection.Equal(ap.ConnectedAt) || master.Role != roamingRole(ap) || master.Parent != ap.MeshParent {
		master = meshMasterSnapshot{Connection: ap.ConnectedAt, Generation: generation, Recovery: m.meshDiscovery.Recovery, Members: m.meshMembersLocked(ap.ID), Role: roamingRole(ap), Parent: ap.MeshParent}
		if master.Recovery {
			master.Members = []string{}
		}
		m.meshMasterSnapshots[ap.ID] = master
	}
	members := master.Members
	previousBackhaul := m.meshBackhaulVersions[ap.ID]
	previousPassword := m.meshPasswordVersions[ap.ID]
	edit := m.meshEditSequence
	credentials := meshRuntimeCredentials(cfg.Mesh, ap, previousBackhaul, previousPassword)
	elements := []capwap.Element{}
	// mesh_wtp_packet_send@4bcc94: CAP RE-list, CAP switch, auto-switch,
	// then capability-selected backhaul mode. They are separate ACK requests.
	role := roamingRole(ap)
	full := master.Controls == nil
	if full {
		elements = append(elements, credentials...)
	}
	desired := meshRuntimeControls{Enabled: meshPolicyEnabled(cfg.Mesh, ap, cfg), Edit: edit, LocalEdit: m.meshLocalEdits[ap.ID], Mode: meshBackhaulMode(cfg.Mesh)}
	if cfg.Mesh != nil {
		desired.Automatic = cfg.Mesh.AutoAdd
	}
	if role >= 1 && role <= 3 {
		if full {
			elements = append(elements, meshMembersElement(members))
		}
		if full || master.Controls.Enabled != desired.Enabled {
			elements = append(elements, meshSetting(capwap.VendorRecord{Type: 21, Value: []byte{0, boolean(desired.Enabled)}}))
		}
	}
	if !full {
		// The setter handles the global switch before changed credentials.
		elements = append(elements, credentials...)
	}
	automatic := cfg.Mesh != nil && cfg.Mesh.AutoAdd
	root := ap.ID
	if ap.MeshParent != "" {
		root = ap.MeshParent
	}
	automatic = automatic || m.engine.MeshTemporaryRoaming(root)
	if (role >= 1 && role <= 4 || role == 6 || role == 8) && (full || master.Controls.Automatic != desired.Automatic) {
		elements = append(elements, meshSetting(capwap.VendorRecord{Type: 14, Value: []byte{boolean(automatic), 1}}))
	}
	if role != 7 && ap.SupportsMeshBackhaulMode() && (full || master.Controls.Mode != desired.Mode || master.Controls.Edit != edit) {
		elements = append(elements, meshSetting(capwap.VendorRecord{Type: 23, Value: []byte{meshBackhaulMode(cfg.Mesh)}}))
	}
	return &meshRuntimePlan{ap: ap, cfg: cfg, generation: generation, master: master, desired: desired, version: meshRuntimeVersion(ap, cfg, master), elements: elements}
}
func (m *Manager) meshJobsPath() string { return filepath.Join(filepath.Dir(m.path), "mesh-jobs.json") }
func (m *Manager) loadMeshJobs() error {
	m.meshJobs = map[string]MeshJob{}
	b, err := os.ReadFile(m.meshJobsPath())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		if err = json.Unmarshal(b, &m.meshJobs); err != nil {
			return err
		}
	}
	if m.meshJobs == nil {
		return fmt.Errorf("Mesh 任务记录为空")
	}
	for id, j := range m.meshJobs {
		if j.State == "sending" || j.State == "waiting_report" {
			j.State = "uncertain"
			j.Error = "程序重启前尚未确认，未自动重发"
			j.Updated = time.Now()
			m.meshJobs[id] = j
		}
	}
	return m.migrateMeshMembersLocked()
}
func meshActionRecords(action string, macs []string) ([]capwap.VendorRecord, error) {
	if action == "discover" {
		return []capwap.VendorRecord{{Type: 0, Value: []byte{1}}}, nil
	}
	if action == "stop-discovery" {
		return []capwap.VendorRecord{{Type: 0, Value: []byte{0}}}, nil
	}
	typ, ok := map[string]uint16{"pair": 2, "unpair": 9, "add": 8, "delete": 19}[action]
	if !ok {
		return nil, fmt.Errorf("未知 Mesh 操作")
	}
	if len(macs) > 50 || len(macs) == 0 {
		return nil, fmt.Errorf("请明确选择1–50个节点")
	}
	b := binary.BigEndian.AppendUint16(nil, uint16(len(macs)))
	seen := map[string]bool{}
	for _, s := range macs {
		mac, err := net.ParseMAC(s)
		if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" || seen[mac.String()] {
			return nil, fmt.Errorf("节点 MAC 无效或重复")
		}
		seen[mac.String()] = true
		b = append(b, mac...)
	}
	return []capwap.VendorRecord{{Type: typ, Value: b}}, nil
}
func (m *Manager) meshAction(ctx context.Context, ap cweng.APStatus, action string, macs []string) (MeshJob, error) {
	rows, err := meshActionRecords(action, macs)
	if err != nil {
		return MeshJob{}, err
	}
	if !ap.Online || !ap.HasCapability(44) {
		return MeshJob{}, fmt.Errorf("AP 未在线或未声明 Mesh 能力")
	}
	for i, s := range macs {
		mac, _ := net.ParseMAC(s)
		macs[i] = mac.String()
		if macs[i] == ap.ID {
			return MeshJob{}, fmt.Errorf("不能选择父 AP 本身")
		}
	}
	m.mu.Lock()
	if m.config.Mesh == nil || !m.config.Mesh.Enabled || m.upgradeBusyLocked(ap.ID) {
		m.mu.Unlock()
		return MeshJob{}, fmt.Errorf("请先启用 Mesh 并等待 AP 升级结束")
	}
	o, e := effectiveAPOptions(m.config, ap)
	if e != nil || o.Mesh != nil && !*o.Mesh {
		m.mu.Unlock()
		return MeshJob{}, fmt.Errorf("此 AP 的 Mesh 已关闭")
	}
	for _, j := range m.meshJobs {
		if j.AP == ap.ID && (j.State == "sending" || j.State == "waiting_report") && !(action == "stop-discovery" && j.Action == "discover" && j.State == "waiting_report") {
			m.mu.Unlock()
			return MeshJob{}, fmt.Errorf("此 AP 已有 Mesh 操作待确认")
		}
	}
	m.pruneMeshJobsLocked()
	if len(m.meshJobs) >= 1000 {
		m.mu.Unlock()
		return MeshJob{}, fmt.Errorf("Mesh 操作记录已满")
	}
	at := time.Now()
	job := MeshJob{ID: fmt.Sprintf("mesh-%d", at.UnixNano()), AP: ap.ID, Action: action, MACs: append([]string{}, macs...), State: "sending", Started: at, Updated: at, Connection: ap.ConnectedAt}
	m.meshJobs[job.ID] = job
	err = atomicJSON(m.meshJobsPath(), m.meshJobs)
	if err != nil {
		delete(m.meshJobs, job.ID)
		m.mu.Unlock()
		return MeshJob{}, err
	}
	ticket, err := m.engine.QueueAP(cweng.PinAP(ctx, ap), ap, 7, []capwap.Element{meshSetting(rows...)})
	if err == nil {
		if action == "discover" {
			_ = m.startMeshDiscoveryLocked(ctx, at, map[string]bool{ap.ID: true}, false)
		} else if action == "stop-discovery" {
			m.stopMeshDiscoveryLocked(ctx, false)
		} else if action == "pair" {
			for _, mac := range macs {
				if row := m.meshDiscovery.Candidates[mac]; row != nil {
					row.State = 1
				}
			}
		}
	}
	m.mu.Unlock()
	if err == nil {
		_, err = ticket.Wait(ctx)
	}
	job.Updated = time.Now()
	job.State = "waiting_report"
	if action == "stop-discovery" {
		job.State = "acknowledged"
	}
	if err != nil {
		job.State = "uncertain"
		job.Error = err.Error()
	}
	m.mu.Lock()
	if current, exists := m.meshJobs[job.ID]; exists && current.State == "stopped" {
		m.mu.Unlock()
		return current, err
	}
	m.meshJobs[job.ID] = job
	if action == "stop-discovery" && err == nil {
		for id, old := range m.meshJobs {
			if old.AP == ap.ID && old.Action == "discover" && old.State == "waiting_report" {
				old.State = "stopped"
				old.Updated = job.Updated
				m.meshJobs[id] = old
			}
		}
	}
	saveErr := atomicJSON(m.meshJobsPath(), m.meshJobs)
	m.mu.Unlock()
	if saveErr != nil {
		return job, saveErr
	}
	return job, err
}
func (m *Manager) observeMeshJobs(aps []cweng.APStatus, now time.Time) {
	byID := map[string]cweng.APStatus{}
	for _, a := range aps {
		byID[a.ID] = a
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := false
	for id, j := range m.meshJobs {
		if j.State != "waiting_report" && j.State != "uncertain" {
			continue
		}
		ap, ok := byID[j.AP]
		complete := false
		if ok && ap.Online && ap.ConnectedAt == j.Connection && ap.Mesh != nil {
			if j.Action == "discover" {
				complete = ap.Mesh.DiscoveryAt.After(j.Started)

			} else if ap.Mesh.TopologyAt.After(j.Started) {
				complete = true
				for _, mac := range j.MACs {
					found := false
					for _, n := range ap.Mesh.Nodes {
						found = found || n.MAC == mac
					}
					remove := j.Action == "unpair" || j.Action == "delete"
					if remove {
						complete = complete && !found && (ap.Mesh.FullTopologyAt.After(j.Started) || ap.Mesh.Removed[mac].After(j.Started))
					} else {
						complete = complete && found
					}
				}
			}
		}
		if complete {
			if err := m.recordMeshMembershipLocked(j); err != nil {
				j.Error = "节点结果已收到，但成员策略尚未持久化：" + err.Error()
				j.Updated = now
				m.meshJobs[id] = j
				changed = true
				continue
			}
			j.State = "completed"
			j.Error = ""
		} else if now.Sub(j.Started) > 5*time.Minute {
			j.State = "timed_out"
			j.Error = "未收到对应节点结果，未自动重发"
		} else {
			continue
		}
		j.Updated = now
		m.meshJobs[id] = j
		changed = true
	}
	if changed {
		_ = atomicJSON(m.meshJobsPath(), m.meshJobs)
	}
}
func (m *Manager) meshRoutes(mux *http.ServeMux) {
	m.meshWANRoutes(mux)
	m.meshDiscoveryRoutes(mux)
	mux.HandleFunc("GET /api/mesh", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		jsonReply(w, 200, map[string]any{"config": publicMesh(m.config.Mesh), "jobs": m.meshJobs, "wan_status": m.meshWANStatus, "discovery": m.meshDiscovery})
	})
	mux.HandleFunc("POST /api/mesh", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			MeshConfig
			Recover   bool    `json:"recover_known,omitempty"`
			Mode      *uint8  `json:"backhaul_mode"`
			Enable    *bool   `json:"enabled"`
			Automatic *bool   `json:"auto_add"`
			SSID      *string `json:"ssid"`
		}
		if err := decodeManagement(w, r, &request); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		m.inventoryMu.Lock()
		defer m.inventoryMu.Unlock()
		m.mu.Lock()
		defer m.mu.Unlock()
		p := request.MeshConfig
		if request.Enable != nil {
			p.Enabled = *request.Enable
		} else if m.config.Mesh != nil {
			p.Enabled = m.config.Mesh.Enabled
		}
		if request.Automatic != nil {
			p.AutoAdd = *request.Automatic
		} else if m.config.Mesh != nil {
			p.AutoAdd = m.config.Mesh.AutoAdd
		}
		if request.SSID != nil {
			p.SSID = *request.SSID
		} else if m.config.Mesh != nil {
			p.SSID = m.config.Mesh.SSID
		}
		if request.Mode != nil {
			p.BackhaulMode = *request.Mode
		} else if m.config.Mesh != nil {
			p.BackhaulMode = m.config.Mesh.BackhaulMode
		} else {
			p.BackhaulMode = 1
		}
		previous := m.config
		if p.Members == nil {
			if old := m.config.Mesh; old != nil && old.Members != nil {
				p.Members = append([]MeshMemberPolicy{}, old.Members...)
			} else {
				p.Members = m.legacyMeshMembersLocked()
			}
		}
		if old := m.config.Mesh; old != nil {
			if p.Key == "" {
				p.Key = old.Key
			}
			if p.Token == "" {
				p.Token = old.Token
			}
			if p.WebPassword == "" {
				p.WebPassword = old.WebPassword
			}
		}
		if p.Enabled && p.Token == "" {
			var secret [16]byte
			if _, err := rand.Read(secret[:]); err != nil {
				jsonReply(w, 500, map[string]string{"error": err.Error()})
				return
			}
			p.Token = hex.EncodeToString(secret[:])
		}
		next := m.config
		next.Mesh = &p
		if err := m.saveManagementFrom(next, managementMesh); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		// do_settings fills bh_work_mode from the previous configuration;
		// the native setter sends that field even when its value is unchanged.
		m.meshEditSequence++
		dispatchErrors := m.dispatchMeshManagementLocked(r.Context(), previous, request.Recover)
		m.wakeConfiguration()
		jsonReply(w, 202, map[string]any{"status": "saved", "sequence": m.meshEditSequence, "dispatch_errors": dispatchErrors})
	})
	mux.HandleFunc("POST /api/aps/{id}/mesh", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Action string   `json:"action"`
			MACs   []string `json:"macs"`
		}
		if err := decodeManagement(w, r, &in); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		var ap cweng.APStatus
		for _, a := range m.APs() {
			if a.ID == r.PathValue("id") {
				ap = a
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		job, err := m.meshAction(ctx, ap, in.Action, in.MACs)
		if err != nil {
			jsonReply(w, 409, map[string]any{"error": err.Error(), "job": job})
			return
		}
		jsonReply(w, 202, job)
	})
}

func (m *Manager) meshMembersLocked(parent string) []string {
	members := map[string]bool{}
	for _, id := range m.config.RetiredAPs {
		if id == parent {
			return []string{}
		}
	}
	for id, ap := range m.known {
		if ap.MeshParent == parent {
			members[id] = true
		}
	}
	latest := map[string]MeshJob{}
	for _, j := range m.meshJobs {
		if j.AP != parent || j.State != "completed" || m.config.Mesh != nil && m.config.Mesh.Members != nil {
			continue
		}
		for _, mac := range j.MACs {
			if old, ok := latest[mac]; !ok || j.Started.After(old.Started) {
				latest[mac] = j
			}
		}
	}
	if m.config.Mesh != nil {
		for _, p := range m.config.Mesh.Members {
			if p.Parent == parent {
				members[p.MAC] = p.Allowed
			}
		}
	}
	for mac, j := range latest {
		if j.Action == "pair" || j.Action == "add" {
			members[mac] = true
		} else if j.Action == "delete" || j.Action == "unpair" {
			delete(members, mac)
		}
	}
	for _, id := range m.config.RetiredAPs {
		delete(members, id)
	}
	out := []string{}
	for id, allowed := range members {
		if !allowed {
			continue
		}
		if mac, err := net.ParseMAC(id); err == nil && len(mac) == 6 {
			out = append(out, mac.String())
		}
	}
	sort.Strings(out)
	return out
}
func meshMembersElement(members []string) capwap.Element {
	b := binary.BigEndian.AppendUint16(nil, uint16(len(members)))
	for _, id := range members {
		mac, _ := net.ParseMAC(id)
		b = append(b, mac...)
	}
	return meshSetting(capwap.VendorRecord{Type: 11, Value: b})
}
func (m *Manager) meshMemberSettingLocked(parent string) capwap.Element {
	return meshMembersElement(m.meshMembersLocked(parent))
}

// mesh_cb state and apmngr_set_ap_mesh_switch@4c2b18: when the global
// switch agrees with the CAP report, enabling its local switch is durable.
func (m *Manager) observeMeshEnabled(id string, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.config
	next.APProfiles = append([]APProfile(nil), next.APProfiles...)
	found := false
	for i := range next.APProfiles {
		if next.APProfiles[i].AP == id {
			next.APProfiles[i].Options.Mesh = &on
			found = true
			break
		}
	}
	if !found {
		next.APProfiles = append(next.APProfiles, APProfile{AP: id, Options: APOptions{Mesh: &on}})
	}
	if err := m.saveAPEventConfig(next); err != nil {
		m.event("mesh.switch_persist_failed", "ap_id", id, "error", err.Error())
	}
}
