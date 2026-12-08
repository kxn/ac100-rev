package admin

import (
	"encoding/binary"
	"fmt"
)

func convertVendorMulticast(r vendorRow) (MulticastGroup, error) {
	for key, isNull := range r.nulls {
		if isNull {
			return MulticastGroup{}, fmt.Errorf("NULL IP column %s cannot be restored by the native callback", key)
		}
	}
	id := r.n("id")
	if id < 0 || id >= 32 {
		return MulticastGroup{}, fmt.Errorf("native IP slot %d is out of range", id)
	}
	relay := byte(r.n("relay"))
	row := MulticastGroup{IP: r.s("ip_addr"), Enabled: r.s("enable") == "on", Relay: relay == 1}
	row.NativeIP = &NativeIPState{}
	binary.BigEndian.PutUint32(row.NativeIP.Record[:4], uint32(id))
	ip, err := nativeIPAddress(row.IP)
	if err != nil {
		return MulticastGroup{}, err
	}
	copy(row.NativeIP.Record[4:24], ip[:])
	row.NativeIP.Record[24], row.NativeIP.Record[25] = relay, boolean(row.Enabled)
	return row, nil
}
