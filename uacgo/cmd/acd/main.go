// Command acd — the Go reimplementation of the TL-AC100 `uac` CAPWAP daemon.
//
// It loads every firmware-embedded dependency from data/ files:
//
//	identity.json — AC identity (vendor fixture values)
//	apdb.json     — AP capability DB (decrypted /etc/apdb.bin)
//	controller.json — standalone configuration and resource budgets
//
// Usage: acd [-data DIR] [-port 5246] [-iface IP] [-debug]
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"
	"uacgo/admin"
	"uacgo/controllercfg"
	"uacgo/dhcpserver"
	"uacgo/internal/eventlog"
	"uacgo/ouidb"

	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/store"
)

var listenAddr string

func main() {
	dataDir := flag.String("data", "data", "data directory (identity.json, apdb.json, controller.json)")
	port := flag.Int("port", 5246, "UDP control port")
	listen := flag.String("iface", "", "listen address (default all)")
	debug := flag.Bool("debug", false, "verbose engine logs")
	interfaceName := flag.String("interface", "", "bind control traffic to this network interface (broadcast supported)")
	dtlsCert := flag.String("dtls-cert", "", "RSA certificate for the AP DTLS 1.0 compatibility transport")
	dtlsKey := flag.String("dtls-key", "", "matching RSA key")
	eventPath := flag.String("event-log", "", "private structured decision and command log (JSONL)")
	logLevel := flag.String("log-level", "normal", "normal: important events and errors; debug: detailed events and optional wire trace")
	logMax := flag.Int("log-max-mib", 8, "maximum size of each diagnostic log segment")
	logBackups := flag.Int("log-backups", 3, "rotated diagnostic log segments to retain")
	tracePath := flag.String("trace", "", "write private wire and decrypted CAPWAP trace JSONL")
	httpAddress := flag.String("http", "127.0.0.1:8090", "management HTTP listen address")
	httpAllowRemote := flag.Bool("http-allow-remote", false, "explicitly allow management HTTP on a non-loopback address (trusted management networks only)")
	dhcpConfig := flag.String("ap-dhcp", "", "AP DHCP seed JSON; web saves to data/ap-dhcp.json; off forbids this service")
	flag.Parse()
	if *logLevel != "normal" && *logLevel != "debug" {
		log.Fatal("log-level must be normal or debug")
	}
	if *port < 1 || *port > 65535 {
		log.Fatal("port must be between 1 and 65535")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var events *eventlog.Log
	if *eventPath != "" {
		var err error
		events, err = eventlog.Open(*eventPath, int64(*logMax)<<20, *logBackups)
		if err != nil {
			log.Fatal(err)
		}
		defer events.Close()
		if err := events.SetLevel(*logLevel); err != nil {
			log.Fatal(err)
		}
		events.Event("controller.start", "data_dir", *dataDir, "http", *httpAddress, "control_port", *port)
	}
	if *interfaceName == "" {
		var saved struct {
			Interface string `json:"interface"`
		}
		if b, err := os.ReadFile(*dataDir + "/controller.json"); err == nil && json.Unmarshal(b, &saved) == nil {
			*interfaceName = saved.Interface
		}
	}
	if *debug {
		os.Setenv("UACGO_DEBUG", "1")
	}

	id, err := cweng.LoadIdentity(*dataDir + "/identity.json")
	if err != nil {
		log.Fatalf("load identity: %v", err)
	}
	apdb, err := cweng.LoadAPDB(*dataDir + "/apdb.json")
	if err != nil {
		log.Fatalf("load apdb: %v", err)
	}
	// AP identity IDs are the only retained SQLite state in the standalone
	// daemon. WLAN/RF configuration has one authority: admin/controller.json.
	// Do not attach the prototype's separate Wserv/Rdmngr DB readers or JCS
	// writers; otherwise old tables can push different settings during Join.
	apStore, err := store.Open(filepath.Join(*dataDir, "dbs", "apmngr.db"), store.SchemaApentrycfgTable, store.SchemaApentryrunTable)
	if err != nil {
		log.Fatalf("open config dbs: %v", err)
	}
	defer apStore.Close()

	e, err := cweng.NewEngine(uint16(*port))
	if err != nil {
		log.Fatalf("listen udp %d: %v", *port, err)
	}
	e.Events = events
	e.Debug = *debug
	if *tracePath != "" {
		f, err := eventlog.OpenWriter(*tracePath, int64(*logMax)<<20, *logBackups)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		var traceMu sync.Mutex
		e.Trace(func(direction string, data []byte) {
			if events != nil {
				if !events.DebugEnabled() {
					return
				}
			} else if *logLevel != "debug" {
				return
			}
			b, _ := json.Marshal(map[string]any{"time": time.Now().UTC(), "direction": direction, "hex": hex.EncodeToString(data)})
			traceMu.Lock()
			defer traceMu.Unlock()
			_, _ = f.Write(append(b, '\n'))
		})
	}
	e.ACName = id.ACName
	e.ACFirmware = id.ACFirmware
	e.ControlPort = uint16(*port)
	listenAddr = *listen
	if *listen != "" {
		ip := net.ParseIP(*listen).To4()
		if ip == nil {
			log.Fatalf("bad -iface %q", *listen)
		}
		copy(e.ControlIP[:], ip)
	} else {
		e.ControlIP = cweng.ParseIPv4(id.ControlIP)
	}
	if *interfaceName != "" && *listen == "" {
		if nic, err := net.InterfaceByName(*interfaceName); err == nil {
			addrs, _ := nic.Addrs()
			for _, a := range addrs {
				ip, _, _ := net.ParseCIDR(a.String())
				if p := ip.To4(); p != nil {
					copy(e.ControlIP[:], p)
					listenAddr = ip.String()
					break
				}
			}
		}
	}
	if *interfaceName != "" {
		if err := e.BindInterface(*interfaceName); err != nil {
			log.Fatal(err)
		}
	}
	if *dtlsCert != "" || *dtlsKey != "" {
		if err := e.EnableLegacyDTLS(*dtlsCert, *dtlsKey); err != nil {
			log.Fatal(err)
		}
	}
	e.UseAPDB(apdb)
	e.RegisterAttachHandlers(fileIdentity{id: id, port: uint16(*port), engine: e})
	e.RegisterApdbHandlers(e)
	// V6 dialect is not advertised to V4 APs: the 16-byte 0x0032 bitmap and
	// 0x8f version list make 3007-class APs drop the Join Response. Keep the
	// V6 profile available for a future explicit V6-only path.
	// e.RegisterV6Compatibility()
	e.UseStore(&cweng.SQLiteAPStore{Cfg: apStore.DB(), Run: apStore.DB()})
	// Preload the offline IEEE registry before the first client association.
	registry := ouidb.Default()
	events.Event("terminal.registry_loaded", "assignments", registry.Count(), "sources", registry.Sources())
	clients := cweng.NewClientTable()
	// The vendor wsta_db_sta_assoc callback sends msg7/private 0x5a to the old
	// AP when the same station associates elsewhere (wsta_db_sta_assoc @0x63c5e0,
	// _uac_wsta_implicit_del_cb @0x631d68). Send it asynchronously: the station
	// event path must not wait for the old AP's config ACK.
	clients.OnImplicitLeave = func(tr cweng.ClientTransition) {
		value := append([]byte{tr.FromRadio, 6}, tr.MAC[:]...)
		el := capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x5a, []capwap.PrivElementValue{{Type: 0x5a, Value: value}})}
		fields := []any{"operation", "implicit_station_delete", "client", net.HardwareAddr(tr.MAC[:]).String(), "transition_sequence", tr.Sequence,
			"from_ap", tr.FromAP, "from_session", tr.PreviousSession, "from_radio", tr.FromRadio, "from_wlan", tr.PreviousWLAN,
			"to_ap", tr.AP, "to_session", tr.Session, "to_radio", tr.Radio, "to_wlan", tr.WLAN, "association_at", tr.At, "source", tr.Source}
		events.Event("roaming.implicit_delete_requested", fields...)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ctx = eventlog.With(ctx, fields...)
			if err := e.Send(ctx, tr.FromAP, 7, []capwap.Element{el}); err != nil {
				events.Context(ctx, "roaming.implicit_delete_failed", "ap_id", tr.FromAP, "radio", tr.FromRadio, "mac", tr.MAC, "association_age_ms", time.Since(tr.At).Milliseconds(), "error", err.Error())
				return
			}
			events.Context(ctx, "roaming.implicit_delete", "ap_id", tr.FromAP, "radio", tr.FromRadio, "mac", tr.MAC, "association_age_ms", time.Since(tr.At).Milliseconds())
		}()
	}
	e.RegisterWstaHandlers(clients)
	e.RegisterObservationHandlers()
	e.RegisterRPCHandlers()
	e.RegisterTelemetryHandlers()
	manager, err := admin.New(e, clients, *dataDir)
	if err != nil {
		log.Fatal(err)
	}
	manager.EnsureRuntimeV4Defaults()
	var dhcp *dhcpserver.Runtime
	if *dhcpConfig != "off" {
		dhcp, err = dhcpserver.NewRuntimeFrom(ctx, filepath.Join(*dataDir, "ap-dhcp.json"), *dhcpConfig, e.BoundInterface(), events)
		if err != nil {
			log.Fatalf("AP-only DHCP: %v", err)
		}
		manager.SetDHCPRuntime(dhcp)
	}
	go manager.Run(ctx)
	go func() { <-ctx.Done(); _ = e.Close() }()
	if *httpAddress != "" {
		if err := validateHTTPBind(*httpAddress, *httpAllowRemote); err != nil {
			log.Fatal(err)
		}
		server := &http.Server{Addr: *httpAddress, Handler: manager.HandlerWithOptions(admin.HTTPOptions{AllowRemote: *httpAllowRemote}), ReadHeaderTimeout: 5 * time.Second}
		listener, err := net.Listen("tcp", *httpAddress)
		if err != nil {
			log.Fatalf("management HTTP: %v", err)
		}
		defer server.Close()
		go func() {
			log.Printf("management UI: http://%s", *httpAddress)
			if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
				log.Printf("management HTTP: %v", err)
			}
		}()
	}
	log.Printf("acd (uac-go) listening on :%d, max_sessions=%d, ac=%s, apdb=%s (%d static, %d negotiated models)",
		*port, e.MaxAPSessions(), id.ACName, apdb.Version, len(apdb.Models()), len(apdb.Negotiated))
	events.Event("controller.ready", "control_ip", net.IP(e.ControlIP[:]).String(), "interface", e.BoundInterface(), "http", *httpAddress, "dhcp", dhcp != nil && dhcp.Status().Running)
	if err := e.Run(); err != nil && ctx.Err() == nil {
		log.Fatalf("engine: %v", err)
	}
}

// Host defaults remain local. Container deployments explicitly opt into a
// reachable management address rather than adding a second HTTP proxy.
func validateHTTPBind(address string, allowRemote bool) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if !allowRemote && !net.ParseIP(host).IsLoopback() {
		return fmt.Errorf("management HTTP requires a loopback address; use --http-allow-remote to expose it")
	}
	return nil
}

// fileIdentity adapts identity.json to the engine's IdentityProvider.
type fileIdentity struct {
	id     *cweng.Identity
	port   uint16
	engine *cweng.Engine
}

func (f fileIdentity) ACDescriptor() capwap.ACDescriptor {
	limit := controllercfg.Defaults().MaxAPSessions
	if f.engine != nil {
		limit = f.engine.MaxAPSessions()
	}
	vendor := uint32(0x12345678)
	if v, err := strconv.ParseUint(f.id.VendorIDHex, 0, 32); err == nil {
		vendor = uint32(v)
	}
	return capwap.ACDescriptor{
		Stations: 0, StationLim: 10000, ActiveStas: 0, ActiveLim: uint16(limit),
		Status: 2, RStatus: 2, SlaveStatus: 4,
		SubElements: []capwap.ACDescriptorSubElement{
			{Vendor: vendor, Type: 5,
				Data: []byte(f.id.ACFirmware)},
			{Vendor: vendor, Type: 4,
				Data: []byte(f.id.ACName + " " + f.id.ACVersion)},
		},
	}
}

func (f fileIdentity) ACName() string { return f.id.ACName }

// ACMAC is the private 0x1b AC identity (6 bytes). The vendor sends the AC's
// own wired MAC; the previous hard-coded fixture value was the original
// TL-AC1000 unit, not this controller.
func (f fileIdentity) ACMAC() [6]byte {
	if f.engine != nil {
		if name := f.engine.BoundInterface(); name != "" {
			if nic, err := net.InterfaceByName(name); err == nil && len(nic.HardwareAddr) >= 6 {
				var mac [6]byte
				copy(mac[:], nic.HardwareAddr)
				return mac
			}
		}
	}
	return [6]byte{0x08, 0x57, 0x00, 0xc2, 0x1f, 0xa0}
}

func (f fileIdentity) ControlAddress() ([4]byte, uint16) {
	ip := cweng.ParseIPv4(f.id.ControlIP)
	if listenAddr != "" {
		if p := net.ParseIP(listenAddr); p != nil {
			copy(ip[:], p.To4())
		}
	}
	var count uint16
	if f.engine != nil {
		count = f.engine.ActiveAPCount()
	}
	return ip, count
}

func (f fileIdentity) LocalAddress() [4]byte {
	ip, _ := f.ControlAddress()
	return ip
}

func (f fileIdentity) Radios() [][2]uint8 {
	out := make([][2]uint8, 0, len(f.id.Radios))
	for _, r := range f.id.Radios {
		out = append(out, [2]uint8{r.RadioID, r.TypeMask})
	}
	return out
}

func (f fileIdentity) CfgStatusFixed() cweng.CfgStatusFixed {
	return cweng.CfgStatusFixed{
		DiscoveryTimer: 0x14, EchoTimer: 0x14,
		DecryptPeriod: [3]byte{0x01, 0x00, 0x78},
		IdleTimeout:   3600,
		WTPFallback:   1,
		ACIPv4List:    [][4]byte{f.LocalAddress()},
	}
}

func (f fileIdentity) Envelope(mt uint32) [][]byte { return nil }
