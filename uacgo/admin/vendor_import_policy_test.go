package admin

import (
	"slices"
	"testing"
	"uacgo/vendorbackup"
)

func TestVendorRRMUsesOnlyExportedChannelDomains(t *testing.T) {
	a := &vendorbackup.Archive{UCI: map[string][]vendorbackup.Section{
		"apmng_rrm": {{Name: "settings", Values: map[string][]string{
			"chnl_2g_set":  {"1", "6", "11"},
			"chnl_5g1_set": {"40", "48", "153", "161"},
			"chnl_5g2_set": {"149", "157"},
			"bw_2g":        {"20M"}, "bw_5g": {"40M"},
		}}},
	}}
	var cfg Config
	report := VendorImportReport{HardwareVersion: "4.0"}
	if err := convertVendorGlobals(a, &cfg, &report, -1); err != nil {
		t.Fatal(err)
	}
	if len(cfg.RRM) != 1 || !slices.Equal(cfg.RRM[0].Band5G.Channels, []int{40, 48, 153, 161}) || !slices.Equal(cfg.RRM[0].Band5G.SecondaryChannels, []int{149, 157}) {
		t.Fatalf("import changed the exported channel domains: %+v", cfg.RRM)
	}
	if err := validateRRMRules(cfg.RRM, cfg); err != nil {
		t.Fatalf("valid four-channel V4 export rejected: %v", err)
	}
}
