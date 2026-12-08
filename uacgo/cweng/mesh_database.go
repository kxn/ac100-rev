package cweng

import (
	"context"
	"encoding/binary"
	"net"
	"sort"
	"strings"
	"time"
	"uacgo/capwap"
)

// Mesh AP rows outlive a CAPWAP connection, as in mesh_db_ap_entry_add.
// The AP identity/state snapshot also lets callbacks consult another AP
// without trying to acquire that AP's session mutex under their own lock.
type meshAPState struct {
	PAPVersion         uint64
	Orphan             bool
	AP                 APStatus
	Root, Parent       string
	Wireless           bool
	Rate               uint32
	PolicyMask, Policy uint32
	PolicySet          bool
}

// RestoreMeshInventory restores known identities, never online sessions.
func (e *Engine) RestoreMeshInventory(aps []APStatus) {
	for _, ap := range aps {
		ap.Online = false
		ap.liveSession = nil
		e.rememberMeshAP(ap, false)
		// These fields are saved with the standalone AP inventory. Rebuild
		// the database policy as well as identity after a daemon restart.
		if ap.MeshPolicyMask != 0 || ap.MeshPolicy != 0 {
			e.meshMu.Lock()
			row := e.meshAPs[ap.ID]
			row.PolicyMask, row.Policy, row.PolicySet = ap.MeshPolicyMask, ap.MeshPolicy, true
			e.meshAPs[ap.ID] = row
			e.meshMu.Unlock()
		}
	}
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	for id, row := range e.meshAPs {
		row.Root = e.meshRootLocked(id)
		e.meshAPs[id] = row
	}
}

// e.meshMu held. Unknown intermediate parents remain explicit; cycles are
// rejected instead of linking a node beneath its own descendant.
func (e *Engine) meshRootLocked(id string) string {
	seen := map[string]bool{}
	for id != "" {
		if seen[id] {
			return ""
		}
		seen[id] = true
		row, ok := e.meshAPs[id]
		if ok && row.Orphan {
			return ""
		}
		if !ok || row.Parent == "" {
			return id
		}
		id = row.Parent
	}
	return ""
}

func (e *Engine) rememberMeshAP(ap APStatus, notify bool) {
	if ap.ID == "" || ap.liveSession != nil && ap.liveSession.databaseDeleted.Load() {
		return
	}
	e.meshMu.Lock()
	if cutoff, removed := e.meshDeletedEpochs[ap.ID]; removed && !ap.ConnectedAt.After(cutoff) {
		if s := ap.liveSession; s != nil {
			e.outboundMu.Lock()
			s.databaseDeleted.Store(true)
			e.outboundMu.Unlock()
		}
		e.meshMu.Unlock()
		return
	}
	if e.meshAPs == nil {
		e.meshAPs = map[string]meshAPState{}
	}
	old, exists := e.meshAPs[ap.ID]
	// A later identity import must not hide a Join already in progress;
	// only an actual observation may supersede that synthetic generation.
	if exists && old.AP.ConnectedAt.After(ap.ConnectedAt) && (!old.AP.InventoryOnly || ap.InventoryOnly) {
		e.meshMu.Unlock()
		return
	}
	row := old
	if old.Orphan && old.AP.ConnectedAt.Equal(ap.ConnectedAt) {
		old.AP.Online = false
		e.meshAPs[ap.ID] = old
		e.meshMu.Unlock()
		return
	}
	row.Orphan = false
	// Store only identity, liveness and the live connection reference here.
	row.AP = APStatus{ID: ap.ID, Online: ap.Online, ConnectedAt: ap.ConnectedAt, InventoryOnly: ap.InventoryOnly, liveSession: ap.liveSession, GeneralCapabilities: append([]uint32(nil), ap.GeneralCapabilities...), EntryID: ap.EntryID, ProductType: ap.ProductType, MeshDevice: ap.MeshDevice, Encapsulated: ap.Encapsulated, MeshParent: ap.MeshParent, MultiLink: ap.MultiLink, MultiLinkSet: ap.MultiLinkSet}
	if !exists || old.AP.MeshParent != ap.MeshParent || row.Parent == "" {
		row.Parent = ap.MeshParent
	}
	e.meshAPs[ap.ID] = row
	row.Root = e.meshRootLocked(ap.ID)
	if row.Root == "" {
		if exists {
			e.meshAPs[ap.ID] = old
		} else {
			delete(e.meshAPs, ap.ID)
		}
		e.meshMu.Unlock()
		return
	}
	if !exists || old.Parent != row.Parent || old.Orphan != row.Orphan {
		e.meshPAPVersion++
		row.PAPVersion = e.meshPAPVersion
	}
	e.meshAPs[ap.ID] = row
	var oldTarget, newTarget APStatus
	// CAP ownership and CAP<->RE role changes use the same membership
	// operations: delete19 at the old CAP, add8 at the new CAP.
	changed := notify && exists && (old.Parent == "") != (row.Parent == "")
	moved := notify && exists && old.Parent != "" && row.Parent != "" && old.Root != "" && old.Root != row.Root
	if moved || changed {
		if old.Parent != "" {
			oldTarget = e.meshAPs[old.Root].AP
		}
		if row.Parent != "" {
			newTarget = e.meshAPs[row.Root].AP
		}
	}
	var detached []*Session
	if moved || changed {
		// Deleting an RE row reparents its children to their existing CAP;
		// they do not silently migrate together with that RE (4b7620).
		for _, child := range e.meshAPsInPAPOrderLocked() {
			id := child.AP.ID
			if id == ap.ID {
				continue
			}
			if old.Parent != "" && child.Parent == ap.ID {
				child.Parent = old.Root
				e.meshPAPVersion++
				child.PAPVersion = e.meshPAPVersion
				e.meshAPs[id] = child
			}
			if changed && old.Parent == "" && child.Root == old.Root {
				child.Orphan = true
				child.AP.Online = false
				child.Parent = ""
				child.Root = ""
				e.meshPAPVersion++
				child.PAPVersion = e.meshPAPVersion
				e.meshAPs[id] = child
				if child.AP.liveSession != nil {
					detached = append(detached, child.AP.liveSession)
				}
			}
		}
		// Rebuild parent links after mesh_db_ap_entry_delete/re-add side effects.
		e.meshChildren = map[string]map[string]struct{}{}
		for id, child := range e.meshAPs {
			if child.Parent != "" && !child.Orphan {
				if e.meshChildren[child.Parent] == nil {
					e.meshChildren[child.Parent] = map[string]struct{}{}
				}
				e.meshChildren[child.Parent][id] = struct{}{}
			}
		}
	}
	for id, descendant := range e.meshAPs {
		descendant.Root = e.meshRootLocked(id)
		e.meshAPs[id] = descendant
	}
	for parent, set := range e.meshChildren {
		if parent != row.Parent {
			delete(set, ap.ID)
		}
	}
	if row.Parent != "" {
		if e.meshChildren == nil {
			e.meshChildren = map[string]map[string]struct{}{}
		}
		if e.meshChildren[row.Parent] == nil {
			e.meshChildren[row.Parent] = map[string]struct{}{}
		}
		e.meshChildren[row.Parent][ap.ID] = struct{}{}
	}
	var linkChildren []*Session
	if notify && ap.MeshDevice && ap.MeshParent == "" && ap.ProductType != 2 &&
		(!exists || old.AP.MultiLink != ap.MultiLink || old.AP.MultiLinkSet != ap.MultiLinkSet) {
		for _, child := range e.meshAPs {
			if child.AP.Encapsulated && child.AP.ProductType == 1 && child.AP.MeshParent == ap.ID && child.AP.Online && child.AP.liveSession != nil {
				linkChildren = append(linkChildren, child.AP.liveSession)
			}
		}
	}
	e.meshMu.Unlock()
	for _, child := range linkChildren {
		go e.refreshEncapsulatedLink(child)
	}
	for _, child := range detached {
		// The callback owns another AP's mutex; disconnect via the pinned object
		// after releasing the mesh DB lock (4c09fc's capid-clear path).
		go func(s *Session) { s.mu.Lock(); defer s.mu.Unlock(); s.teardown() }(child)
	}
	if moved || changed {
		e.queueMeshMACList(oldTarget, 19, []string{ap.ID})
		e.queueMeshMACList(newTarget, 8, []string{ap.ID})
		if changed {
			e.startMeshTemporaryRoaming(row.Root)
		}
	}
}

// A monotonically assigned insertion version retains sibling list order
// across map snapshots, including deleting an RE and appending its children
// at their existing CAP. Never use Go map iteration for that native list.
func (e *Engine) meshAPsInPAPOrderLocked() []meshAPState {
	rows := make([]meshAPState, 0, len(e.meshAPs))
	for _, row := range e.meshAPs {
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].PAPVersion != rows[j].PAPVersion {
			return rows[i].PAPVersion < rows[j].PAPVersion
		}
		return rows[i].AP.ID < rows[j].AP.ID
	})
	return rows
}

func (e *Engine) observeSessionState(ap APStatus) {
	if ap.liveSession != nil && ap.liveSession.databaseDeleted.Load() {
		return
	}
	// Configure publishes RUN before the final state change; DATA_CHECK
	// changes state first (59dcd0). Carry explicit ent1 intent for both paths.
	// Later switch/report callbacks retain their own link decision.
	enteringRun := ap.enteringRun || ap.Online && ap.liveSession != nil && ap.liveSession.State != StateRun
	if enteringRun {
		ap = e.inheritEncapsulatedLink(ap)
	}
	if ap.MultiLinkSet && ap.MultiLink == 1 {
		e.removeStandbyAP(ap)
	}
	if enteringRun && ap.MultiLinkSet && ap.MultiLink == 1 {
		// Publish address work before OnAPState can wake RD/configuration
		// producers on another goroutine using the new active snapshot.
		e.queueMasterAddresses(ap)
	}
	e.rememberMeshAP(ap, true)
	ap = e.meshRadioObservation(ap)
	if ap.liveSession != nil && ap.liveSession.databaseDeleted.Load() {
		return
	}
	if e.OnAPState != nil {
		e.OnAPState(ap)
	}
	// _multi_link_enter_run_cb@663cf0 also invokes master callbacks for
	// legacy APs forced master and role5 routers inheriting a master CAP.
	if enteringRun && ap.MultiLinkSet && ap.MultiLink == 1 {
		e.fireMasterCallback(ap)
	}
}

// A cleared owner is a DB fact independent of the session's last Join.
func (e *Engine) meshRadioObservation(ap APStatus) APStatus {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	if row, ok := e.meshAPs[ap.ID]; ok && row.AP.ConnectedAt.Equal(ap.ConnectedAt) {
		ap.MeshOrphan = row.Orphan
		ap.MeshPAP, ap.MeshPAPKnown, ap.MeshPAPVersion = row.Parent, true, row.PAPVersion
	}
	return ap
}

// MeshTopologySnapshot reads the native Mesh DB without acquiring any AP
// session mutex. Configuration callbacks may call it under Manager.mu.
// A PAP report changes this tree without changing AP-manager CAP ownership.
func (e *Engine) MeshTopologySnapshot() []APStatus {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	out := make([]APStatus, 0, len(e.meshAPs))
	for _, row := range e.meshAPs {
		ap := row.AP
		ap.MeshPAP, ap.MeshPAPKnown, ap.MeshPAPVersion = row.Parent, true, row.PAPVersion
		ap.MeshOrphan = row.Orphan
		out = append(out, ap)
	}
	return out
}

func (e *Engine) queueMeshMACList(ap APStatus, typ uint16, macs []string) {
	if !ap.Online || !ap.HasCapability(44) {
		return
	}
	value := binary.BigEndian.AppendUint16(nil, uint16(len(macs)))
	for _, id := range macs {
		mac, err := net.ParseMAC(id)
		if err != nil {
			return
		}
		value = append(value, mac...)
	}
	if _, err := e.QueueAP(context.Background(), ap, 7, []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: typ, Value: value}})}); err != nil {
		e.Events.Event("mesh.membership_queue_failed", "ap_id", ap.ID, "type", typ, "error", err.Error())
	}
}

// Apply the known-AP and same-CAP gates in 4c2520 before changing parent,
// wired/wireless backhaul or link rate. A topology row cannot create an AP.
func (e *Engine) meshTopologyReport(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
	s := ctx.Session
	if s == nil || s.apEntry == nil || e.MeshSettings == nil {
		return true
	}
	global, _ := e.MeshSettings(s.statusLocked())
	if !global {
		return true
	}
	b, ok := firstPrivateElement(req, 0x76)
	if !ok {
		return true
	}
	records, err := capwap.ParseVendorList(b)
	if err != nil {
		return true
	}
	var selected *capwap.VendorRecord
	// Incremental operation0/2 takes precedence; operation1 deletes are
	// deliberately not interpreted as new parent relationships by V4.
	for i := range records {
		if records[i].Type == 7 {
			selected = &records[i]
			break
		}
	}
	var nodes []MeshNode
	if selected != nil {
		if len(selected.Value) == 0 || selected.Value[0] != 0 && selected.Value[0] != 2 {
			selected = nil
		} else {
			nodes, err = parseMeshNodes(selected.Value[1:])
		}
	}
	if selected == nil {
		for i := range records {
			if records[i].Type == 6 {
				selected = &records[i]
				nodes, err = parseMeshNodes(selected.Value)
				break
			}
		}
	}
	if selected == nil || err != nil {
		return true
	}
	owner := sessionID(s)
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	ownerState, ok := e.meshAPs[owner]
	if !ok || ownerState.Parent != "" {
		return true
	}
	for _, node := range nodes {
		row, known := e.meshAPs[node.MAC]
		parent, knownParent := e.meshAPs[node.Parent]
		if !known || !knownParent || row.Parent == "" || row.Root != owner || parent.Root != owner || node.MAC == node.Parent {
			continue
		}
		previous := row
		row.Parent = node.Parent
		row.Wireless, row.Rate = node.Wireless, node.Rate
		e.meshAPs[node.MAC] = row
		if root := e.meshRootLocked(node.MAC); root != owner {
			e.meshAPs[node.MAC] = previous
			continue
		}
		if previous.Parent != row.Parent {
			e.meshPAPVersion++
			row.PAPVersion = e.meshPAPVersion
			e.meshAPs[node.MAC] = row
		}
		if e.meshChildren == nil {
			e.meshChildren = map[string]map[string]struct{}{}
		}
		for p, set := range e.meshChildren {
			if p != node.Parent {
				delete(set, node.MAC)
			}
		}
		if e.meshChildren[node.Parent] == nil {
			e.meshChildren[node.Parent] = map[string]struct{}{}
		}
		e.meshChildren[node.Parent][node.MAC] = struct{}{}
	}
	return true
}

func (e *Engine) meshChildRunning(mac [6]byte) bool {
	id := strings.ToLower(meshMAC(mac[:]))
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	row, ok := e.meshAPs[id]
	return ok && row.AP.Online
}

// Snapshot is useful for lifecycle regression checks without AP mutexes.
func (e *Engine) meshInventory() []meshAPState {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	rows := make([]meshAPState, 0, len(e.meshAPs))
	for _, row := range e.meshAPs {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].AP.ID < rows[j].AP.ID })
	return rows
}

func (e *Engine) rememberMeshPolicy(s *Session, mask, policy uint32) {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	id := sessionID(s)
	row, ok := e.meshAPs[id]
	if !ok {
		return
	}
	row.PolicyMask, row.Policy, row.PolicySet = mask, policy, true
	e.meshAPs[id] = row
}

func (e *Engine) restoreMeshPolicy(s *Session) {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	row, ok := e.meshAPs[sessionID(s)]
	if ok && row.PolicySet {
		s.meshPolicyMask, s.meshPolicy = row.PolicyMask, row.Policy
	}
}

// mesh_pkt_tmp_re_roam_timer_start@4c115c enables RE roaming on the CAP
// subtree while ownership changes settle, then restores the global switch.
// tmp_re_roam_open_time@731a80 is 1800 seconds. Retriggering replaces it.
func (e *Engine) startMeshTemporaryRoaming(root string) {
	if e.MeshAutoSwitch == nil || e.MeshAutoSwitch() {
		return
	}
	e.meshMu.Lock()
	if e.meshStopped {
		e.meshMu.Unlock()
		return
	}
	if e.meshRoamTimers == nil {
		e.meshRoamTimers = map[string]*time.Timer{}
		e.meshRoamGeneration = map[string]uint64{}
	}
	if t := e.meshRoamTimers[root]; t != nil {
		t.Stop()
	}
	e.meshRoamGeneration[root]++
	generation := e.meshRoamGeneration[root]
	// Publish commands and timer ownership together; a ready old timeout
	// cannot enqueue OFF after this replacement's ON.
	e.queueMeshAutoSwitchLocked(root, true)
	e.meshRoamTimers[root] = time.AfterFunc(1800*time.Second, func() { e.finishMeshTemporaryRoaming(root, generation) })
	e.meshMu.Unlock()
}
func (e *Engine) finishMeshTemporaryRoaming(root string, generation uint64) {
	// Read configuration before meshMu; the Manager may consult this DB
	// with its own mutex held. Validate ownership after that read too.
	automatic := e.MeshAutoSwitch == nil || e.MeshAutoSwitch()
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	if e.meshRoamGeneration[root] != generation || e.meshRoamTimers[root] == nil {
		return
	}
	delete(e.meshRoamTimers, root)
	if !automatic {
		e.queueMeshAutoSwitchLocked(root, false)
	}
}

// e.meshMu held from ownership validation through FIFO submission.
func (e *Engine) queueMeshAutoSwitchLocked(root string, on bool) {
	var targets []APStatus
	for _, r := range e.meshAPs {
		if r.Root == root {
			targets = append(targets, r.AP)
		}
	}
	v := byte(0)
	if on {
		v = 1
	}
	for _, ap := range targets {
		if !ap.Online || !ap.SupportsMeshAutoSwitch() {
			continue
		}
		_, err := e.QueueAP(context.Background(), ap, 7, []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 14, Value: []byte{v, 1}}})})
		if err != nil {
			e.Events.Event("mesh.auto_switch_queue_failed", "ap_id", ap.ID, "error", err.Error())
		}
	}
}

func (e *Engine) MeshTemporaryRoaming(root string) bool {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	return e.meshRoamTimers[root] != nil
}

// mesh_jcs_global_set@4bf6c0 closes every CAP's temporary window when the
// global re_auto_switch changes. Invalidate ownership too: an already-ready
// old expiry must not restore a policy over a later window.
func (e *Engine) CancelMeshTemporaryRoaming() {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	for root, timer := range e.meshRoamTimers {
		timer.Stop()
		delete(e.meshRoamTimers, root)
		e.meshRoamGeneration[root]++
	}
}
