package admin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"
	"uacgo/capwap"
)

func waitProxyIdle(t *testing.T, m *Manager) {
	t.Helper()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		m.mu.Lock()
		idle := !m.proxySending
		m.mu.Unlock()
		if idle {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("proxy worker did not drain")
		case <-tick.C:
		}
	}
}

func TestProxyMasterAndDeferredWorkerMatchOriginal(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-proxy-notifications-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Cap76, Cap84, Platform84, Recipient bool
			SubmissionFailed                    bool `json:"submission_failed"`
			Wire                                []string
		}
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 12 {
		t.Fatal(err)
	}
	for _, row := range evidence.Rows {
		if row.Platform84 || row.SubmissionFailed {
			continue
		} // Go advertises the pinned original profile without cap84.
		m, _, f, ap, cfg := sendTimingFixture(t)
		ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 0)
		if row.Cap76 {
			ap.GeneralCapabilities[2] |= 1 << 12
		}
		if row.Cap84 {
			ap.GeneralCapabilities[2] |= 1 << 20
		}
		if row.Recipient {
			ap.GeneralCapabilities[2] |= 1 << 11
		}
		m.mu.Lock()
		m.known[ap.ID] = ap
		m.proxySettings = &APProxyConfig{Enabled: true, MaxLength: 1025, Protocol: "http", URI: "/proxy/audit", Port: 11080}
		m.mu.Unlock()
		if err = m.applyAPManagement(context.Background(), ap, cfg); err != nil {
			t.Fatal(err)
		}
		waitProxyIdle(t, m)
		checksumReceiptBarrier(t, m, ap)
		got := privateValues(f, 0xa5)
		if len(got) != len(row.Wire) {
			t.Fatal("proxy gate differs from native", row, len(got))
		}
		for i, v := range got {
			if hex.EncodeToString(v) != row.Wire[i] {
				t.Fatal("a5 bytes differ", hex.EncodeToString(v), row.Wire[i])
			}
		}
		if len(privateValues(f, 0x83)) != 0 {
			t.Fatal("proxy incorrectly used capability49 RPC")
		}
		if len(got) > 0 {
			ap.GeneralCapabilities[1] |= 1 << 17
			ticket, err := m.engine.QueueTimeSync(context.Background(), ap)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			if _, err = ticket.Wait(ctx); err != nil {
				cancel()
				t.Fatal(err)
			}
			cancel()
			clock := privateValues(f, 0x83)
			if len(clock) != 1 || capwap.Uint32BE(clock[0]) != 1 {
				t.Fatal("a5 notification consumed RPC/clock sequence", clock)
			}
		}
	}
}

func TestProxyUsesCurrentDBRecipientAndDoesNotReplayOnRejectedACK(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	// Submit the logical AP id, then replace its current live CAP before
	// the independent worker runs. A captured old CAP must not own this job.
	m.mu.Lock()
	m.proxySending = true
	m.proxySettings = &APProxyConfig{Enabled: true, MaxLength: 1025, Protocol: "http", URI: "/proxy/audit", Port: 11080}
	m.queueProxyNotificationLocked(ap.ID)
	m.mu.Unlock()
	mac, err := net.ParseMAC(ap.ID)
	if err != nil {
		t.Fatal(err)
	}
	newFake, newAP := newDeferredAP(t, e, func(p *capwap.ParsedPacket) {
		board := append([]byte{0x12, 0x34, 0x56, 0x78, 0, 4, 0, 6}, mac...)
		p.Elements = append(p.Elements, capwap.Element{Type: 0x26, Value: board})
	})
	if newAP.ID != ap.ID {
		t.Fatal("replacement fixture changed native AP id", newAP.ID, ap.ID)
	}
	newAP.GeneralCapabilities = []uint32{1<<24 | 1<<25, 0, 1<<11 | 1<<12}
	m.mu.Lock()
	m.known[ap.ID] = newAP
	m.mu.Unlock()
	newFake.mu.Lock()
	newFake.rejectPrivate, newFake.rejectCount = 0xa5, 1
	newFake.mu.Unlock()
	m.runProxyNotifications()
	checksumReceiptBarrier(t, m, newAP)
	if len(privateValues(f, 0xa5)) != 0 || len(privateValues(newFake, 0xa5)) != 1 {
		t.Fatal("worker retained old transport")
	}
	// A proxy refusal is observational; no delayed timer or ordinary poll
	// can recreate a consumed master callback.
	if err := m.applyAPManagement(context.Background(), newAP, cfg); err != nil {
		t.Fatal(err)
	}
	waitProxyIdle(t, m)
	checksumReceiptBarrier(t, m, newAP)
	before := len(privateValues(newFake, 0xa5))
	if err := m.applyAPManagement(context.Background(), newAP, cfg); err != nil {
		t.Fatal(err)
	}
	waitProxyIdle(t, m)
	checksumReceiptBarrier(t, m, newAP)
	if len(privateValues(newFake, 0xa5)) != before {
		t.Fatal("poll repeated proxy job")
	}
}

func TestProxyStartupCacheDoesNotBecomeLiveConfigProducer(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 1<<11|1<<12)
	original := APProxyConfig{Enabled: true, MaxLength: 1025, Protocol: "http", URI: "/old", Port: 11080}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.proxySettings = clonePtr(&original)
	cfg.APProxy = clonePtr(&original)
	m.config = cfg
	if err := m.saveManagement(cfg); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	generation := m.configurationGeneration
	next := m.config
	proxy := *next.APProxy
	proxy.URI = "/new"
	next.APProxy = &proxy
	if err := m.saveManagement(next); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	unchanged := m.configurationGeneration == generation && m.proxySettings.URI == "/old"
	m.mu.Unlock()
	if !unchanged {
		t.Fatal("startup-only proxy edit became a live producer")
	}
	if err := m.applyAPManagement(context.Background(), ap, m.snapshot()); err != nil {
		t.Fatal(err)
	}
	waitProxyIdle(t, m)
	checksumReceiptBarrier(t, m, ap)
	values := privateValues(f, 0xa5)
	if len(values) != 1 {
		t.Fatal(values)
	}
	packet, err := capwap.ParsePrivPassthrough(values[0])
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Cloud struct {
			Notify struct {
				URI string `json:"proxy_url_uri"`
			} `json:"notify_proxy_url_info"`
		} `json:"cloud_status"`
	}
	if err = json.Unmarshal(packet.Data, &body); err != nil || body.Cloud.Notify.URI != "/old" {
		t.Fatal("master did not read original startup DB", err, string(packet.Data))
	}
}

func TestProxyWorkerResolvesReusedNativeEntryID(t *testing.T) {
	m, e, oldFake, old, _ := sendTimingFixture(t)
	m.mu.Lock()
	m.proxySending = true
	m.proxySettings = &APProxyConfig{Enabled: true, MaxLength: 1025, Protocol: "http", URI: "/proxy/audit", Port: 11080}
	m.queueProxyNotificationLocked(old.ID)
	m.mu.Unlock()
	freshFake, fresh := newDeferredAP(t, e)
	fresh.EntryID = old.EntryID
	fresh.GeneralCapabilities = []uint32{0, 0, 1 << 11}
	m.mu.Lock()
	delete(m.identities, old.ID)
	m.identities[fresh.ID] = apIdentity{ID: fresh.EntryID}
	delete(m.known, old.ID)
	m.known[fresh.ID] = fresh
	m.mu.Unlock()
	m.runProxyNotifications()
	checksumReceiptBarrier(t, m, fresh)
	if len(privateValues(oldFake, 0xa5)) != 0 || len(privateValues(freshFake, 0xa5)) != 1 {
		t.Fatal("proxy job was pinned to old MAC instead of native entry slot")
	}
}
