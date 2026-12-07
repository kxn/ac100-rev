package admin

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
	"uacgo/cweng"
)

func meshRestoreManager(t *testing.T, dir string) (*Manager, *cweng.Engine) {
	t.Helper()
	e, err := cweng.NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	m, err := New(e, cweng.NewClientTable(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return m, e
}

func TestMeshStartupRestoresLocalBitsFromStoredRolesAndParents(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "global_off", true: "global_on"}[enabled], func(t *testing.T) {
			dir := t.TempDir()
			cfg := Config{Mesh: meshFixture()}
			cfg.Mesh.Enabled = enabled
			known := map[string]cweng.APStatus{}
			for _, ap := range []cweng.APStatus{
				{ID: "parent", MeshDevice: true},
				{ID: "independent", MeshDevice: true},
				{ID: "router", MeshDevice: true, ProductType: 1},
				{ID: "xvr", MeshDevice: true, ProductType: 3},
				{ID: "re-ap", MeshDevice: true, MeshParent: "parent"},
				{ID: "re-router", MeshDevice: true, ProductType: 1, MeshParent: "parent"},
				{ID: "enc-router", MeshDevice: true, Encapsulated: true, ProductType: 1, MeshParent: "parent"},
				{ID: "re-xvr", MeshDevice: true, Encapsulated: true, ProductType: 3, MeshParent: "parent"},
				{ID: "orphan", MeshDevice: true, MeshParent: "missing-parent"},
				{ID: "normal"},
			} {
				ap.GeneralCapabilities = []uint32{0, 1 << 12}
				ap.Online, ap.State, ap.ConnectedAt = true, "RUN", time.Now()
				known[ap.ID] = ap
				off := false
				cfg.APProfiles = append(cfg.APProfiles, APProfile{AP: ap.ID, Name: "Preserved", Options: APOptions{Mesh: &off}})
			}
			if err := atomicJSON(filepath.Join(dir, "controller.json"), cfg); err != nil {
				t.Fatal(err)
			}
			if err := atomicJSON(filepath.Join(dir, "known-aps.json"), known); err != nil {
				t.Fatal(err)
			}
			m, e := meshRestoreManager(t, dir)
			if len(e.APs()) != 0 || len(m.meshMasterSnapshots) != 0 || len(m.status) != 0 {
				t.Fatal("startup DB restoration fabricated live sessions or callbacks")
			}
			data, err := os.ReadFile(m.path)
			if err != nil {
				t.Fatal(err)
			}
			var stored Config
			if err := json.Unmarshal(data, &stored); err != nil {
				t.Fatal(err)
			}
			for _, p := range stored.APProfiles {
				want := enabled && (p.AP == "parent" || p.AP == "router" || p.AP == "xvr")
				if p.Options.Mesh == nil || *p.Options.Mesh != want || p.Name != "Preserved" {
					t.Fatal("startup visitor changed the wrong DB byte or profile field", enabled, p)
				}
				if m.known[p.AP].Online {
					t.Fatal("startup restored stale online observations")
				}
			}
			if len(stored.APProfiles) != len(known) {
				t.Fatal("unknown parent was created from a stored child's claim")
			}
			meshRestoreManager(t, dir)
			after, _ := os.ReadFile(m.path)
			if !bytes.Equal(data, after) {
				t.Fatal("second startup rewrote an unchanged restored local switch")
			}
		})
	}
}

func TestMeshOrdinaryJoinDoesNotRunStartupParentSwitchVisitor(t *testing.T) {
	m, _ := testController(t)
	m.config.Mesh = meshFixture()
	parent := cweng.APStatus{ID: "parent", MeshDevice: true, GeneralCapabilities: []uint32{0, 1 << 12}}
	off := false
	m.config.APProfiles = []APProfile{{AP: parent.ID, Options: APOptions{Mesh: &off}}}
	m.known[parent.ID] = parent
	child := cweng.APStatus{ID: "child", MeshDevice: true, MeshParent: parent.ID, GeneralCapabilities: []uint32{0, 1 << 12}}
	if err := m.registerAPJoin(child, true); err != nil {
		t.Fatal(err)
	}
	if meshLocalSwitch(m.snapshot(), parent) || len(m.meshLocalEdits) != 0 {
		t.Fatal("ordinary Join incorrectly used the startup restoration callback")
	}
}
