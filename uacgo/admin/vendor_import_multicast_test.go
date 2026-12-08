package admin

import (
	"encoding/binary"
	"strings"
	"testing"
)

func TestVendorIPBackupKeepsNativeSlotsFlagsAndRejectsFailedRows(t *testing.T) {
	for _, tc := range []struct {
		name, sql, failure string
	}{
		{"normal", "INSERT INTO igmp_ip_tbl VALUES(31,'ff02::1','on','1','ignored'),(7,'239.1.2.3','257','on','ignored');", ""},
		{"duplicate", "INSERT INTO igmp_ip_tbl VALUES(7,'239.1.2.3','1','on','ignored'),(7,'239.1.2.4','1','on','ignored');", "duplicate native IP slot"},
		{"invalid ID", "INSERT INTO igmp_ip_tbl VALUES(32,'239.1.2.3','1','on','ignored');", "out of range"},
		{"SQL NULL", "INSERT INTO igmp_ip_tbl VALUES(7,'239.1.2.3','1','on',NULL);", "NULL IP column ignored_column"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := vendorTestDatabase(t, "CREATE TABLE igmp_ip_tbl(id INTEGER,ip_addr TEXT,relay TEXT,enable TEXT,ignored_column TEXT);"+tc.sql)
			v, err := ConvertVendorBackup(vendorTestExportFiles(t, 2, map[string][]byte{"wserv_ip.db": db}), "", -1)
			if tc.failure != "" {
				if err == nil || !strings.Contains(err.Error(), tc.failure) || v != nil {
					t.Fatal("failed IP source row was published", err)
				}
				return
			}
			if err != nil || len(v.Config.MulticastGroups) != 2 {
				t.Fatal(err)
			}
			rows := v.Config.MulticastGroups
			if rows[0].Enabled || rows[0].Relay || !rows[1].Enabled || !rows[1].Relay {
				t.Fatal("text/integer native IP flags changed during full conversion", rows)
			}
			table, err := nativeIPChecksumTable(rows)
			if err != nil || table[7][0] != 1 || table[31][0] != 1 || table[31][29] != 0 {
				t.Fatal("full import lost slots or omitted the disabled row", err)
			}
			rows[0].Enabled = true
			value := multicastGroupValue(rows)
			if binary.BigEndian.Uint32(value[:4]) != 2 || value[4] != 1 || value[5] != 1 || value[6] != 239 || value[10] != 0 || value[11] != 2 {
				t.Fatalf("collector order follows SQL input instead of native IDs: %x", value)
			}
		})
	}
}
