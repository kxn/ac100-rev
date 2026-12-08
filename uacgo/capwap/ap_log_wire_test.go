package capwap

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

func TestAPLogReportTaggedAddressMatchesOriginalSerializer(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-management-services-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct{ Logs []struct{ Wire []string } }
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Logs) != 32 {
		t.Fatal(err)
	}
	for _, row := range evidence.Logs {
		for _, value := range row.Wire {
			wire, err := hex.DecodeString(value)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := ParsePrivApLogReportPara(wire)
			if err != nil || hex.EncodeToString(parsed.AssembleValue()) != value {
				t.Fatal("native13/25-byte value does not roundtrip", value, err)
			}
			if _, err = ParsePrivApLogReportPara(append(wire, 0)); err == nil {
				t.Fatal("trailing bytes accepted")
			}
		}
	}
	for _, bad := range [][]byte{make([]byte, 12), make([]byte, 13), append([]byte{0, 0, 0, 0, 2}, make([]byte, 8)...), append([]byte{0, 0, 0, 0, 1}, make([]byte, 20)...)} {
		if _, err := ParsePrivApLogReportPara(bad); err == nil {
			t.Fatal("invalid tagged address accepted", bad)
		}
	}
}
