//go:build darwin && cgo

package platform

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// executableChild is one copy of this test binary, started by the test and
// waiting until its standard input closes.
type executableChild struct {
	command *exec.Cmd
	input   io.WriteCloser
}

func (c *executableChild) stop() {
	c.input.Close()
	c.command.Wait()
}

// startExecutableChild returns nil when the system refuses to start the copy.
func startExecutableChild(t *testing.T, path string) *executableChild {
	t.Helper()
	command := exec.Command(path, "-test.run=^TestLiveExecutablePathOfOwnChildren$")
	command.Env = append(os.Environ(), "AID_LIVE_EXECUTABLE_CHILD=1")
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatalf("live executable check: a step failed (%T)", err)
	}
	if err = command.Start(); err != nil {
		input.Close()
		return nil
	}
	child := &executableChild{command: command, input: input}
	t.Cleanup(child.stop)
	return child
}

func copyExecutable(t *testing.T, from, to string) {
	t.Helper()
	source, err := os.Open(from)
	if err != nil {
		t.Fatalf("live executable check: a step failed (%T)", err)
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal("copy not created: ", len(to))
	}
	if _, err = io.Copy(target, source); err != nil {
		t.Fatal("copy not written")
	}
	if err = target.Close(); err != nil {
		t.Fatal("copy not closed")
	}
}

// startDeepExecutable copies binary to a file whose real path is exactly want
// bytes long and starts it. macOS takes no path of PATH_MAX bytes or more in
// one system call, also not through symbolic links, so the test walks into the
// directories one name at a time, starts the copy by a relative name and
// returns to where it was. It returns the real path as authored text and nil
// for the child when the copy could not be started.
func startDeepExecutable(t *testing.T, base, binary string, id, want int) (*executableChild, string) {
	t.Helper()
	const file = "/program"
	origin, err := os.Getwd()
	if err != nil {
		t.Fatalf("live executable check: a step failed (%T)", err)
	}
	defer func() {
		if err := os.Chdir(origin); err != nil {
			t.Fatal("working directory not restored")
		}
	}()
	real := filepath.Join(base, fmt.Sprintf("c%d", id))
	if err = os.Mkdir(real, 0o700); err != nil {
		t.Fatal("directory not created")
	}
	if err = os.Chdir(real); err != nil {
		t.Fatal("directory not entered")
	}
	for {
		room := want - len(real) - len(file)
		if room < 2 {
			break
		}
		n := min(room-1, 200)
		if room-1-n == 1 {
			n--
		}
		name := strings.Repeat("d", n)
		real += "/" + name
		if err = os.Mkdir(name, 0o700); err != nil {
			t.Fatal("directory not created at length ", len(real))
		}
		if err = os.Chdir(name); err != nil {
			t.Fatal("directory not entered at length ", len(real))
		}
	}
	real += file
	if len(real) != want {
		t.Fatal("authored length differs: ", len(real), want)
	}
	copyExecutable(t, binary, "."+file)
	return startExecutableChild(t, "."+file), real
}

// Opt-in: AID_LIVE_EXECUTABLE=1. It starts copies of this test binary below a
// private temporary directory and asks the kernel for the path of each child.
// No other process is read. It prints lengths and outcome classes, never a
// path. The outcome is recorded in plan 021 and decides what the README says
// about symbolic links and long paths.
func TestLiveExecutablePathOfOwnChildren(t *testing.T) {
	if os.Getenv("AID_LIVE_EXECUTABLE_CHILD") == "1" {
		io.Copy(io.Discard, os.Stdin)
		return
	}
	if os.Getenv("AID_LIVE_EXECUTABLE") != "1" {
		t.Skip("set AID_LIVE_EXECUTABLE=1 to start copies of the test binary and read their kernel-reported paths")
	}
	bridge, reason := newInspector()
	if bridge == nil {
		t.Fatal(reason)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("live executable check: a step failed (%T)", err)
	}
	// The temporary directory is itself reached through a system symbolic
	// link, so base is its resolved form.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("live executable check: a step failed (%T)", err)
	}
	classes := []string{"found", "gone", "denied", "limit", "failed", "incompatible"}
	read := func(name string, child *executableChild, started, real string, realLength int) (Outcome, int) {
		// The system stops a copy below a very long path shortly after its
		// start. One read comes at once, while such a copy may still exist; the
		// pause then lets the stop happen before the second read, not during it.
		_, early := bridge.Executable(child.command.Process.Pid)
		time.Sleep(300 * time.Millisecond)
		path, outcome := bridge.Executable(child.command.Process.Pid)
		relation := "none"
		switch {
		case outcome != Found:
		case real != "" && string(path) == real:
			relation = "the-resolved-path"
		case string(path) == started:
			relation = "the-path-it-was-started-with"
		default:
			relation = "another-path"
		}
		_, valid := cwdPath(path)
		// The child must still run, or a missing path would say nothing.
		if _, alive := bridge.Identity(child.command.Process.Pid); alive != Found {
			child.input.Close()
			ended := "it ended by itself"
			var exit *exec.ExitError
			if errors.As(child.command.Wait(), &exit) && exit.ProcessState != nil && !exit.Exited() {
				ended = "the system stopped it with a signal"
			}
			t.Logf("%-28s real-length=%d the copy does not run: %s; the read at its start answered %s", name, realLength, ended, classes[early])
			return Gone, 0
		}
		t.Logf("%-28s real-length=%d outcome=%s reports=%s reported-length=%d publishable=%v", name, realLength, classes[outcome], relation, len(path), outcome == Found && valid)
		return outcome, len(path)
	}

	// A program started by its real path, through a link to the file and
	// through a link to its directory.
	direct := filepath.Join(base, "direct")
	if err = os.Mkdir(direct, 0o700); err != nil {
		t.Fatalf("live executable check: a step failed (%T)", err)
	}
	program := filepath.Join(direct, "program")
	copyExecutable(t, binary, program)
	fileLink, directoryLink := filepath.Join(base, "file-link"), filepath.Join(base, "directory-link")
	if err = os.Symlink(program, fileLink); err != nil {
		t.Fatalf("live executable check: a step failed (%T)", err)
	}
	if err = os.Symlink(direct, directoryLink); err != nil {
		t.Fatalf("live executable check: a step failed (%T)", err)
	}
	for _, test := range []struct{ name, start string }{{"real-path", program}, {"link-to-file", fileLink}, {"link-to-directory", filepath.Join(directoryLink, "program")}} {
		child := startExecutableChild(t, test.start)
		if child == nil {
			t.Fatal(test.name, "not started")
		}
		if outcome, _ := read(test.name, child, test.start, program, len(program)); outcome != Found {
			t.Fatal(test.name, classes[outcome])
		}
		path, _ := bridge.Executable(child.command.Process.Pid)
		if string(path) != program {
			t.Fatal(test.name, "the kernel did not report the resolved path")
		}
		child.stop()
	}

	// Real path lengths around the three bounds: the 512 bytes a saved name
	// can key, PATH_MAX (1,024) and the bridge's buffer (4,096).
	for id, want := range []int{512, 513, 1000, 1023, 1024, 1025, 2000, 3000, 4000, 4095, 4096, 4097, 5000} {
		name := fmt.Sprint("length-", want)
		child, real := startDeepExecutable(t, base, binary, id, want)
		if child == nil {
			t.Logf("%-28s real-length=%d the system did not start the copy", name, want)
			if want < 1024 {
				t.Fatal("a copy below PATH_MAX was not started: ", want)
			}
			continue
		}
		outcome, reported := read(name, child, "./program", real, want)
		if want < 1024 && (outcome != Found || reported != want) {
			t.Fatal("a path below PATH_MAX was not reported whole: ", want, classes[outcome], reported)
		}
		child.stop()
	}

	// The file is renamed, then removed, while the program runs.
	child := startExecutableChild(t, program)
	if child == nil {
		t.Fatal("not started")
	}
	moved := filepath.Join(direct, "moved")
	if err = os.Rename(program, moved); err != nil {
		t.Fatalf("live executable check: a step failed (%T)", err)
	}
	read("renamed-while-running", child, program, moved, len(moved))
	if err = os.Remove(moved); err != nil {
		t.Fatalf("live executable check: a step failed (%T)", err)
	}
	read("removed-while-running", child, program, "", 0)
	child.stop()
}
