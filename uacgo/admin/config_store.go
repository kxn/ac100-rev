package admin

import (
	"context"
	"fmt"
	"reflect"
	"time"
	"uacgo/controllercfg"
	"uacgo/cweng"
)

// radio_or_wserv_cfg_set_check in V6 apmng_rrm.lua protects the RF/WLAN
// database for the entire business operation. All configuration writers go
// through this boundary, including imports and inherited group profiles.
func (m *Manager) persistConfigLocked(next Config, source managementWrite) (err error) {
	return m.persistConfigCommitLocked(next, source, nil)
}

// commit runs after all validation and normalization, before publishing the
// new configuration or waking workers. Restore uses this boundary to commit
// its inventory and configuration together through a recoverable journal.
func (m *Manager) persistConfigCommitLocked(next Config, source managementWrite, commit func(Config) error) (err error) {
	if err := m.checkConfigurationRestore(); err != nil {
		return err
	}
	priorVersion := m.config.Version
	if source != managementRestore {
		next.APManagementDB = cloneMap(m.config.APManagementDB)
		next.APRegionDB = cloneMap(m.config.APRegionDB)
		next.RegionRadios = append([]RegionRadioState(nil), m.config.RegionRadios...)
	}
	defer func() {
		m.event("configuration.persist", "source", source, "previous_version", priorVersion, "requested_version", next.Version, "stored_version", m.config.Version, "interface", next.Interface, "services", len(next.Services), "radios", len(next.Radios), "policy", mobilityPolicyVersion(next), "configured_mode", configuredMobilityMode(next), "actual_mode", actualMobilityMode(next), "error", eventError(err))
	}()
	next = m.prepareMeshGlobalSwitchLocked(next, source)
	if source != managementRestore {
		next = prepareMulticastGlobalUpdate(m.config, next)
	}
	if err := validateConfig(next); err != nil {
		return err
	}
	if next.APLog != nil {
		log := effectiveAPLog(next)
		next.APLog = &log
	}
	next, inventory, err := m.prepareRadioFrequenciesLocked(next, source)
	if err != nil {
		return err
	}
	previousInventory := m.known
	m.known = inventory
	published := false
	defer func() {
		if !published {
			m.known = previousInventory
		}
	}()
	next = m.prepareV4ModeSelectionLocked(next, source)
	if source != managementRestore {
		next = retainMeshRadioState(m.config, next, m.known)
	}
	priorKey := wirelessConfigKey(m.config)
	wirelessChanged := wirelessConfigKey(next) != priorKey
	channels := m.highPerformance.Channels
	// Client labels, AP names and program budgets must not expand every
	// AP's RF inheritance just to discover that no radio input changed.
	if wirelessChanged || source == managementRestore {
		next, channels = m.prepareHighPerformanceLocked(next, source)
		if err := validateConfig(next); err != nil {
			return err
		}
		wirelessChanged = wirelessConfigKey(next) != priorKey
	}
	if err := m.validateResourceUsage(next); err != nil {
		return err
	}
	if err := m.validateConfigForAPs(next); err != nil {
		return err
	}
	next, runtimeRFChanged := m.prepareRegionRFEditsLocked(next)
	dispatchChanged := configurationDispatchKey(next) != configurationDispatchKey(m.config)
	rateDatabaseChanged := !reflect.DeepEqual(next.Rates, m.config.Rates)
	if source != managementRRM && source != managementAPEvent && (wirelessChanged || runtimeRFChanged || len(next.linkedRFEdits) != 0) {
		for _, job := range m.rrmJobs {
			switch job.State {
			case "preparing", "collecting", "planning", "applying":
				return fmt.Errorf("无线优化正在运行，请完成后修改射频或无线服务")
			}
		}
	}
	linkedRFEdits := next.linkedRFEdits
	next.linkedRFEdits = nil
	if commit == nil {
		commit = func(cfg Config) error { return atomicJSON(m.path, cfg) }
	}
	if source != managementRestore && source != managementTelnetAction {
		m.prepareAPManagementDBLocked(&next)
		m.seedRegionDBLocked(&next)
	}
	if err := commit(next); err != nil {
		return err
	}
	resourcesChanged := controllercfg.Effective(next.Resources) != controllercfg.Effective(m.config.Resources)
	if wirelessChanged {
		m.resetRoamingRadiosLocked(m.config, next)
	}
	previousMode := actualMobilityMode(m.config)
	previousManagement := m.config
	v4Transition := usesV4Modes(m.config) || usesV4Modes(next)
	oldAuto := m.config.Mesh != nil && m.config.Mesh.AutoAdd
	newAuto := next.Mesh != nil && next.Mesh.AutoAdd
	if oldAuto != newAuto {
		m.engine.CancelMeshTemporaryRoaming()
	}
	if source == managementRestore || source != managementMesh && m.config.Mesh != nil && (next.Mesh == nil || m.config.Mesh.Enabled && !next.Mesh.Enabled) {
		m.stopMeshDiscoveryLocked(context.Background(), false)
	}
	next.meshInventory = m.known
	m.noteMulticastChangeLocked(m.config, next)
	m.noteMulticastParameterChangeLocked(m.config, next)
	m.collectWLANPacketChangesLocked(m.config, next)
	next.multicastOperation = ""
	// Published DB state is not an old worker snapshot. Live native DB
	// callbacks must not inherit the editor's pre-save dispatch generation.
	next.dispatchSnapshot, next.dispatchGeneration = false, 0
	m.syncAPTraversalLocked(m.config, false)
	m.config = next
	if source == managementRestore {
		m.telnetRuntime = nil
		m.ledStates = nil
		m.wakeLEDTimersLocked()
	}
	m.syncAPTraversalLocked(next, source == managementRestore)
	published = true
	m.highPerformance.Channels = channels
	if previousMode != actualMobilityMode(next) || source == managementRestore {
		m.highPerformance.resetCollection()
		m.highPerformance.State = ""
		m.highPerformance.PendingScan = actualMobilityMode(next) == 1 && source != managementRestore
	}
	if wirelessChanged {
		m.wakeWorkingChannels()
	}
	if dispatchChanged {
		m.configurationGeneration++
		for id := range m.known {
			m.invalidateMasterPolicyLocked(id)
			delete(m.settling, id)
			delete(m.settled, id)
		}
		m.wakeConfiguration()
	}
	if rateDatabaseChanged && !dispatchChanged {
		// A rate DB write wakes its status observer, but cannot revoke an
		// already accepted RF producer or turn it into another OFF/ON.
		m.wakeConfiguration()
	}
	if runtimeRFChanged && !dispatchChanged {
		// Repeating durable RF input can still overwrite a RAM-only region
		// result. Wake its producer without replaying unrelated master work.
		m.wakeConfiguration()
	}
	m.publishLinkedRFEditsLocked(linkedRFEdits)
	if source != managementRestore && source != managementTelnetAction {
		m.submitAPManagementEditsLocked(previousManagement)
		if !reflect.DeepEqual(previousManagement.APManagementDB, m.config.APManagementDB) || !reflect.DeepEqual(previousManagement.APRegionDB, m.config.APRegionDB) || !reflect.DeepEqual(previousManagement.RegionRadios, m.config.RegionRadios) || !reflect.DeepEqual(previousManagement.Radios, m.config.Radios) {
			// Native cfg_set commits memory before its asynchronous SQL writer.
			// A storage failure cannot revoke an accepted packet or DB callback.
			if err := atomicJSON(m.path, m.config); err != nil {
				m.event("ap.configuration_db_persist_failed", "error", err.Error())
			}
		}
		next = m.config // Native region callbacks may have written RF DB rows.
	}
	if source != managementRestore && previousMode != actualMobilityMode(next) && v4Transition {
		m.broadcastModeChangeLocked()
		if actualMobilityMode(next) == 1 {
			// check_cur_wireless_network_mode enters ACS immediately after
			// the two native traversals, including their per-AP failures.
			if err := m.startHighPerformanceACSLocked(time.Now()); err != nil {
				m.event("acs.mode_entry_failed", "error", err.Error())
			}
		}
	}
	// Logical DB unbinds do not wait for a recipient, packet ACK or marker.
	// Config is already durable; a failed ledger write is retried by workers
	// and startup using that config, retaining the old transport ownership.
	if err := m.prepareKnownWLANUnbindsLocked(next); err != nil {
		m.event("wlan.unbind_persist_failed", "error", err.Error())
		m.wakeConfiguration()
	}
	if source == managementRestore {
		m.checksumSources = nil
	}
	if resourcesChanged {
		m.applyControllerResources()
	}
	return nil
}

// This identity covers AP control inputs, including roaming/reporting options
// omitted from wirelessConfigKey's RRM guard. Controller-only labels, budgets,
// and future RRM schedules must not interrupt an in-flight RF operation.
func configurationDispatchKey(cfg Config) string {
	cfg.APManagementDB = nil
	cfg.APRegionDB, cfg.RegionRadios = nil, nil
	cfg.APLog, cfg.Telnet, cfg.APProxy = nil, nil, nil
	cfg.APDefaults = cloneOptions(cfg.APDefaults)
	cfg.APDefaults.TelnetEnabled = nil
	cfg.APDefaults.USB = nil
	cfg.APDefaults.LED, cfg.APDefaults.LEDSchedule, cfg.APDefaults.LEDTimer = nil, nil, nil
	cfg.APDefaults.NativeLEDValue = nil
	cfg.APDefaults = clearAPManagementBlock(cfg.APDefaults)
	cfg.Services = wlanPolicyServices(cfg.Services)
	cfg.Version, cfg.Resources, cfg.RRM = 0, nil, nil
	cfg.ClientLabels, cfg.ReportedClientNames, cfg.Labels = nil, nil, nil
	cfg.Rates = nil // ac_rate SET has no AP dispatch/callback of its own.
	if cfg.Mobility != nil {
		p := *cfg.Mobility
		// Explicit modes ignore the stored automatic-state byte; writers
		// normalize it even on label edits without changing AP behavior.
		p.CurrentMode = actualMobilityMode(cfg)
		// These fields feed startup-only stats_db_ctl_rssi_update. The
		// live ac_roam JCS callback does not update that statistics cache.
		p.Default.Statistics, p.Default.StatisticsInterval = false, 0
		p.Roaming = append([]RoamRule(nil), p.Roaming...)
		for i := range p.Roaming {
			p.Roaming[i].Settings.Statistics, p.Roaming[i].Settings.StatisticsInterval = false, 0
		}
		cfg.Mobility = &p
	}
	profiles := cfg.APProfiles
	cfg.APProfiles = nil
	for _, p := range profiles {
		p.Name, p.Location, p.InitialTemplate = "", "", ""
		p.Options = cloneOptions(p.Options)
		p.Options.TelnetEnabled = nil
		p.Options.USB = nil
		p.Options.LED, p.Options.LEDSchedule, p.Options.LEDTimer = nil, nil, nil
		p.Options.NativeLEDValue = nil
		p.Options = clearAPManagementBlock(p.Options)
		if p.Group != "" || p.Template != "" || !reflect.DeepEqual(p.Options, APOptions{}) {
			cfg.APProfiles = append(cfg.APProfiles, p)
		}
	}
	cfg.Groups = append([]APGroup(nil), cfg.Groups...)
	for i := range cfg.Groups {
		cfg.Groups[i].Name = ""
		cfg.Groups[i].Options = cloneOptions(cfg.Groups[i].Options)
		cfg.Groups[i].Options.TelnetEnabled = nil
		cfg.Groups[i].Options.USB = nil
		cfg.Groups[i].Options.LED, cfg.Groups[i].Options.LEDSchedule, cfg.Groups[i].Options.LEDTimer = nil, nil, nil
		cfg.Groups[i].Options.NativeLEDValue = nil
		cfg.Groups[i].Options = clearAPManagementBlock(cfg.Groups[i].Options)
	}
	cfg.Templates = append([]APTemplate(nil), cfg.Templates...)
	for i := range cfg.Templates {
		cfg.Templates[i].Name = ""
		cfg.Templates[i].Options = cloneOptions(cfg.Templates[i].Options)
		cfg.Templates[i].Options.TelnetEnabled = nil
		cfg.Templates[i].Options.USB = nil
		cfg.Templates[i].Options.LED, cfg.Templates[i].Options.LEDSchedule, cfg.Templates[i].Options.LEDTimer = nil, nil, nil
		cfg.Templates[i].Options.NativeLEDValue = nil
		cfg.Templates[i].Options = clearAPManagementBlock(cfg.Templates[i].Options)
		cfg.Templates[i].WLANBindings = nil // Creation-only DB rows do not change existing APs.
	}
	return configurationKey(cfg, time.Time{})
}

// Configuration revision also changes for labels and unrelated AP settings.
// Such writes must not cancel an RF operation. Include inherited radio
// profiles and memberships: changing them can change effective RF/WLAN state.
func wirelessConfigKey(cfg Config) string {
	cfg.Services = append([]Service(nil), cfg.Services...)
	for i := range cfg.Services {
		cfg.Services[i] = wlanPacketPolicyService(cfg.Services[i])
	}
	type rfOptions struct {
		Radios []RadioSetting
		Mode   *APRFMode
		Region *uint8
	}
	rf := func(o APOptions) rfOptions {
		// Empty RF lists disappear in the HTTP/storage representation.
		// They must have the same identity as nil, so a name/Echo edit
		// cannot become a spurious RF change during an active RRM job.
		radios := o.Radios
		if len(radios) == 0 {
			radios = nil
		}
		return rfOptions{radios, o.RFMode, o.RegionCode}
	}
	type profile struct {
		AP, Group, Template string
		RF                  rfOptions
	}
	type group struct {
		ID string
		RF rfOptions
	}
	profiles := []profile{}
	groups, templates := []group{}, []group{}
	for _, p := range cfg.APProfiles {
		options := rf(p.Options)
		if p.Group != "" || p.Template != "" || !reflect.DeepEqual(options, rfOptions{}) {
			profiles = append(profiles, profile{p.AP, p.Group, p.Template, options})
		}
	}
	for _, g := range cfg.Groups {
		groups = append(groups, group{g.ID, rf(g.Options)})
	}
	for _, t := range cfg.Templates {
		templates = append(templates, group{t.ID, rf(t.Options)})
	}
	return configurationKey(struct {
		Policy            string
		Mode              int
		MeshBackhaul      uint8
		MeshRF            []MeshRadioState
		Services          []Service
		Radios            []RadioSetting
		Defaults          rfOptions
		Profiles          []profile
		Groups, Templates []group
		EDCARules         []EDCARule
		EDCAState         map[string]EDCABindingState
	}{mobilityPolicyVersion(cfg), actualMobilityMode(cfg), meshBackhaulMode(cfg.Mesh), cfg.MeshRadioState, wlanPolicyServices(cfg.Services), cfg.Radios, rf(cfg.APDefaults), profiles, groups, templates, cfg.EDCARules, cfg.EDCAState}, time.Time{})
}

// Join validation needs the newly accepted model metadata, before OnAPState
// publishes the new session. Keep observation/revision publication separate.
// m.mu is held across this temporary validation view and the durable save.
func (m *Manager) saveAPJoinConfig(next Config, ap cweng.APStatus) error {
	old, exists := m.known[ap.ID]
	m.known[ap.ID] = ap
	defer func() {
		if exists {
			m.known[ap.ID] = old
		} else {
			delete(m.known, ap.ID)
		}
	}()
	return m.saveAPEventConfig(next)
}

// Lifecycle facts are not Web writes. Original Join still performs automatic
// group assignment. RRM's frozen measurement participants remain unchanged;
// refresh the config guard after the mutation instead of aborting the job.
func (m *Manager) saveAPEventConfig(next Config) error {
	if err := m.saveManagementFrom(next, managementAPEvent); err != nil {
		return err
	}
	key := wirelessConfigKey(m.config)
	for id, job := range m.rrmJobs {
		switch job.State {
		case "preparing", "collecting", "planning":
			job.BaseSignature = key
		case "applying":
			job.AppliedSignature = key
		default:
			continue
		}
		m.rrmJobs[id] = job
	}
	return m.saveRRMJobs()
}
