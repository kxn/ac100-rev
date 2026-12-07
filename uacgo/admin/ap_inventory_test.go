package admin

import (
	"path/filepath"
	"testing"
	"uacgo/cweng"
)

func TestInventoryIdentityPersistsUniqueIDsAndInitializesOnlyOnce(t *testing.T) {
	m, e := testController(t)
	first := &cweng.APEntry{MAC: "02:00:00:00:00:01", ModelID: 123}
	second := &cweng.APEntry{MAC: "02:00:00:00:00:02", ModelID: 456}
	calls := 0
	for _, ap := range []*cweng.APEntry{first, second} {
		if err := m.UpsertAP(ap, func(new bool) error {
			if !new {
				t.Fatal("new AP marked existing")
			}
			calls++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if first.EntryID == second.EntryID || calls != 2 {
		t.Fatal("AP IDs collide", first.EntryID, second.EntryID)
	}
	restored, err := New(e, cweng.NewClientTable(), filepath.Dir(m.path))
	if err != nil {
		t.Fatal(err)
	}
	again := &cweng.APEntry{MAC: first.MAC}
	if err = restored.UpsertAP(again, func(new bool) error {
		if new {
			t.Fatal("reconnect reapplied model initialization")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if again.EntryID != first.EntryID || again.ModelID != 123 {
		t.Fatal("identity not restored", again)
	}
}
func TestDiscoveryInventoryPreventsJoinFromRecopyingModelTemplate(t *testing.T) {
	m, _ := testController(t)
	on, off := true, false
	m.config.Templates = []APTemplate{{ID: "t", Name: "Default", ModelID: 123, ApplyOnJoin: true, Options: APOptions{LED: &on}}}
	ap := cweng.APStatus{ID: "02:00:00:00:00:01", MAC: "02:00:00:00:00:01", ModelID: 123, MeshDevice: true, ProductType: 1}
	if err := m.registerDiscoveryAP(ap); err != nil {
		t.Fatal(err)
	}
	m.config.Templates[0].Options.LED = &off
	entry := &cweng.APEntry{MAC: ap.MAC, ModelID: 123}
	if err := m.UpsertAP(entry, func(first bool) error { ap.EntryID = entry.EntryID; return m.registerAPJoin(ap, first) }); err != nil {
		t.Fatal(err)
	}
	if o := m.config.APProfiles[0].Options; o.LED == nil || !*o.LED {
		t.Fatal("Join recopied template after Discovery", o)
	}
}

func TestDiscoveryDoesNotCreateOrdinaryOrForwardedAPEntries(t *testing.T) {
	m, _ := testController(t)
	for _, ap := range []cweng.APStatus{
		{ID: "ordinary", MAC: "ordinary"},
		{ID: "cap", MAC: "cap", MeshDevice: true},
		{ID: "child", MAC: "child", MeshDevice: true, ProductType: 1, Encapsulated: true},
	} {
		if err := m.registerDiscoveryAP(ap); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.identities) != 0 || len(m.config.APProfiles) != 0 {
		t.Fatal("Discovery created a Join-only AP entry")
	}
}
