// Package admin is the standalone Go controller's local management interface.
package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"uacgo/capwap"
	"uacgo/controllercfg"
	"uacgo/cweng"
	"uacgo/dhcpserver"
	"uacgo/mobility"
	"unicode/utf8"
)

//go:embed assets/*
var assets embed.FS

type Service struct {
	NativeWLAN         *NativeWLANState `json:"native_wlan_state,omitempty"`
	MulticastOperation string           `json:"multicast_operation,omitempty"` // Request intent; cleared before storage.

	BindingRefreshPending []WLANRefreshTarget `json:"binding_refresh_pending,omitempty"`
	APBindings            []ServiceAPBinding  `json:"ap_bindings,omitempty"`
	BindingsExplicit      bool                `json:"bindings_explicit,omitempty"`
	AutoBindFrequencies   *uint16             `json:"auto_bind_frequencies,omitempty"`
	Groups                []string            `json:"groups,omitempty"`
	Deleting              bool                `json:"deleting,omitempty"`
	Bindings              []ServiceBinding    `json:"bindings,omitempty"`
	Options               *WirelessOptions    `json:"options,omitempty"`
	ID                    string              `json:"id"`
	WLAN                  uint8               `json:"wlan_id"`
	SSID                  string              `json:"ssid"`
	Security              string              `json:"security"`
	Passphrase            string              `json:"passphrase,omitempty"`
	HasPassword           bool                `json:"has_password,omitempty"`
	Enabled               bool                `json:"enabled"`
	Hidden                bool                `json:"hidden"`
	Radios                RadioList           `json:"radios"`
	APs                   []string            `json:"aps"`
}
type RadioList []uint8

func (r RadioList) MarshalJSON() ([]byte, error) {
	v := make([]int, len(r))
	for i, x := range r {
		v[i] = int(x)
	}
	return json.Marshal(v)
}

type Config struct {
	APRegionDB        map[string]APRegionRecord `json:"native_ap_regions,omitempty"`
	RegionRadios      []RegionRadioState        `json:"-"` // Region RF common writes are RAM-only, unlike AP region SQL.
	regionRFSkipAP    string
	regionRFEdits     map[radioSlot]regionRFEdit    // One-shot RF editor writes, never serialized policy.
	linkedRFEdits     map[radioSlot]bool            // Native peer writes, including unchanged records.
	APManagementDB    map[string]APManagementRecord `json:"native_ap_management,omitempty"`
	APLog             *APLogConfig                  `json:"ap_log,omitempty"`
	Telnet            *APTelnetConfig               `json:"ap_telnet,omitempty"`
	APProxy           *APProxyConfig                `json:"ap_proxy,omitempty"`
	NativeIPAllocator *NativeIPAllocator            `json:"native_ip_allocator,omitempty"`

	dispatchGeneration  uint64
	multicastOperation  string // native global callback selector, not persisted policy
	dispatchSnapshot    bool
	meshInventory       map[string]cweng.APStatus
	meshRFHold          []MeshRadioState            // accepted detach facts pending durable storage
	Resources           *controllercfg.Resources    `json:"controller_resources,omitempty"`
	EDCARules           []EDCARule                  `json:"edca_rules"`
	EDCAState           map[string]EDCABindingState `json:"edca_state,omitempty"`
	ReportedClientNames map[string]string           `json:"reported_client_names,omitempty"`
	Mesh                *MeshConfig                 `json:"mesh,omitempty"`
	MeshRadioState      []MeshRadioState            `json:"mesh_radio_state,omitempty"`
	Storm               *StormConfig                `json:"storm,omitempty"`
	Protection          *ProtectionConfig           `json:"protection,omitempty"`
	RRM                 []RRMRule                   `json:"rrm"`
	MulticastGroups     []MulticastGroup            `json:"multicast_groups"`
	Multicast           *MulticastOptions           `json:"multicast,omitempty"` // native apmng_wserv.igmp_settings
	Mobility            *MobilityConfig             `json:"mobility,omitempty"`
	Rates               *RatePolicy                 `json:"rates,omitempty"`
	RetiredAPs          []string                    `json:"retired_aps"`
	ClientLabels        map[string]ClientLabel      `json:"client_labels"`
	APDefaults          APOptions                   `json:"ap_defaults"`
	APProfiles          []APProfile                 `json:"ap_profiles"`
	Groups              []APGroup                   `json:"groups"`
	Templates           []APTemplate                `json:"templates"`
	BandNavigation      *BandNavigation             `json:"band_navigation,omitempty"`
	VLANPools           []VLANPool                  `json:"vlan_pools"`
	Radios              []RadioSetting              `json:"radios"`
	Interface           string                      `json:"interface"`
	Version             uint64                      `json:"version"`
	Services            []Service                   `json:"services"`
	Labels              map[string]string           `json:"labels,omitempty"` // migration input only
}
type ApplyStatus struct {
	EffectiveEnabled *bool     `json:"effective_enabled,omitempty"`
	Reason           string    `json:"reason,omitempty"`
	AP               string    `json:"ap_id"`
	Service          string    `json:"service_id"`
	State            string    `json:"state"`
	Error            string    `json:"error,omitempty"`
	At               time.Time `json:"at"`
}
type Manager struct {
	inventoryMu             sync.Mutex
	identities              map[string]apIdentity
	apRemovals              map[string]time.Time
	dhcp                    *dhcpserver.Runtime
	eventSequence           uint64
	diagnostics             diagnosticState
	highPerformance         highPerformanceState
	meshJobs                map[string]MeshJob
	meshCredentialVersions  map[string]string
	meshBackhaulVersions    map[string]string
	meshPasswordVersions    map[string]string
	meshWANStatus           uint8
	meshWANSequence         uint64
	meshWANDispatched       map[string]meshWANDispatch
	meshDiscovery           meshDiscoveryState
	meshMasterSnapshots     map[string]meshMasterSnapshot
	meshEditSequence        uint64
	history                 WirelessHistory
	historySamples          map[string]time.Time
	historyClientSamples    map[string]time.Time
	historyExpiry           time.Time
	historySaved            time.Time
	historyDirty            bool
	clientHistoryCursor     uint64
	upgrades                upgradeCatalog
	upgradeActive           map[string]*upgradeRuntime
	ndpMAC                  [6]byte
	rrmWake                 chan struct{}
	workingChannelWake      chan struct{}
	configurationWake       chan struct{}
	checksumWake            chan struct{}
	checksumTimers          map[string]*configurationChecksumTimer
	radioFlights            map[radioSlot]*radioSubmission
	radioMasters            map[string]*radioMasterEvent
	radioOperations         map[radioSlot]*radioOperation
	runtimeControls         map[string]*runtimeControlSubmission
	apTraversal             *apTraversal
	modeBroadcast           *modeBroadcast
	proxySettings           *APProxyConfig
	proxyJobs               []proxyNotification
	proxySending            bool
	telnetRuntime           map[string]bool // Native DB206 before SQL acceptance (offline/failed actions); not editable config.
	ledStates               map[string]*apLEDState
	ledWake                 chan struct{}
	runtimeMasterResync     map[string]time.Time
	runtimeMasterSerial     map[string]uint64
	statisticsDB            *capwap.PrivStatisticsControl
	checksumRequests        map[string]time.Time
	checksumDirect          map[string]time.Time
	checksumSources         map[string]*nativeChecksumDatabaseSnapshot
	rrmRuns                 map[string]*rrmRun
	rrmJobs                 map[string]RRMJob
	roamJobs                map[string][]*roamJob
	roamHistory             []RoamDecision
	roamSequence            uint64
	balance                 mobility.Balance
	pmkTransitions          map[[6]byte]uint64
	pmks                    mobility.PMKCache
	stationStatistics       mobility.StationDB
	bssidLocations          map[[6]byte]bssidLocation
	vapFacts                map[vapSlot]vapFact
	roamingRadioReset       map[radioSlot]bool
	clientRefresh           map[string]time.Time
	policyOwners            map[string]map[string]bool
	multicastChanges        map[string]multicastChange
	multicastEvents         []*multicastEvent
	multicastEventID        uint64
	multicastGroupFlights   map[string]*multicastGroupDelivery
	multicastParamChanges   map[string]multicastChange
	operations              map[string]APOperation
	pendingDeletes          map[string]map[uint8]map[uint8]bool
	wlanDeleteEpochs        map[string]wlanDeleteEpoch
	wlanPackets             map[string]*wlanPacketState
	settling                map[string]commitSettlement
	batchRevision           map[string]uint64
	settledVersions         map[string]uint64
	settled                 map[string]string
	assignments             WLANAssignments
	mu                      sync.Mutex
	engine                  *cweng.Engine
	clients                 *cweng.ClientTable
	path                    string
	config                  Config
	known                   map[string]cweng.APStatus
	wlanCAPEvents           map[string]bool // accepted CAP changes awaiting a successful config write
	meshRFFreeze            map[string][]MeshRadioState
	apStateRevisions        map[string]uint64
	masterPolicyGenerations map[string]uint64
	meshLocalEdits          map[string]uint64
	regionMeshOrder         *regionMeshOrder
	configurationGeneration uint64
	masterReplayVersions    map[string]string
	applied                 map[string]string
	status                  map[string]ApplyStatus
	owned                   map[string]map[uint8]map[uint8]bool
}

func New(engine *cweng.Engine, clients *cweng.ClientTable, dataDir string) (*Manager, error) {
	if err := recoverConfigurationRestore(dataDir); err != nil {
		return nil, err
	}
	m := &Manager{engine: engine, clients: clients, path: filepath.Join(dataDir, "controller.json"), known: map[string]cweng.APStatus{}, applied: map[string]string{}, status: map[string]ApplyStatus{}, owned: map[string]map[uint8]map[uint8]bool{}, meshWANStatus: 2}
	m.ledWake = make(chan struct{}, 1)
	m.assignments = WLANAssignments{}
	m.pendingDeletes = map[string]map[uint8]map[uint8]bool{}
	m.settling = map[string]commitSettlement{}
	m.batchRevision = map[string]uint64{}
	m.settled = map[string]string{}
	m.settledVersions = map[string]uint64{}
	m.operations = map[string]APOperation{}
	m.policyOwners = map[string]map[string]bool{}
	m.config = Config{Services: []Service{}}
	b, err := os.ReadFile(m.path)
	if err == nil {
		if err = json.Unmarshal(b, &m.config); err != nil {
			return nil, err
		}
		restoreNativeAXState(&m.config)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	radioRestored := restoreNativeRFConfig(&m.config)
	if err := restoreNativeIPState(&m.config); err != nil {
		return nil, err
	}
	wlanRestored, err := restoreNativeWLANConfig(&m.config)
	if err != nil {
		return nil, err
	}
	if err := engine.UseConfigChecksumStore(filepath.Join(dataDir, "config-checksums.json")); err != nil {
		return nil, err
	}
	engine.OnConfigurationResync = m.resyncConfiguration
	engine.OnMasterChecksum = m.initializeConfigurationMaster
	engine.OnMaster = m.masterTimeSyncNeeded
	namesMigrated := migrateAPNames(&m.config)
	if b, err = os.ReadFile(filepath.Join(dataDir, "known-aps.json")); err == nil {
		_ = json.Unmarshal(b, &m.known)
		// Saved observations aren't active AP sessions after controller startup.
		for id, ap := range m.known {
			ap.Online = false
			ap.State = "OFFLINE"
			// mesh_db_init rebuilds PAP=CAP from AP-manager inventory;
			// a saved telemetry topology is not a persistent Mesh DB.
			ap.MeshPAP, ap.MeshPAPKnown, ap.MeshPAPVersion = "", false, 0
			m.known[id] = ap
		}
	}
	if err := m.loadAPIdentities(); err != nil {
		return nil, err
	}
	for id, row := range m.identities {
		ap, ok := m.known[id]
		if !ok || row.FirmwareID == "" && row.VapParent == "" {
			continue
		}
		ap.FirmwareID = row.FirmwareID
		ap.BlockedFirmware = append([]string(nil), row.BlockedFirmware...)
		if row.VapParent != "" {
			ap.VapParent = row.VapParent
			ap.MeshPAP, ap.MeshPAPKnown = row.VapParent, true
		}
		m.known[id] = ap
	}
	removedInventory, err := m.recoverAPRemovals()
	if err != nil {
		return nil, err
	}
	m.restoreHDAPIdentities()
	meshStoredSwitchesChanged := m.initializeStoredMeshSwitches()
	engine.UseStore(m)
	engine.OnDiscoveryAP = m.registerDiscoveryAP
	var restoredAPs []cweng.APStatus
	m.syncAPTraversalLocked(m.config, true)
	// Native mesh_db_init traverses AP groups twice: CAPs first, then
	// REs. Preserve that insertion order when rebuilding the Mesh DB.
	for _, caps := range []bool{true, false} {
		for _, group := range m.apTraversal.Groups {
			for _, id := range m.apTraversal.Members[group] {
				ap := m.known[id]
				role := roamingRole(ap)
				if (role >= 1 && role <= 3) == caps {
					restoredAPs = append(restoredAPs, ap)
				}
			}
		}
	}
	engine.RestoreMeshInventory(restoredAPs)
	m.config.meshInventory = m.known
	if _, err := os.Stat(filepath.Join(dataDir, "wlan-state.json")); err == nil {
		if err := m.loadWLANState(); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	} else {
		if b, err := os.ReadFile(filepath.Join(dataDir, "owned-wlans.json")); err == nil {
			if err = json.Unmarshal(b, &m.owned); err != nil {
				return nil, err
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		migrationNeeded := true
		if b, err := os.ReadFile(filepath.Join(dataDir, "wlan-assignments.json")); err == nil {
			migrationNeeded = false
			if err = json.Unmarshal(b, &m.assignments); err != nil {
				return nil, err
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		// Migrate only the legacy format; subsequent assignments are per AP/radio.
		if migrationNeeded {
			for ap, wlans := range m.owned {
				for _, s := range m.config.Services {
					for radio, owned := range wlans[s.WLAN] {
						if !owned {
							continue
						}
						if m.assignments[ap] == nil {
							m.assignments[ap] = map[string]map[uint8]uint8{}
						}
						if m.assignments[ap][s.ID] == nil {
							m.assignments[ap][s.ID] = map[uint8]uint8{}
						}
						if m.assignments[ap][s.ID][radio] == 0 {
							m.assignments[ap][s.ID][radio] = s.WLAN
						}
					}
				}
			}
		}
	}
	if err := m.validateWLANState(); err != nil {
		return nil, err
	}
	if err := m.prepareKnownWLANUnbindsLocked(m.config); err != nil {
		return nil, err
	}
	if err := m.loadOperations(); err != nil {
		return nil, err
	}
	if err := m.loadPolicyOwners(); err != nil {
		return nil, err
	}
	if err := m.loadRRMJobs(); err != nil {
		return nil, err
	}
	if err := m.loadMeshJobs(); err != nil {
		return nil, err
	}
	if err := m.loadControllerIdentity(); err != nil {
		return nil, err
	}
	if err := m.loadHistory(); err != nil {
		return nil, err
	}
	if err := m.loadUpgrades(); err != nil {
		return nil, err
	}
	clients.ResolveService = m.resolveClientService
	engine.ActiveStationCount = func() int { return len(clients.All()) }
	engine.OnMeshEnable = m.observeMeshEnabled
	engine.OnLEDStatus = m.observeLEDEcho
	clients.AllowAssociation = m.ledAssociationAllowed
	engine.APAccount = func(id string) *capwap.PrivApUser {
		m.mu.Lock()
		defer m.mu.Unlock()
		ap := m.known[id]
		ap.ID = id
		o, err := effectiveAPOptions(m.config, ap)
		if err != nil || o.LegacyAccount == nil {
			return nil
		}
		var account capwap.PrivApUser
		copy(account.Username[:], o.LegacyAccount.Username)
		copy(account.Password[:], o.LegacyAccount.Password)
		return &account
	}
	engine.APConfigTimers = func(ap cweng.APStatus) (uint8, uint32) {
		m.mu.Lock()
		defer m.mu.Unlock()
		echo, miss := uint8(20), uint32(5)
		if o, err := effectiveAPOptions(m.config, ap); err == nil {
			if o.EchoSeconds != nil {
				echo = *o.EchoSeconds
			}
			if o.EchoMisses != nil {
				miss = *o.EchoMisses
			}
		}
		return echo, miss
	}
	engine.V4BalanceEnabled = m.balanceEnabled
	clients.ResolveServiceVLAN = m.resolveServiceVLAN
	m.rrmWake = make(chan struct{}, 1)
	m.workingChannelWake = make(chan struct{}, 1)
	m.configurationWake = make(chan struct{}, 1)
	m.checksumWake = make(chan struct{}, 1)
	m.balance.Start(time.Now())
	if m.eventsEnabled() {
		m.balance.Observe = func(mac mobility.MAC, decision mobility.BalanceDecision) {
			m.event("balance.decision", "client", eventMAC(mac), "decision", decision, "policy", mobilityPolicyVersion(m.config), "config_version", m.config.Version)
		}
	}
	m.pmks.Start(time.Now())
	m.stationStatistics.Start(time.Now())
	clients.OnTransition = m.observePMKTransition
	clients.OnRelease = m.queueStationRelease
	clients.OnDeviceName = m.observeClientName
	engine.RegisterUpdHandlers(m.confirmImage)
	engine.RegisterImageActions(cweng.ImageHooks{
		Join:         m.confirmUpgradeJoin,
		Action:       m.confirmImageAction,
		LargeInfo:    m.confirmLargeInfo,
		SubImageInfo: m.confirmSubInfo,
		Result:       m.confirmImageResult,
	})
	engine.AdmitStation = m.admitStation
	engine.ObserveAssociation = m.observeAssociation
	engine.CheckAssociation = m.checkAssociation
	engine.OnAPState = m.observeAPState
	engine.OnAPJoin = m.registerAPJoin
	engine.ResolveVapParent = m.resolveVapParent
	engine.OnRoamingTrigger = m.queueRoaming
	engine.OnStationDiscovery = m.observeBalanceProbe
	engine.OnStationPMK = m.handlePMK
	engine.OnStationStatistics = m.observeStationStatistics
	engine.OnRSSIStatistics = m.observeRSSIStatistics
	engine.StatisticsControl = m.statisticsControl
	engine.OnAPStatistics = m.observeAPStatistics
	engine.OnAPLog = func(ap string, _ time.Time, log capwap.PrivApLog) {
		m.event("ap.log", "ap", ap, "log", log)
	}
	engine.OnLLDP = func(ap string, _ time.Time, report capwap.PrivLLDPReport) {
		m.event("ap.lldp", "ap", ap, "report", report)
	}
	engine.OnSensorReport = func(ap string, _ time.Time, value uint32) {
		m.event("ap.sensor", "ap", ap, "value", value)
	}
	engine.OnBSSIDLocations = m.observeBSSIDLocations
	engine.OnRRMReport = m.observeRRMReport
	engine.OnChannelScan = m.observeHighPerformanceScan
	engine.OnRadioObservation = m.observeHighPerformanceRadio
	engine.MeshSettings = func(ap cweng.APStatus) (bool, bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.config.Mesh != nil && m.config.Mesh.Enabled, meshPolicyEnabled(m.config.Mesh, ap, m.config)
	}
	engine.MeshAutoSwitch = func() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.config.Mesh != nil && m.config.Mesh.AutoAdd }
	engine.MeshDiscoveryActive = m.meshDiscoveryActive
	engine.OnMeshDiscovery = m.observeMeshDiscovery
	engine.RegisterMeshControl(m.meshConfigure, m.meshAuthorize)
	engine.RegisterWserviceHandlers(nil)
	defaults := mergeOptions(standaloneAPDefaults(), m.config.APDefaults)
	v4Normalized := normalizePersistedV4Config(&m.config)
	automaticInitialized := m.initializeAutomaticMode()
	defaultsChanged := configurationKey(defaults, time.Time{}) != configurationKey(m.config.APDefaults, time.Time{})
	m.config.APDefaults = defaults
	resourcesMissing := m.config.Resources == nil
	if resourcesMissing {
		initial := initialControllerResources(m.config)
		m.config.Resources = &initial
	}
	if len(removedInventory) != 0 {
		// Legacy operation history is loaded later than the removal journal.
		// Do not let its positive member rows resurrect a deleted child.
		m.config = pruneRemovedAPConfig(m.config, removedInventory)
	}
	if err := validateConfig(m.config); err != nil {
		return nil, err
	}
	if err := m.validateResourceUsage(m.config); err != nil {
		return nil, err
	}
	if len(removedInventory) != 0 {
		m.dropRemovedRuntimeLocked(removedInventory)
		if err := m.saveWLANState(); err != nil {
			return nil, err
		}
		if err := atomicJSON(m.policyOwnerPath(), m.policyOwners); err != nil {
			return nil, err
		}
		if err := atomicJSON(m.meshJobsPath(), m.meshJobs); err != nil {
			return nil, err
		}
	}
	if radioRestored || wlanRestored || resourcesMissing || defaultsChanged || namesMigrated || v4Normalized || automaticInitialized || meshStoredSwitchesChanged || len(removedInventory) != 0 {
		if err := atomicJSON(m.path, m.config); err != nil {
			return nil, err
		}
	}
	regionsBefore := len(m.config.APRegionDB)
	m.seedRegionDBLocked(&m.config)
	if len(m.config.APRegionDB) != regionsBefore {
		if err := atomicJSON(m.path, m.config); err != nil {
			return nil, err
		}
	}
	// statisticsDB is initialized lazily on first consumer use. Command startup
	// calls EnsureRuntimeV4Defaults before any AP traffic; this matches
	// wsta_roam_read_config -> wsta_roam_db_init reading the final config.
	m.syncAPTraversalLocked(m.config, true)
	m.syncRegionMeshOrderLocked()
	m.proxySettings = clonePtr(m.config.APProxy) // Native apmngr_init restores this DB once at startup.
	m.applyControllerResources()
	return m, nil
}
func atomicJSON(path string, v any) error {
	return atomicWrite(path, func(w io.Writer) error { return json.NewEncoder(w).Encode(v) })
}

// The callback can stream large state while keeping the same fsync/rename
// transaction used by small configuration documents.
func atomicWrite(path string, write func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".controller-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = f.Chmod(0600); err != nil {
		return err
	}
	if err = write(f); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
func (m *Manager) APs() []cweng.APStatus {
	m.mu.Lock()
	revisions := m.apStateSnapshotLocked()
	m.mu.Unlock()
	live := m.engine.APs()
	m.mu.Lock()
	notifications := m.mergeAPSnapshotLocked(live, revisions)
	out := []cweng.APStatus{}
	for _, v := range m.known {
		v.ProtectionLimits = protectionLimits(v)
		// CAPWAP identity strings can be firmware sample defaults. Keep them
		// observable, but a controller location is metadata owned by the config;
		// an empty imported/cleared location must stay empty.
		v.ReportedName, v.ReportedLocation = v.Name, v.Location
		v.Location = ""
		v.MeshPolicyEnabled = meshPolicyEnabled(m.config.Mesh, v, m.config)
		for _, p := range m.config.APProfiles {
			if p.AP == v.ID {
				if p.Name != "" {
					v.Name = p.Name
				}
				v.Location = p.Location
			}
		}
		out = append(out, v)
	}
	m.mu.Unlock()
	// Table notifications can call back into Manager. Their revision also
	// protects the gap between releasing m.mu and notifying the client DB.
	for _, n := range notifications {
		m.notifyClientAPState(n.AP, n.Revision)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// snapshot evaluates schedules exactly once; HTTP saves replace configuration
// values, and the deep copy isolates nested options from concurrent edits.
func (m *Manager) snapshot() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, _ := json.Marshal(m.config)
	var cfg Config
	_ = json.Unmarshal(b, &cfg)
	// Runtime RF DB writes are absent from Web/storage JSON, but workers
	// must still consume their own immutable snapshot of those bytes.
	cfg.RegionRadios = cloneRegionRadios(m.config.RegionRadios)
	cfg.dispatchGeneration, cfg.dispatchSnapshot = m.configurationGeneration, true
	cfg.meshInventory = make(map[string]cweng.APStatus, len(m.known))
	for id, ap := range m.known {
		cfg.meshInventory[id] = ap
	}
	now := time.Now()
	for i := range cfg.Services {
		cfg.Services[i].Enabled = cfg.Services[i].Enabled && serviceOptions(cfg.Services[i]).Schedule.active(now)
	}
	return cfg
}

func (m *Manager) Run(ctx context.Context) {
	ledDone := make(chan struct{})
	go func() { defer close(ledDone); m.runLEDTimers(ctx) }()
	defer func() { <-ledDone }()
	checksumDone := make(chan struct{})
	go func() { defer close(checksumDone); m.runChecksumTimers(ctx) }()
	defer func() { <-checksumDone }()
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.highPerformance.resetCollection()
		m.highPerformance.State = ""
	}()
	rrmDone := make(chan struct{})
	go func() { defer close(rrmDone); m.runRRM(ctx) }()
	defer func() {
		<-rrmDone
	}()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	meshWANTicker := time.NewTicker(meshWANRefreshInterval)
	defer meshWANTicker.Stop()
	meshDiscoveryTicker := time.NewTicker(time.Second)
	defer meshDiscoveryTicker.Stop()
	m.refreshMeshWAN(ctx)
	// One worker per AP; a stalled AP never serializes all other controllers.
	running := map[string]bool{}
	type completedBatch struct {
		id         string
		generation uint64
	}
	completed := make(chan completedBatch)
	var workers sync.WaitGroup
	launch := func(ap cweng.APStatus, cfg Config) {
		if !ap.ConfigurationActive() || running[ap.ID] {
			return
		}
		batchContext, generation, current := m.configurationBatchContext(cweng.PinAP(ctx, ap), ap, cfg)
		if !current {
			return
		}
		running[ap.ID] = true
		workers.Add(1)
		go func() {
			defer workers.Done()
			m.reconcileAP(batchContext, ap, cfg)
			select {
			case completed <- completedBatch{ap.ID, generation}:
			case <-ctx.Done():
			}
		}()
	}
	defer func() {
		workers.Wait()
		m.captureHistory(m.APs(), time.Now())
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.historyDirty {
			if m.saveHistoryLocked() == nil {
				m.historyDirty = false
			}
		}
	}()
	var lastSave time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-meshWANTicker.C:
			m.refreshMeshWAN(ctx)
		case now := <-meshDiscoveryTicker.C:
			m.tickMeshDiscovery(ctx, now)
		case <-m.workingChannelWake:
			m.syncWorkingChannels(ctx)
		case <-m.configurationWake:
			m.dispatchMulticastEvents(ctx)
			cfg := m.snapshot()
			m.syncWorkingChannels(ctx)
			for _, ap := range m.APs() {
				launch(ap, cfg)
			}
		case batch := <-completed:
			delete(running, batch.id)
			m.mu.Lock()
			replay := m.masterPolicyGenerations[batch.id] != batch.generation
			m.mu.Unlock()
			if replay {
				// A master wake may have been consumed while this AP's old
				// worker was awaiting ACK. Replay now, without a polling delay.
				m.wakeConfiguration()
			}
		case <-ticker.C:
			m.dispatchMulticastEvents(ctx)
			m.clients.Tick(time.Now())
			m.observeOperations()
			m.finishDeletions()
			aps := m.APs()
			m.captureHistory(aps, time.Now())
			m.observeMeshJobs(aps, time.Now())
			m.observeUpgrades(time.Now())
			m.mu.Lock()
			m.balance.Tick(time.Now())
			m.pmks.Tick(time.Now())
			m.stationStatistics.Tick(time.Now())
			m.mu.Unlock()
			m.tickRRM(time.Now())
			m.tickHighPerformance(time.Now())
			m.captureDiagnostics()
			cfg := m.snapshot()
			// The original updates the working-channel bitmap from RD
			// channel/disable/WTP-leave callbacks. The tick also catches
			// schedule changes; live callbacks wake this loop immediately.
			m.syncWorkingChannels(ctx)
			m.mu.Lock()
			if time.Since(lastSave) > 30*time.Second {
				_ = atomicJSON(filepath.Join(filepath.Dir(m.path), "known-aps.json"), m.known)
				lastSave = time.Now()
			}
			m.mu.Unlock()
			for _, ap := range aps {
				launch(ap, cfg)
			}
		}
	}
}

func (m *Manager) reconcileAP(ctx context.Context, ap cweng.APStatus, cfg Config) {
	if !ap.ConfigurationActive() {
		return
	}
	ctx = m.commandContext(ctx, ap, cfg.Version, "configuration_reconcile")
	ctx, generation, currentMaster := m.configurationBatchContext(ctx, ap, cfg)
	if !currentMaster {
		return
	}
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if current, ok := m.known[ap.ID]; ok && current.ConnectedAt != ap.ConnectedAt {
			m.clearAPSessionLocked(ap.ID, ap.ConnectedAt)
		}
	}()

	if m.upgradeStep(ctx, ap, cfg) {
		return
	}
	m.applyPendingMulticastParameters(ctx, ap)
	m.applyPendingMulticastGroups(ctx, ap)
	if m.rrmStep(ctx, ap) {
		// Independent live IGMP producers have already submitted their work.
		return
	}
	if changed, err := m.ensureEDCARules(); err != nil {
		return
	} else if changed {
		cfg = m.snapshot()
	}
	// multi_link's signed-byte callback order: Mesh125, USB123, management121,
	// band/balance100, RD/ARP90, WLAN80, statistics/DHCP/roaming10.
	m.applyMesh(ctx, ap, cfg)
	m.applyUSB(ctx, ap)
	if err := m.applyAPManagement(ctx, ap, cfg); err != nil && ctx.Err() != nil {
		return
	}
	if _, _, current := m.masterPolicyContext(ctx, ap); !current {
		return
	}
	if !m.ensureRadioAXState(ctx, ap) {
		return
	}
	checksumConfig := cfg
	cfg = effectiveRadioConfig(cfg, ap)
	navigation := cfg.BandNavigation
	if navigation != nil && navigation.Enabled {
		m.applyBandNavigation(ctx, ap, navigation)
	}
	m.applyStorm(ctx, ap, cfg)
	m.applyBalance(ctx, ap, cfg)
	if _, _, current := m.masterPolicyContext(ctx, ap); !current {
		return
	}
	m.applyPools(ctx, ap, cfg)
	m.submitMasterRadios(ctx, ap, cfg)
	rrmRadios := m.submitRRMRadioPlan(ctx, ap, cfg, checksumConfig)
	for _, radio := range cfg.Radios {
		if radio.AP == ap.ID && !rrmRadios[radio.Radio] {
			m.reconcileRadio(ctx, ap, radio, cfg)
		}
	}
	m.syncWorkingChannels(ctx)
	m.observeRateDatabase(ctx, ap)
	m.applyProtectionStage(ctx, ap, cfg, false)
	if _, _, current := m.masterPolicyContext(ctx, ap); !current {
		return
	}
	// Native DB unbinds free logical slots before their packet callbacks.
	// Drain retained cache contents before any service can reuse those slots.
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return
	}
	err := m.prepareWLANUnbindsLocked(ap, checksumConfig)
	m.mu.Unlock()
	if err == nil {
		err = m.deleteUnboundWLANs(ctx, ap)
	}
	if err != nil {
		m.mu.Lock()
		if m.masterPolicyCurrentLocked(ap, generation) {
			state := "failed"
			if cweng.IsCommandRejection(err) {
				state = "rejected"
			}
			m.status[ap.ID+"/wlan-deletions"] = ApplyStatus{AP: ap.ID, Service: "wlan-deletions", State: state, Error: err.Error(), At: time.Now()}
		}
		m.mu.Unlock()
		if !cweng.IsCommandRejection(err) {
			return
		}
	}
	m.mu.Lock()
	if err == nil {
		delete(m.status, ap.ID+"/wlan-deletions")
	}
	m.mu.Unlock()
	ctx = m.prepareWLANBatch(ctx, ap, cfg)
	for _, service := range cfg.Services {
		if _, _, current := m.masterPolicyContext(ctx, ap); !current {
			return
		}
		// Effective schedule was evaluated once with the batch snapshot.
		key := ap.ID + "/" + service.ID
		version := serviceVersion(service, ap, cfg)
		m.mu.Lock()
		previous := m.status[key]
		done := m.applied[key] == version && ((previous.State != "failed" && previous.State != "blocked") || time.Since(previous.At) < 30*time.Second) && !m.wlanServicePendingLocked(ap.ID, service.ID)
		m.mu.Unlock()
		if done {
			continue
		}
		target := serviceTargets(service, ap.ID, cfg)
		if !target && !m.ownsService(ap.ID, service.ID) {
			continue
		}
		if !target {
			service.Enabled = false
		}
		if !service.Enabled && !m.ownsService(ap.ID, service.ID) && !(ap.HasCapability(63) && target && !service.Deleting) {
			continue
		}
		state := ApplyStatus{AP: ap.ID, Service: service.ID, State: "applying", At: time.Now()}
		m.mu.Lock()
		if !m.masterPolicyCurrentLocked(ap, generation) {
			m.mu.Unlock()
			return
		}
		m.status[key] = state
		m.mu.Unlock()
		err := m.apply(ctx, ap, service, cfg)
		state.At = time.Now()
		state.State = "acknowledged"
		if err == nil && service.Enabled {
			state.Reason = serviceCapabilityNote(service, ap)
		}
		if err == nil && service.Enabled && len(selectedServiceRadios(service, ap)) == 0 {
			state.State = "not_applicable"
			state.Reason = "此 AP 没有所选频段的可用覆盖射频"
		}
		if err != nil {
			state.State = "failed"
			var failure serviceApplyError
			if errors.As(err, &failure) && !failure.staged {
				state.State = "blocked"
			}
			state.Error = err.Error()
		}
		m.mu.Lock()
		if !m.masterPolicyCurrentLocked(ap, generation) {
			m.mu.Unlock()
			return
		}
		if m.wlanServiceReadyLocked(ap, service.ID, version) {
			result := m.wlanServiceResultLocked(ap, service.ID, version)
			if result.State == "rejected" {
				state.State, state.Error = result.State, result.Error
			} else if err != nil {
				state.State, state.Error = "acknowledged", ""
			}
		}
		m.status[key] = state
		m.applied[key] = version
		m.mu.Unlock()

	}
	m.mu.Lock()
	m.drainWLANPacketStateLocked(ap)
	m.mu.Unlock()
	// AP dms wss_steer_start (5100HC 0x206620, 3006GC 0x1d0b54) only defers
	// startup when bs_enable == 1 && wifi_enable == 0. Sending bs_enable == 0
	// after E(1024) ADD_WLAN ensures wifi_enable == 1 so wlan_bs_enable(ifname, 1)
	// runs on active VAPs while still disabling cross-band steering.
	if navigation != nil && !navigation.Enabled {
		m.applyBandNavigation(ctx, ap, navigation)
	}
	m.applyMulticastGroups(ctx, ap, checksumConfig)
	m.syncWorkingChannels(ctx)
	m.applyReporting(ctx, ap, cfg)
	m.applyProtectionStage(ctx, ap, cfg, true)
	m.applyMobility(ctx, ap, cfg)
	m.applyTelemetry(ctx, ap)
	m.applyMasterTimeSync(ctx, ap)

	// Commit bookkeeping uses the established effective view, while native
	// checksum projection needs the retained, unfiltered database sources.
	m.commitAPWithChecksumConfig(ctx, ap, cfg, checksumConfig)
	if _, _, current := m.masterPolicyContext(ctx, ap); !current {
		return
	}
	if m.configurationSettled(ap, cfg) {
		m.refreshClientFacts(ctx, ap)
	}

}
func wlanElements(s Service, radio uint8) []capwap.Element {
	if !s.Enabled {
		return []capwap.Element{{Type: 0x0403, Value: []byte{radio, s.WLAN}}}
	}
	// V6 successful WLAN trace: 0x33dd01 + 0x0400 + vendor 0x63.
	// Address anchors: _uac_wserv_packet_send_callback 0x006dbd74,
	// cw_80211_add_wlan_assemble 0x0065a5d4, wsrv_new_assemble 0x00695f68.
	add := []byte{radio, s.WLAN, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1}
	if s.Hidden {
		add[18] = 0
	}
	add = append(add, []byte(s.SSID)...)
	o := serviceOptions(s)
	ssid, _ := serviceSSID(s)
	add = append(add[:19], ssid...)
	mode, tail := serviceSecurity(s)
	para := capwap.PrivWsrvParaNew{Header: capwap.PrivWsrvParaFields{A: radio, B: s.WLAN, C: uint16(o.VLAN), D: 100, E: 3, F: boolean(o.Isolate), G: mode}, Tail: tail}

	return []capwap.Element{{Type: 0x0400, Value: add}, {Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x63, []capwap.PrivElementValue{{Type: 0x63, Value: para.AssembleValue()}})}}
}
func (m *Manager) ownsAny(ap string, wlan uint8) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, v := range m.owned[ap][wlan] {
		if v {
			return true
		}
	}
	return false
}
func (m *Manager) apply(ctx context.Context, ap cweng.APStatus, s Service, cfg Config) error {
	if plans, ok := ctx.Value(wlanBatchPlansKey{}).(map[string]wlanServicePlan); ok {
		if plan, exists := plans[s.ID]; exists {
			return m.applyWLANPlan(ctx, ap, plan)
		}
	}
	commands, err := m.prepareWLANCommands(ctx, ap, s, cfg)
	return m.applyWLANPlan(ctx, ap, wlanServicePlan{Commands: commands, Error: err})
}

func validate(s Service) error {
	if !utf8.ValidString(s.SSID) || len([]byte(s.SSID)) < 1 || strings.ContainsAny(s.SSID, "\x00\r\n") {
		return errors.New("SSID 必须为 1–32 字节，不能包含控制字符")
	}
	if !hasString([]string{"open", "wpa-psk", "wpa2-psk", "wpa-wpa2-psk", "wpa2-wpa3-psk"}, s.Security) {
		return errors.New("安全方式无效")
	}
	if strings.HasSuffix(s.Security, "psk") {
		valid := len(s.Passphrase) >= 8 && len(s.Passphrase) <= 63
		if len(s.Passphrase) == 64 {
			_, err := hex.DecodeString(s.Passphrase)
			valid = err == nil
		}
		for _, c := range []byte(s.Passphrase) {
			valid = valid && c >= 32 && c <= 126
		}
		if !valid {
			return errors.New("PSK 密码须为 8–63 个可见 ASCII 字符，或 64 位十六进制密钥")
		}
	}

	if err := validateBindings(s); err != nil {
		return err
	}
	if s.AutoBindFrequencies != nil && *s.AutoBindFrequencies == 0 {
		return errors.New("至少选择一个自动绑定频段")
	}
	if len(s.Radios) == 0 && s.AutoBindFrequencies == nil {
		return errors.New("至少选择一个射频")
	}
	seen := map[uint8]bool{}
	for _, r := range s.Radios {
		if r < 1 || r > 31 || seen[r] {
			return errors.New("射频列表无效")
		}
		seen[r] = true
	}
	return validateWirelessOptions(s)
}
func (m *Manager) saveService(s Service) (Service, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	operation := s.MulticastOperation
	s.MulticastOperation = ""
	if operation != "" && operation != "query" && operation != "snoop" {
		return s, fmt.Errorf("组播操作无效")
	}
	manualOptions := s.Options != nil
	for _, g := range s.Groups {
		found := false
		for _, group := range m.config.Groups {
			found = found || g == group.ID
		}
		if !found {
			return s, fmt.Errorf("无线服务引用不存在的 AP 分组")
		}
	}
	idx := -1
	var previous *Service
	for i, old := range m.config.Services {
		if old.ID == s.ID && s.ID != "" {
			idx = i
			p := old
			previous = &p
			s.BindingRefreshPending = append([]WLANRefreshTarget{}, old.BindingRefreshPending...)
			if old.Deleting {
				return s, errors.New("此服务正在删除，等待设备应答")
			}
			if s.Options == nil {
				s.Options = old.Options
			}
			if s.APBindings == nil {
				s.APBindings = old.APBindings
			}
			s.WLAN = old.WLAN
			if s.Passphrase == "" {
				s.Passphrase = old.Passphrase
			}
			break
		}
	}
	if s.ID != "" && idx < 0 {
		return s, errors.New("无线服务不存在")
	}
	if s.Security == "open" {
		s.Passphrase = ""
	}
	if serviceOptions(s).VLANPool != 0 {
		found := false
		for _, p := range m.config.VLANPools {
			found = found || p.ID == serviceOptions(s).VLANPool && !p.Deleting
		}
		if !found {
			return s, errors.New("VLAN 池不存在或正在删除")
		}
	}
	validation := s
	validation.NativeWLAN = nil // Incoming metadata cannot authorize an invalid UI edit.
	if previous != nil && !manualOptions {
		validation.NativeWLAN = previous.NativeWLAN
	}
	if err := validate(validation); err != nil {
		return s, err
	}
	var err error
	s.NativeWLAN, err = editedNativeWLANState(previous, s)
	if err != nil {
		return s, err
	}
	if idx < 0 {
		s.BindingRefreshPending = nil
		used := map[uint8]bool{}
		for _, v := range m.config.Services {
			used[v.WLAN] = true
		}
		s.WLAN = 0
		for n := 1; n <= 255; n++ {
			i := uint8(n)
			if !used[i] {
				s.WLAN = i
				break
			}
		}

		if s.WLAN == 0 {
			return s, errors.New("无线服务已满")
		}
		id := make([]byte, 8)
		if _, err := rand.Read(id); err != nil {
			return s, err
		}
		s.ID = hex.EncodeToString(id)
	}
	next := m.config
	next.Version++
	next.Services = append([]Service(nil), m.config.Services...)
	if idx < 0 {
		next.Services = append(next.Services, s)
	} else {
		next.Services[idx] = s
	}
	promoteServiceMulticastGlobal(&next, previous, s)
	if operation != "" {
		x := serviceOptions(s).Multicast
		if x == nil {
			return s, fmt.Errorf("组播设置为空")
		}
		global := multicastGlobalFields(*x)
		next.Multicast, next.multicastOperation = &global, operation
	}
	m.refreshServiceWLANsLocked(&next, previous, s.ID)
	if err := m.persistConfigLocked(next, managementUser); err != nil {
		return s, err
	}
	// A committed service refresh releases the old-plan reservations now that
	// the new binding policy is durable. Radio-only edits keep their slots
	// until the reconciliation/DELETE batch.
	if err := m.prepareKnownWLANUnbindsLocked(m.config); err != nil {
		m.event("wlan.unbind_persist_failed", "error", err.Error())
		m.wakeConfiguration()
	}
	for _, saved := range m.config.Services {
		if saved.ID == s.ID {
			return saved, nil
		}
	}
	return s, nil
}
func jsonReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type HTTPOptions struct{ AllowRemote bool }

// Handler keeps local-only access for existing host integrations.
func (m *Manager) Handler() http.Handler { return m.HandlerWithOptions(HTTPOptions{}) }

// Remote access is an explicit deployment choice, shared with listener setup.
// Same-origin write checks apply equally to local and remote deployments.
func (m *Manager) HandlerWithOptions(options HTTPOptions) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/observability", func(w http.ResponseWriter, r *http.Request) {
		var stats any
		level := "off"
		if m.engine != nil {
			stats = m.engine.Events.Stats()
			level = m.engine.Events.Level()
		}
		jsonReply(w, 200, map[string]any{"enabled": m.eventsEnabled(), "level": level, "stats": stats})
	})
	mux.HandleFunc("PUT /api/observability", m.logLevelHTTP)
	m.historyRoutes(mux)
	m.stormRoutes(mux)
	m.protectionScanRoutes(mux)
	m.protectionRoutes(mux)
	m.upgradeRoutes(mux)
	m.managementRoutes(mux)
	m.clientRoutes(mux)
	m.rateRoutes(mux)
	mux.HandleFunc("GET /api/aps/{id}/effective-radios", func(w http.ResponseWriter, r *http.Request) {
		for _, ap := range m.APs() {
			if ap.ID == r.PathValue("id") {
				cfg := effectiveRadioConfig(m.snapshot(), ap)
				rows := []RadioSetting{}
				for _, row := range cfg.Radios {
					if row.AP == ap.ID {
						rows = append(rows, row)
					}
				}
				jsonReply(w, 200, rows)
				return
			}
		}
		jsonReply(w, 404, map[string]string{"error": "AP 未知"})
	})
	mux.HandleFunc("GET /api/aps", func(w http.ResponseWriter, r *http.Request) { jsonReply(w, 200, m.APs()) })
	mux.HandleFunc("POST /api/aps/{id}/refresh", m.refreshAPHTTP)
	mux.HandleFunc("GET /api/aps/{id}/configuration", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		b, err := m.engine.RequestJSON(ctx, r.PathValue("id"), json.RawMessage(`{"method":"get","wireless":{"table":"radio_entry"}}`))
		if err != nil {
			jsonReply(w, 502, map[string]string{"error": err.Error()})
			return
		}
		jsonReply(w, 200, b)
	})
	mux.HandleFunc("GET /api/aps/{id}/reports", func(w http.ResponseWriter, r *http.Request) { jsonReply(w, 200, m.engine.Reports(r.PathValue("id"))) })
	mux.HandleFunc("POST /api/band-navigation", m.bandNavigationHTTP)
	mux.HandleFunc("GET /api/aps/{id}/band-navigation", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		b, err := m.readBandNavigation(ctx, r.PathValue("id"))
		if err != nil {
			jsonReply(w, 502, map[string]string{"error": err.Error()})
			return
		}
		jsonReply(w, 200, b)
	})
	mux.HandleFunc("GET /api/aps/{id}/wireless-capabilities", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		b, err := m.engine.RequestJSON(ctx, r.PathValue("id"), json.RawMessage(`{"method":"get","wireless":{"name":"capability"}}`))
		if err != nil {
			jsonReply(w, 502, map[string]string{"error": err.Error()})
			return
		}
		jsonReply(w, 200, b)
	})
	mux.HandleFunc("GET /api/clients", func(w http.ResponseWriter, r *http.Request) {
		rows := []map[string]any{}
		online := m.engine.OnlineAPs()
		for _, ev := range m.clients.Display() {
			mac := net.HardwareAddr(ev.MAC[:]).String()
			m.mu.Lock()
			label := m.config.ClientLabels[mac]
			if label.Name == "" {
				label.Name = m.config.ReportedClientNames[mac]
			}
			m.mu.Unlock()
			state := ev.State
			if !online[ev.APID] && state != "disconnected" {
				state = "ap_offline"
			}
			rows = append(rows, map[string]any{"vlan_id": ev.VLAN, "ssid": ev.SSID, "service_id": ev.ServiceID, "name": label.Name, "note": label.Note, "mac": mac, "ip": ev.IP, "ipv6": ev.IPv6, "mlo": ev.MLD != nil, "ap_id": ev.APID, "radio_id": ev.RadioID, "wlan_id": ev.WLANID, "state": state, "rssi_dbm": ev.RSSI, "rssi_at": ev.RSSIAt, "native_signal": ev.NativeSignal, "native_rates": ev.NativeRates, "last_seen": ev.Seen, "statistics": ev.Statistics, "connected_at": ev.ConnectedAt, "mlo_links": ev.MLOLinks, "radio_entries": ev.LinkStatus, "device": ev.Device})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i]["mac"].(string) < rows[j]["mac"].(string) })
		jsonReply(w, 200, rows)
	})
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		c := publicManagement(m.config)
		c.Services = append([]Service{}, c.Services...)
		for i := range c.Services {
			c.Services[i] = redactService(c.Services[i])
		}
		states := []ApplyStatus{}
		for _, v := range m.status {
			states = append(states, v)
		}
		jsonReply(w, 200, map[string]any{"config": c, "apply": states, "assignments": m.assignments, "operations": m.operations, "server_time": time.Now(), "timezone": time.Local.String()})
	})
	mux.HandleFunc("POST /api/services", func(w http.ResponseWriter, r *http.Request) {
		var s Service
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&s); err != nil {
			jsonReply(w, 400, map[string]string{"error": "请求格式无效"})
			return
		}
		s, err := m.saveService(s)
		if err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		s = redactService(s)
		jsonReply(w, 202, map[string]any{"status": "saved", "service": s})
	})
	mux.HandleFunc("POST /api/radios", m.saveRadioHTTP)
	m.mobilityRoutes(mux)
	m.highPerformanceRoutes(mux)
	m.meshRoutes(mux)
	m.multicastRoutes(mux)
	m.rrmRoutes(mux)
	m.edcaRoutes(mux)
	m.resourceRoutes(mux)
	m.apDHCPRoutes(mux)
	mux.HandleFunc("POST /api/vlan-pools", m.poolHTTP)
	mux.HandleFunc("DELETE /api/vlan-pools/{id}", m.poolHTTP)
	mux.HandleFunc("GET /api/radios/defaults", m.radioDefaultsHTTP)
	mux.HandleFunc("DELETE /api/services/{id}", m.deleteServiceHTTP)
	mux.HandleFunc("POST /api/aps/{id}/led", m.ledActionHTTP)
	mux.HandleFunc("POST /api/aps/{id}/label", func(w http.ResponseWriter, r *http.Request) {
		var v struct {
			Name string `json:"name"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		if err := decodeManagement(w, r, &v); err != nil {
			jsonReply(w, 400, map[string]string{"error": "名称最多 50 个字符"})
			return
		}
		m.inventoryMu.Lock()
		defer m.inventoryMu.Unlock()
		m.mu.Lock()
		defer m.mu.Unlock()
		next := m.config
		if !m.validAPRenameLocked(next, r.PathValue("id"), v.Name) {
			jsonReply(w, 400, map[string]string{"error": "名称最多 50 个字符，HDAP 后缀需与原设备相同"})
			return
		}
		if err := m.setAPNameLocked(&next, r.PathValue("id"), v.Name); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if err := m.persistConfigLocked(next, managementUser); err != nil {
			jsonReply(w, 500, map[string]string{"error": err.Error()})
			return
		}
		jsonReply(w, 200, map[string]string{"status": "saved"})
	})
	mux.HandleFunc("GET /api/interfaces", func(w http.ResponseWriter, r *http.Request) {
		ifaces, err := net.Interfaces()
		if err != nil {
			jsonReply(w, 500, map[string]string{"error": err.Error()})
			return
		}
		rows := []map[string]any{}
		for _, i := range ifaces {
			addr, _ := i.Addrs()
			ips := []string{}
			for _, a := range addr {
				ips = append(ips, a.String())
			}
			rows = append(rows, map[string]any{"name": i.Name, "addresses": ips, "up": i.Flags&net.FlagUp != 0, "bound": i.Name == m.engine.BoundInterface()})
		}
		jsonReply(w, 200, rows)
	})
	mux.HandleFunc("POST /api/interface", func(w http.ResponseWriter, r *http.Request) {
		var v struct {
			Name string `json:"name"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			jsonReply(w, 400, map[string]string{"error": "请求格式无效"})
			return
		}
		i, err := net.InterfaceByName(v.Name)
		if err != nil || i.Flags&net.FlagLoopback != 0 {
			jsonReply(w, 400, map[string]string{"error": "请选择实际网络接口"})
			return
		}
		addrs, _ := i.Addrs()
		hasIP := false
		for _, a := range addrs {
			ip, _, _ := net.ParseCIDR(a.String())
			if ip.To4() != nil {
				hasIP = true
			}
		}
		if !hasIP {
			jsonReply(w, 400, map[string]string{"error": "所选接口没有 IPv4 地址"})
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		next := m.config
		next.Interface = v.Name
		if err := m.persistConfigLocked(next, managementUser); err != nil {
			jsonReply(w, 500, map[string]string{"error": err.Error()})
			return
		}
		jsonReply(w, 200, map[string]string{"status": "saved", "message": "已保存，程序下次启动生效"})
	})
	sub, _ := fs.Sub(assets, "assets")
	mux.Handle("/", http.FileServer(http.FS(sub)))
	return m.observeHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if !options.AllowRemote && host != "localhost" && !net.ParseIP(host).IsLoopback() {
			jsonReply(w, 403, map[string]string{"error": "管理界面仅允许本机访问"})
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		if r.Method != "GET" && r.Method != "HEAD" {
			if origin := r.Header.Get("Origin"); origin != "" {
				u, e := url.Parse(origin)
				if e != nil || u.Host != r.Host {
					jsonReply(w, 403, map[string]string{"error": "请求来源无效"})
					return
				}
			}
		}
		mux.ServeHTTP(w, r)
	}))
}

func configurationKey(v any, connected time.Time) string {
	if cfg, ok := v.(Config); ok {
		cfg.Services = wlanPolicyServices(cfg.Services)
		v = cfg
	}
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x/%s", sum, connected.Format(time.RFC3339Nano))
}

func hasString(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// mu held. Session-specific failures cannot block a new session, but WLAN
// ownership and deletion intent must survive until the new commit completes.
func (m *Manager) clearAPSessionLocked(ap string, connection time.Time) {
	m.clearMulticastSessionEventsLocked(ap, connection)
	if m.runtimeMasterResync[ap].Equal(connection) {
		delete(m.runtimeMasterResync, ap)
	}
	for key, flight := range m.runtimeControls {
		if flight.AP.ID == ap && flight.AP.ConnectedAt.Equal(connection) {
			delete(m.runtimeControls, key)
		}
	}
	if event := m.radioMasters[ap]; event != nil && event.AP.ConnectedAt.Equal(connection) {
		delete(m.radioMasters, ap)
	}
	for key, flight := range m.radioFlights {
		if key.AP == ap && flight.AP.ConnectedAt.Equal(connection) {
			delete(m.radioFlights, key)
			statusKey := fmt.Sprintf("%s/radio:%d", ap, key.Radio)
			// An accepted async producer may have no applied receipt yet.
			// Do not leave its applying diagnostic after the transport ends,
			// or erase a newer matching-master seed on the replacement session.
			if m.applied[statusKey] == "" || m.applied[statusKey] == flight.Version {
				delete(m.status, statusKey)
			}
		}
	}
	if state := m.wlanPackets[ap]; state != nil && state.Connection.Equal(connection) {
		delete(m.wlanPackets, ap)
	}

	if request, ok := m.checksumDirect[ap]; ok && request.Equal(connection) {
		delete(m.checksumDirect, ap)
	}

	// ACK receipts belong to the old session; Owned tombstones are durable.
	if m.wlanDeleteEpochs[ap].Connection.Equal(connection) {
		delete(m.pendingDeletes, ap)
		delete(m.wlanDeleteEpochs, ap)
	}
	if request, ok := m.checksumRequests[ap]; ok && request.Equal(connection) {
		delete(m.checksumRequests, ap)
	}
	if change, ok := m.multicastChanges[ap]; ok && change.Connection.Equal(connection) {
		delete(m.multicastChanges, ap)
	}
	if flight := m.multicastGroupFlights[ap]; flight != nil && flight.AP.ConnectedAt.Equal(connection) {
		delete(m.multicastGroupFlights, ap)
	}
	if change, ok := m.multicastParamChanges[ap]; ok && change.Connection.Equal(connection) {
		delete(m.multicastParamChanges, ap)
	}
	for key, fact := range m.vapFacts {
		if key.AP == ap && fact.Connection.Equal(connection) {
			delete(m.vapFacts, key)
		}
	}
	for mac, location := range m.bssidLocations {
		if location.AP == ap && location.Connection.Equal(connection) {
			delete(m.bssidLocations, mac)
		}
	}
	if known, ok := m.known[ap]; !ok || known.ConnectedAt == connection {
		for key := range m.roamingRadioReset {
			if key.AP == ap {
				delete(m.roamingRadioReset, key)
			}
		}
		m.balance.ForgetAP(ap)

	}
	suffix := "/" + connection.Format(time.RFC3339Nano)
	for key, value := range m.applied {
		if strings.HasPrefix(key, ap+"/") && strings.HasSuffix(value, suffix) {
			delete(m.applied, key)
			delete(m.status, key)
		}
	}
	if strings.HasSuffix(m.settled[ap], suffix) {
		delete(m.settled, ap)
	}
	if s, ok := m.settling[ap]; ok && s.Connection == connection {
		delete(m.settling, ap)
	}
}
