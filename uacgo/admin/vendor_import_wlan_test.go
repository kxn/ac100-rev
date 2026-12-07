package admin

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestVendorWLANSlotsTemplatesAndVLANOverridesSurviveBothOutputs(t *testing.T) {
	apdb := vendorTestDatabase(t, `CREATE TABLE Group_table(group_id INTEGER,name TEXT);INSERT INTO Group_table VALUES(0,'Group');
 CREATE TABLE ApEntryCfg_table(entry_id INTEGER,group_id INTEGER,mac TEXT,entry_name TEXT,model_id INTEGER,hardware_ver TEXT);
 INSERT INTO ApEntryCfg_table VALUES(1,0,'02-00-00-00-00-01','Stored',123,'1.0');
 CREATE TABLE ApTemplate_table(entry_id INTEGER,group_id INTEGER,entry_name TEXT,model_id INTEGER,hardware_ver TEXT);
 INSERT INTO ApTemplate_table VALUES(10,0,'Initial',123,'1.0');`)
	bindings := vendorTestDatabase(t, `CREATE TABLE bind_tbl(radio_id INTEGER,wserv1 INTEGER,vlan1 INTEGER,wserv2 INTEGER,vlan2 INTEGER,wserv3 INTEGER,vlan3 INTEGER,wserv8 INTEGER,vlan8 INTEGER);
 INSERT INTO bind_tbl VALUES(17,-1,0,-1,0,3,42,0,999);
 INSERT INTO bind_tbl VALUES(161,-1,0,-1,0,3,21,-1,0);`)
	out, err := ConvertVendorBackup(vendorTestExportFiles(t, 2, map[string][]byte{"apmngr.db": apdb, "wserv_rd.db": bindings}), "", -1)
	if err != nil {
		t.Fatal(err)
	}
	ap := "02:00:00:00:00:01"
	for _, s := range out.Config.Services {
		switch s.ID {
		case "vendor-service-0":
			if requestedWLAN(s, ap, 1) != 8 {
				t.Fatal("auto service lost native sparse slot", s)
			}
			if ok, v := binding(s, ap, 1); !ok || v != 999 || s.AutoBindFrequencies == nil {
				t.Fatal("auto VLAN override lost default future policy", s)
			}
			if ok, v := binding(s, "future", 1); !ok || v != 200 {
				t.Fatal("stored AP VLAN became a global default", s)
			}
		case "vendor-service-3":
			if requestedWLAN(s, ap, 1) != 3 {
				t.Fatal("manual service lost native slot", s)
			}
		}
	}
	if len(out.Config.Templates[0].WLANBindings) != 1 || out.Config.Templates[0].WLANBindings[0] != (TemplateWLANBinding{"vendor-service-3", 1, 3, 21}) {
		t.Fatal("model-template bindings were rejected or treated as real APs", out.Config.Templates[0])
	}
	dir := filepath.Join(t.TempDir(), "converted")
	if err = out.WriteDirectory(dir); err != nil {
		t.Fatal(err)
	}
	started, _ := meshRestoreManager(t, dir)
	restored, _ := meshRestoreManager(t, t.TempDir())
	if w := callManagement(t, restored, "POST", "restore", out.Backup()); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, m := range []*Manager{started, restored} {
		if !reflect.DeepEqual(out.Config.Services, m.config.Services) || !reflect.DeepEqual(out.Config.Templates[0].WLANBindings, m.config.Templates[0].WLANBindings) {
			t.Fatal("startup and HTTP restore disagree about native slots")
		}
	}
}
