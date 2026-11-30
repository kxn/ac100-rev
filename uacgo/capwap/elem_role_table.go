package capwap

import "fmt"

// PrivRadioRoleTable is private element 0x7f.  The vendor parser
// (cw_priv_radio_role_table_parse@0x5b969c) reads one role byte; when it is
// non-zero the remaining bytes are kept as an opaque table.
type PrivRadioRoleTable struct {
	Role uint8
	Data []byte
}

func (t PrivRadioRoleTable) AssembleValue() []byte {
	out := make([]byte, 1, 1+len(t.Data))
	out[0] = t.Role
	return append(out, t.Data...)
}

func ParsePrivRadioRoleTable(b []byte) (PrivRadioRoleTable, error) {
	if len(b) < 1 {
		return PrivRadioRoleTable{}, fmt.Errorf("capwap: radio role table too short")
	}
	t := PrivRadioRoleTable{Role: b[0]}
	if t.Role != 0 {
		t.Data = append([]byte(nil), b[1:]...)
	} else if len(b) != 1 {
		return PrivRadioRoleTable{}, fmt.Errorf("capwap: radio role table has %d trailing bytes", len(b)-1)
	}
	return t, nil
}
