package cweng

import (
	"database/sql"
	"fmt"
	"time"
)

func (e *Engine) UseStore(st APStore) { e.apStore = st }

type APStore interface {
	UpsertAP(ap *APEntry, initialize func(first bool) error) error
}

// APPreparedStore restores stored model identity before resolving APDB data,
// then may register both HDAP records in native MAC order. Ordinary adapters
// retain the single-entry APStore contract.
type APPreparedStore interface {
	UpsertPreparedAP(ap *APEntry, prepare func() error, initialize func(*APEntry, bool) error) error
}
type SQLiteAPStore struct {
	Cfg *sql.DB
	Run *sql.DB
}

func (st *SQLiteAPStore) UpsertAP(ap *APEntry, initialize func(first bool) error) error {
	mac := ap.MAC
	if mac == "" {
		mac = ap.Serial
	}
	if mac == "" {
		return fmt.Errorf("ap entry without MAC or serial")
	}
	tx, err := st.Cfg.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	var storedModel uint32
	err = tx.QueryRow(`SELECT entry_id, model_id FROM ApEntryCfg_table WHERE mac=?`, mac).Scan(&id, &storedModel)
	first := err == sql.ErrNoRows
	if err == sql.ErrNoRows {
		if err = tx.QueryRow(`SELECT COALESCE(MAX(CAST(entry_id AS INTEGER)),-1)+1 FROM ApEntryCfg_table`).Scan(&id); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	ap.EntryID = uint32(id)
	if !first && ap.ModelID == 0 {
		ap.ModelID = storedModel
	}
	if initialize != nil {
		if err := initialize(first); err != nil {
			return err
		}
	}
	hardware := ap.HardwareVersion
	if hardware == "" {
		hardware = "unknown"
	}
	if _, err = tx.Exec(`INSERT INTO ApEntryCfg_table(entry_id,mac,entry_name,model_id,hardware_ver,ap_role) VALUES(?,?,?,?,?,?) ON CONFLICT(mac) DO UPDATE SET model_id=excluded.model_id,hardware_ver=excluded.hardware_ver`, id, mac, ap.Name, ap.ModelID, hardware, "ap"); err != nil {
		return fmt.Errorf("apmngr cfg: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	ap.EntryID = uint32(id)
	_, err = st.Run.Exec(`INSERT INTO ApEntryRun_table(entry_id,ap_role,status,errno) VALUES(?,?,-1,-1) ON CONFLICT(entry_id) DO UPDATE SET status=-1`, id, "ap")
	return err
}

// Shared by directly authenticated and Mesh-encapsulated Join paths.
func (e *Engine) registerAPJoin(s *Session) error {
	if s.apEntry != nil && e.ResolveVapParent != nil {
		for _, entry := range s.apEntry.VapInfoList {
			if entry.Flags&0x40 == 0 {
				continue
			}
			if parent := e.ResolveVapParent(entry.MAC); parent != "" {
				s.apEntry.VapParent = parent
				break
			}
		}
	}
	if s.apEntry != nil {
		s.apEntry.ConnectionTime = s.Created
		if s.meshParent != nil {
			s.apEntry.Encapsulated, s.apEntry.MeshParent = true, sessionID(s.meshParent)
		}
		if err := validateHDAPDeclaration(s.apEntry); err != nil {
			return err
		}
	}
	e.restoreMeshPolicy(s)
	prepare := func() error {
		if e.apdb != nil {
			e.apdb.ResolveIdentity(s.apEntry)
			e.apdb.ResolveCapabilities(s.apEntry)
			e.apdb.ResolveHDAP(s.apEntry)
			if len(s.apEntry.Capabilities) == 0 {
				return fmt.Errorf("AP capabilities unavailable after reported/model database resolution")
			}
		}
		return nil
	}
	initializeEntry := func(ap *APEntry, first bool) error {
		if e.OnAPJoin != nil {
			if ap == s.apEntry {
				return e.OnAPJoin(s.statusLocked(), first)
			}
			return e.OnAPJoin(ap.OfflineStatus(), first)
		}
		return nil
	}
	initialize := func(first bool) error {
		if err := prepare(); err != nil {
			return err
		}
		return initializeEntry(s.apEntry, first)
	}
	var err error
	if prepared, ok := e.apStore.(APPreparedStore); ok {
		err = prepared.UpsertPreparedAP(s.apEntry, prepare, initializeEntry)
	} else if e.apStore != nil {
		err = e.apStore.UpsertAP(s.apEntry, initialize)
	} else {
		err = initialize(true)
	}
	if err == nil {
		e.rememberMeshAP(s.statusLocked(), true)
		if s.databaseDeleted.Load() {
			return fmt.Errorf("AP database entry deleted during registration")
		}
		e.addStandbyAP(s, time.Now())
	}
	return err
}
