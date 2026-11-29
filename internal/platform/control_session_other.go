//go:build !(darwin && cgo)

package platform

import (
	"errors"
	"time"
)

// SessionOf has no implementation on this build: no session is ever
// recognised as an owned one.
func SessionOf(int) (int, error) { return 0, errors.ErrUnsupported }

// AllPIDs has no implementation on this build: the processes of a session
// cannot be enumerated, so no session is ever proven empty or signalled.
func AllPIDs() ([]int, Outcome) { return nil, Failed }

// ZombieOf has no implementation on this build: no process is ever proven
// to be a zombie.
func ZombieOf(int) (int64, time.Time, bool) { return 0, time.Time{}, false }
