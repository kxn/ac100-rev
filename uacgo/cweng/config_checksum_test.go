package cweng

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestV4ConfigurationChecksumMatchesOriginalCallbackStream(t *testing.T) {
	data, err := os.ReadFile("../../docs/native-config-checksum-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Fixture struct {
			Radios, Services, Pools []string
			Rates                   string
			Bindings                []struct{ Radio, Slot, Service, VLAN int }
			Region                  byte
		}
		Rows []struct {
			Role      uint32
			Cap43     bool
			Cap63     bool
			Cap65     bool
			MLO       bool
			RadioMask int  `json:"radio_mask"`
			SupportAC bool `json:"support_ac"`
			Chunks    []string
			MD5       string
		}
	}
	if err := json.Unmarshal(data, &evidence); err != nil || len(evidence.Rows) != 384 {
		t.Fatal("missing original callback stream", err)
	}
	decode := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var fixture V4ChecksumDatabase
	fixture.Region = evidence.Fixture.Region
	copy(fixture.Rates[:], decode(evidence.Fixture.Rates))
	for i, raw := range evidence.Fixture.Radios {
		r := V4ChecksumRadio{Number: uint8(i + 1), Used: true}
		copy(r.Entry[:], decode(raw))
		fixture.Radios = append(fixture.Radios, r)
	}
	for _, raw := range evidence.Fixture.Services {
		s := V4ChecksumService{Used: true}
		copy(s.Entry[:], decode(raw))
		fixture.Services = append(fixture.Services, s)
	}
	for _, b := range evidence.Fixture.Bindings {
		fixture.Bindings = append(fixture.Bindings, V4ChecksumBinding{Radio: uint8(b.Radio), Slot: uint8(b.Slot), Service: b.Service, VLAN: uint16(b.VLAN)})
	}
	for i, raw := range evidence.Fixture.Pools {
		copy(fixture.IPs[i][:], decode(raw))
	}
	for _, row := range evidence.Rows {
		d := fixture
		d.Role, d.Capability43, d.Capability63, d.Capability65, d.SSIDMLO = row.Role, row.Cap43, row.Cap63, row.Cap65, row.MLO
		d.Radios = append([]V4ChecksumRadio(nil), fixture.Radios...)
		for i := range d.Radios {
			d.Radios[i].SupportAC = row.SupportAC
			d.Radios[i].Entry[72] = byte((row.RadioMask >> i) & 1)
		}
		var got []string
		for _, b := range d.checksumContributions() {
			got = append(got, hex.EncodeToString(b))
		}
		if len(got) != len(row.Chunks) || len(got) != 0 && !reflect.DeepEqual(got, row.Chunks) {
			t.Fatalf("original stream differs for role%d capabilities43=%t/63=%t/65=%t mlo=%t mask=%d ac=%t\ngot %v\nwant %v", row.Role, row.Cap43, row.Cap63, row.Cap65, row.MLO, row.RadioMask, row.SupportAC, got, row.Chunks)
		}
		sum := d.Checksum()
		if hex.EncodeToString(sum[:]) != row.MD5 {
			t.Fatal("original MD5 differs", row, sum)
		}
	}
}
