//go:build unix

package control

import (
	"errors"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

// The anchor's behaviour with an injected host: no shell and no process.
func TestAnchorReportsCommandExitBeforeItHoldsTheSessionToItsEnd(t *testing.T) {
	events := []string{}
	emit := func(event string) { events = append(events, event) }
	// The command ends at once; two children live on for three rounds, and
	// one round cannot be read.
	rounds := []struct {
		pids  []int
		known bool
	}{{[]int{11, 12}, true}, {nil, false}, {[]int{12}, true}, {nil, true}}
	asked, slept := 0, 0
	host := anchorHost{
		start: func(anchorSpec) (func(), error) { return func() { emit("(waited)") }, nil },
		others: func() ([]int, bool) {
			round := rounds[asked]
			asked++
			// At every enumeration the command's end is already on record.
			if joined := strings.Join(events, " "); !strings.Contains(joined, anchorExited) && !strings.Contains(joined, anchorFailed) {
				t.Fatal("the session was examined before the command's exit was reported")
			}
			return round.pids, round.known
		},
		sleep: func() { slept++ },
	}
	anchorRun(anchorSpec{}, emit, host)
	if !reflect.DeepEqual(events, []string{anchorSpawned, "(waited)", anchorExited, anchorDone}) || asked != 4 || slept != 3 {
		t.Fatalf("events %v after %d enumerations", events, asked)
	}
	// A shell that could not be started is a failure, and the anchor still
	// ends only on an empty session.
	events, asked = nil, 3
	host.start = func(anchorSpec) (func(), error) { return nil, errors.New("synthetic") }
	anchorRun(anchorSpec{}, emit, host)
	if !reflect.DeepEqual(events, []string{anchorFailed, anchorDone}) {
		t.Fatalf("events %v", events)
	}
}

func TestAnchorRefusesOutsideItsSupervisorAndWithoutAValidCommand(t *testing.T) {
	// This test process is no session an AID supervisor created: the role
	// refuses before it reads or executes anything.
	if status := AnchorMain(); status != 2 {
		t.Fatalf("anchor role outside a supervisor: %d", status)
	}
	valid := anchorSpec{Dir: "/synthetic/checkout", Command: "pnpm dev", Env: []string{"PATH=/usr/bin"}}
	if !valid.valid() {
		t.Fatal("a valid command was refused")
	}
	for name, spoil := range map[string]func(*anchorSpec){
		"a relative directory":  func(a *anchorSpec) { a.Dir = "checkout" },
		"an unclean directory":  func(a *anchorSpec) { a.Dir = "/synthetic/../checkout" },
		"no command":            func(a *anchorSpec) { a.Command = "" },
		"a command with a NUL":  func(a *anchorSpec) { a.Command = "pnpm\x00dev" },
		"an oversized command":  func(a *anchorSpec) { a.Command = strings.Repeat("a", maxCommandBytes+1) },
		"a malformed variable":  func(a *anchorSpec) { a.Env = []string{"PATH"} },
		"too many variables":    func(a *anchorSpec) { a.Env = make([]string, 17) },
		"a variable with a NUL": func(a *anchorSpec) { a.Env = []string{"A=b\x00c"} },
	} {
		spec := valid
		spoil(&spec)
		if spec.valid() {
			t.Fatalf("%s was accepted", name)
		}
	}
}

// The anchor's pipes arrive inherited, without the close-on-exec flag. A
// command that inherited the status pipe would keep it open after the
// anchor's death.
func TestAnchorSealsItsInheritedDescriptorsBeforeItSpawns(t *testing.T) {
	inheritable := func(descriptor int) bool {
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(descriptor), syscall.F_GETFD, 0)
		if errno != 0 {
			t.Fatal(errno)
		}
		return flags&syscall.FD_CLOEXEC == 0
	}
	descriptors := [2]int{}
	// A plain pipe is what a child finds: both ends pass through an exec.
	if err := syscall.Pipe(descriptors[:]); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(descriptors[0])
	defer syscall.Close(descriptors[1])
	if !inheritable(descriptors[0]) || !inheritable(descriptors[1]) {
		t.Fatal("the synthetic pipe is not inheritable")
	}
	sealDescriptors(descriptors[0], descriptors[1])
	if inheritable(descriptors[0]) || inheritable(descriptors[1]) {
		t.Fatal("a sealed descriptor would pass on to the command")
	}
}
