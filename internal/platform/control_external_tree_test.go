package platform

import (
	"context"
	"testing"
	"time"
)

type sessionNative struct {
	*fakeExternal
	sid   int
	reads int
	drift bool
}

func (s *sessionNative) session(int) (int, Outcome) {
	s.reads++
	if s.drift && s.reads > 1 {
		return s.sid + 1, Found
	}
	return s.sid, Found
}
func TestExternalSessionEvidenceBracketedAndDriftRefused(t *testing.T) {
	for _, drift := range []bool{false, true} {
		f := newFake()
		f.live[10] = fakeGeneration{version: 7, unique: 42, uid: 501, start: time.Unix(1700000000, 0)}
		f.rows = []RawProcess{{PID: 10, PPID: 1, UID: 501, Start: time.Unix(1700000000, 0)}}
		native := &sessionNative{fakeExternal: f, sid: 300, drift: drift}
		c := newExternalControl(native, 501, 90)
		p, r := c.Inspect(context.Background(), 10)
		if drift {
			if r == ExternalOK && p.Session > 0 {
				t.Fatal("session change accepted")
			}
		} else if r != ExternalOK || p.Session != 300 {
			t.Fatalf("session %d result %v", p.Session, r)
		}
	}
}
