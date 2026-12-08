package admin

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// NativeIPState retains the native IP table's 28-byte payload: ID, a packed
// 20-byte address object, relay/enable and two preserved padding bytes.
type NativeIPState struct {
	Record [28]byte `json:"record"`
}

// Only the remaining FIFO is needed to reproduce alloc/free. Unknown marks
// legacy Go lists whose native IDs/history were never retained.
type NativeIPAllocator struct {
	Free    []uint8 `json:"free,omitempty"`
	Unknown bool    `json:"unknown,omitempty"`
}

func nativeIPAddress(ip string) ([20]byte, error) {
	var out [20]byte
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Zone() != "" {
		return out, fmt.Errorf("invalid native IP address %q", ip)
	}
	// The original parser chooses AF_INET whenever the text contains a dot,
	// even for an IPv6 mapped literal. Preserve its address-family choice.
	if strings.Contains(ip, ".") {
		if !a.Is4() {
			return out, fmt.Errorf("native AF_INET parser rejects %q", ip)
		}
		out[0] = 1
		v := a.As4()
		copy(out[4:8], v[:])
	} else {
		if !a.Is6() {
			return out, fmt.Errorf("native AF_INET6 parser rejects %q", ip)
		}
		out[0] = 2
		v := a.As16()
		copy(out[4:20], v[:])
	}
	return out, nil
}

func nativeIPSlot(r MulticastGroup) (uint8, error) {
	if r.NativeIP == nil {
		return 0, fmt.Errorf("IP %s lacks native slot history", r.IP)
	}
	id := binary.BigEndian.Uint32(r.NativeIP.Record[:4])
	if id >= 32 {
		return 0, fmt.Errorf("native IP slot %d is out of range", id)
	}
	return uint8(id), nil
}

func nativeIPRelay(r MulticastGroup) byte {
	if r.NativeIP != nil {
		old := r.NativeIP.Record[24]
		if r.Relay == (old == 1) {
			return old
		}
	}
	return boolean(r.Relay)
}

func projectNativeIPRecord(r MulticastGroup) ([28]byte, error) {
	var out [28]byte
	if _, err := nativeIPSlot(r); err != nil {
		return out, err
	}
	out = r.NativeIP.Record
	ip, err := nativeIPAddress(r.IP)
	if err != nil {
		return out, err
	}
	copy(out[4:24], ip[:])
	out[24], out[25] = nativeIPRelay(r), boolean(r.Enabled)
	return out, nil
}

func nativeIPChecksumTable(rows []MulticastGroup) ([32][32]byte, error) {
	var table [32][32]byte
	for _, r := range rows {
		record, err := projectNativeIPRecord(r)
		if err != nil {
			return table, err
		}
		slot := binary.BigEndian.Uint32(record[:4])
		if table[slot][0] != 0 {
			return table, fmt.Errorf("duplicate native IP slot %d", slot)
		}
		table[slot][0] = 1 // Occupied rows participate even when disabled.
		copy(table[slot][4:], record[:])
	}
	return table, nil
}

func newNativeIPRow(r MulticastGroup, slot uint8) (MulticastGroup, error) {
	s := &NativeIPState{}
	binary.BigEndian.PutUint32(s.Record[:4], uint32(slot))
	ip, err := nativeIPAddress(r.IP)
	if err != nil {
		return r, err
	}
	copy(s.Record[4:24], ip[:])
	s.Record[24], s.Record[25] = boolean(r.Relay), boolean(r.Enabled)
	r.NativeIP = s
	return r, nil
}

// Restore applies cost then fix to a fresh32-ID queue, just as wserv_db_init
// does after loading SQL. It is not a lowest-free-ID allocator.
func restoreNativeIPState(cfg *Config) error {
	queue := [32]int{}
	for i := range queue {
		queue[i] = i
	}
	used := 0
	for _, r := range cfg.MulticastGroups {
		if r.NativeIP == nil {
			cfg.NativeIPAllocator = &NativeIPAllocator{Unknown: true}
			return nil
		}
		slot, err := nativeIPSlot(r)
		if err != nil {
			return err
		}
		if queue[slot] == -1 {
			return fmt.Errorf("duplicate native IP slot %d", slot)
		}
		queue[slot], used = -1, used+1
	}
	if used != 0 {
		for lo, hi := 0, 31; lo < hi; {
			if queue[lo] == -1 {
				lo++
			} else if queue[hi] == -1 {
				queue[hi], queue[lo] = queue[lo], -1
			} else {
				hi--
			}
		}
	}
	a := &NativeIPAllocator{Free: []uint8{}}
	for _, id := range queue[used:] {
		a.Free = append(a.Free, uint8(id))
	}
	cfg.NativeIPAllocator = a
	return nil
}

func validateNativeIPState(cfg Config) error {
	used := map[uint8]bool{}
	unknown := false
	for _, r := range cfg.MulticastGroups {
		if _, err := nativeIPAddress(r.IP); err != nil {
			return err
		}
		if r.NativeIP == nil {
			unknown = true
			continue
		}
		slot, err := nativeIPSlot(r)
		if err != nil {
			return err
		}
		if used[slot] {
			return fmt.Errorf("duplicate native IP slot %d", slot)
		}
		used[slot] = true
	}
	a := cfg.NativeIPAllocator
	if a == nil {
		return nil
	}
	if a.Unknown {
		if len(a.Free) != 0 {
			return fmt.Errorf("unknown native IP allocator cannot claim a free queue")
		}
		return nil
	}
	if unknown {
		return fmt.Errorf("native IP allocator has rows without slot history")
	}
	for _, id := range a.Free {
		if id >= 32 || used[id] {
			return fmt.Errorf("invalid or duplicate native IP free slot %d", id)
		}
		used[id] = true
	}
	if len(used) != 32 {
		return fmt.Errorf("native IP allocator does not cover32 slots")
	}
	return nil
}

// A bulk replacement deletes unmatched IDs in slot order, retains unchanged
// rows, applies status-only edits without replacing the payload, modifies
// other matched rows and then allocates new rows in request order. Requests
// without metadata match an existing row by address object.
func planNativeIPUpdate(cfg *Config, rows []MulticastGroup) error {
	if err := validateMulticastGroups(rows); err != nil {
		return err
	}
	if err := validateNativeIPState(*cfg); err != nil {
		return err
	}
	old := cfg.MulticastGroups
	if cfg.NativeIPAllocator == nil && len(old) == 0 {
		if err := restoreNativeIPState(cfg); err != nil {
			return err
		}
	}
	bySlot := map[uint8]MulticastGroup{}
	byIP := map[[20]byte]MulticastGroup{}
	for _, r := range old {
		ip, err := nativeIPAddress(r.IP)
		if err != nil {
			return err
		}
		byIP[ip] = r
		if r.NativeIP != nil {
			slot, _ := nativeIPSlot(r)
			bySlot[slot] = r
		}
	}
	rows = slices.Clone(rows)
	matched := map[uint8]bool{}
	for i, r := range rows {
		ip, err := nativeIPAddress(r.IP)
		if err != nil {
			return err
		}
		previous, found := byIP[ip]
		if r.NativeIP != nil {
			slot, err := nativeIPSlot(r)
			if err != nil {
				return err
			}
			previous, found = bySlot[slot]
			if !found {
				return fmt.Errorf("native IP slot %d is not an existing row", slot)
			}
		}
		rows[i].NativeIP = nil
		if found && previous.NativeIP != nil {
			slot, _ := nativeIPSlot(previous)
			if matched[slot] {
				return fmt.Errorf("duplicate edited native IP slot %d", slot)
			}
			matched[slot] = true
			previousIP, _ := nativeIPAddress(previous.IP)
			if ip == previousIP && r.Relay == previous.Relay {
				rows[i].NativeIP = clonePtr(previous.NativeIP)
				if r.Enabled != previous.Enabled {
					rows[i].NativeIP.Record[25] = boolean(r.Enabled)
				}
			} else {
				rows[i], err = newNativeIPRow(r, slot)
				if err != nil {
					return err
				}
			}
		}
	}
	if cfg.NativeIPAllocator == nil || cfg.NativeIPAllocator.Unknown {
		cfg.MulticastGroups = rows
		cfg.NativeIPAllocator = &NativeIPAllocator{Unknown: true}
		return nil
	}
	a := &NativeIPAllocator{Free: slices.Clone(cfg.NativeIPAllocator.Free)}
	for slot := uint8(0); slot < 32; slot++ {
		if _, existed := bySlot[slot]; existed && !matched[slot] {
			a.Free = append(a.Free, slot)
		}
	}
	for i, r := range rows {
		if r.NativeIP != nil {
			continue
		}
		if len(a.Free) == 0 {
			return fmt.Errorf("native IP table is full")
		}
		var err error
		rows[i], err = newNativeIPRow(r, a.Free[0])
		if err != nil {
			return err
		}
		a.Free = a.Free[1:]
	}
	cfg.MulticastGroups, cfg.NativeIPAllocator = rows, a
	return nil
}
