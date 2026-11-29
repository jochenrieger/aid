package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO swapped in for a private file must neither pass nor hold the open.
// The stat of the private open reports it unsafe, and the open behind it, the
// only one the names, the ledger and the token use, returns at once without a
// writer and hands over a descriptor the check rejects, so a replacement race
// cannot stall a read or the shutdown.
func TestPrivateOpenFIFOReplacementNeverBlocks(t *testing.T) {
	name := filepath.Join(t.TempDir(), "private.json")
	if err := syscall.Mkfifo(name, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 2)
	go func() {
		file, err := openPrivate(name, os.O_RDONLY)
		if file != nil {
			file.Close()
		}
		done <- fmt.Sprintf("private unsafe=%v", errors.Is(err, errPrivateFileUnsafe))
	}()
	go func() {
		file, err := openNoFollow(name, os.O_RDONLY, 0600)
		if err != nil {
			done <- "open " + err.Error()
			return
		}
		info, err := file.Stat()
		file.Close()
		if err != nil {
			done <- "stat " + err.Error()
			return
		}
		done <- fmt.Sprintf("open regular=%v", info.Mode().IsRegular())
	}()
	results := map[string]bool{}
	deadline := time.After(2 * time.Second)
	for len(results) < 2 {
		select {
		case result := <-done:
			results[result] = true
		case <-deadline:
			t.Fatal("a FIFO held the private open", results)
		}
	}
	if !results["private unsafe=true"] || !results["open regular=false"] {
		t.Fatal("unexpected outcomes", results)
	}
}
