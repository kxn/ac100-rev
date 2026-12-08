package cweng

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRegion160UpdatesSharedResolvedModelAndAlternateWithoutMutatingReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apdb.json")
	data := `{"ap_list":[{"id":1,"ap_name":"LibraryName","models":[{"hwver":"1.0","radios":{"2.4G_0":{},"5G_1":{},"5G_2":{"support_160M":false}}},{"hwver":"2.0","radios":{"2.4G_0":{},"5G_1":{},"5G_2":{"support_160M":false}}}]}]}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := LoadAPDB(path)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{apdb: db}
	ap := APStatus{ID: "one", ModelID: 1, Model: "reported-name", HardwareVersion: "1.0"}
	before, ok := e.ModelRadioView(ap, "1.0", "")
	if !ok || len(before.Capabilities) != 3 {
		t.Fatal(before, ok)
	}
	e.SetModelRegion160(ap, true)
	peer := ap
	peer.ID, peer.Model = "two", "another-name"
	after, ok := e.ModelRadioView(peer, "1.0", "")
	if !ok || !after.Capabilities[2].Support160 || before.Capabilities[2].Support160 {
		t.Fatal("shared model write mutated old report or failed to reach peer", before, after)
	}
	other, ok := e.ModelRadioView(peer, "2.0", "")
	if !ok || other.Capabilities[2].Support160 {
		t.Fatal("model update leaked across hardware key", other)
	}
	alternate := before
	alt := alternate.Capabilities[2]
	alternate.Capabilities = append([]RadioCapability(nil), alternate.Capabilities...)
	alternate.Capabilities[2].Band = "2.4 GHz"
	alternate.Capabilities[2].Alternate = &alt
	view := e.RegionRFModelView(alternate)
	if view.Capabilities[2].Support160 || view.Capabilities[2].Alternate == nil || !view.Capabilities[2].Alternate.Support160 || alternate.Capabilities[2].Alternate.Support160 {
		t.Fatal("alternate 5 GHz model write differs", view)
	}
	e.SetModelRegion160(ap, false)
	view = e.RegionRFModelView(after)
	if view.Capabilities[2].Support160 {
		t.Fatal("region removal retained stale 160 MHz", view)
	}
}
