//go:build !(darwin && cgo)

package platform

import "testing"

// Without the bridge a session cannot be enumerated. The answer must be a
// failure, never an empty list that would read as "no member remains".
func TestAllPIDsWithoutBridgeIsNeverAnEmptySuccess(t *testing.T) {
	if pids, outcome := AllPIDs(); outcome != Failed || pids != nil {
		t.Fatal(pids, outcome)
	}
	if sid, err := SessionOf(0); err == nil || sid != 0 {
		t.Fatal(sid, err)
	}
	if uid, start, proven := ZombieOf(1); proven || uid != 0 || !start.IsZero() {
		t.Fatal(uid, start, proven)
	}
}
