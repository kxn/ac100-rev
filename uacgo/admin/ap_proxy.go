package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"uacgo/capwap"
	"uacgo/cweng"
)

type APProxyConfig struct {
	Enabled   bool   `json:"enabled"`
	MaxLength int    `json:"max_length"`
	Protocol  string `json:"protocol"`
	URI       string `json:"uri"`
	Port      uint16 `json:"port"`
}

func validateAPProxy(p *APProxyConfig) error {
	if p == nil || !p.Enabled {
		return nil
	}
	if p.MaxLength < 1 || len(p.URI) == 0 || len(p.URI) >= p.MaxLength || len(p.URI) > 63 || len(p.Protocol) == 0 || len(p.Protocol) >= 16 {
		return fmt.Errorf("AP 代理前缀、协议或长度无效")
	}
	return nil
}

type proxyNotification struct {
	AP      string
	EntryID uint32
	Body    []byte
}

// tdcp_send_request_to_ap_by_id only posts the immutable JSON and AP DB id.
// Its independent worker resolves the current CAP/role/cap75 later. It is
// deliberately separate from capability49's83 RPC/clock transaction space.
func (m *Manager) queueProxyNotificationLocked(id string) {
	p := m.proxySettings
	if p == nil || !p.Enabled || p.MaxLength == 0 {
		return
	}
	ap, exists := m.known[id]
	if !exists {
		return
	}
	var payload struct {
		Method string `json:"method"`
		Cloud  struct {
			Notify struct {
				Protocol string `json:"proxy_protocol"`
				Port     string `json:"proxy_url_port"`
				URI      string `json:"proxy_url_uri"`
			} `json:"notify_proxy_url_info"`
		} `json:"cloud_status"`
	}
	payload.Method = "do"
	payload.Cloud.Notify.Protocol = p.Protocol
	payload.Cloud.Notify.Port = strconv.Itoa(int(p.Port))
	payload.Cloud.Notify.URI = p.URI
	body, _ := json.Marshal(payload)
	m.proxyJobs = append(m.proxyJobs, proxyNotification{AP: id, EntryID: ap.EntryID, Body: body})
	if !m.proxySending {
		m.proxySending = true
		go m.runProxyNotifications()
	}
}

func (m *Manager) runProxyNotifications() {
	for {
		m.mu.Lock()
		if len(m.proxyJobs) == 0 {
			m.proxySending = false
			m.mu.Unlock()
			return
		}
		job := m.proxyJobs[0]
		m.proxyJobs[0] = proxyNotification{}
		m.proxyJobs = m.proxyJobs[1:]
		// The native task stores uint16 entry_id, not a MAC/connection.
		// A deleted and reused DB slot can now belong to another AP.
		target := ""
		for id, row := range m.identities {
			if row.ID == job.EntryID {
				target = id
				break
			}
		}
		if target == "" {
			for id, row := range m.known {
				if row.EntryID == job.EntryID {
					target = id
					break
				}
			}
		}
		ap, exists := m.known[target]
		if !exists || !ap.ConfigurationActive() || !runtimeControlRecipient(ap) || !ap.HasCapability(75) {
			m.mu.Unlock()
			continue
		}
		ap.ID = target
		data := capwap.PrivPassthrough{Header: [4]byte{0, 1, 0, 0}, Data: job.Body}.AssembleValue()
		ticket, err := m.engine.QueueAP(m.itemContext(context.Background(), "proxy-notification"), ap, 7, []capwap.Element{privateSetting(0xa5, data)})
		m.mu.Unlock()
		m.event("proxy.notification_submitted", "ap_id", target, "entry_id", job.EntryID, "error", eventError(err))
		if ticket != nil {
			ticket.OnComplete(func(_ cweng.CommandResult, err error) {
				m.event("proxy.notification_completed", "ap_id", target, "entry_id", job.EntryID, "error", eventError(err))
			})
		}
	}
}
