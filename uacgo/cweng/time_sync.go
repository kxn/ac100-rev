package cweng

import (
	"fmt"
	"time"
)

// timeSyncJSON mirrors ac_passthrough_time_stamp_sync_to_ap: method must be
// "do", date is local YYYY/MM/DD, and time is epoch+1 second.
func timeSyncJSON(now time.Time) []byte {
	t := now.Add(time.Second)
	return []byte(fmt.Sprintf(`{"method":"do","system":{"set_time":{"date":"%s","time":"%d"}}}`, t.Format("2006/01/02"), t.Unix()))
}
