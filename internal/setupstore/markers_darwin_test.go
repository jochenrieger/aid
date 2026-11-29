//go:build darwin

package setupstore

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestNativeMarkersStayBoundToProvenDirectory(t *testing.T) {
	project := filepath.Join(nativeDirectory(t), "project")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	p := SystemPlatform()
	proof := must(p.Inspect(project))
	fd := must(openDirectory(project))
	defer syscall.Close(fd)
	if err := os.Rename(project, project+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".git"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if git, declared := markersAtFD(fd, project, proof.Evidence()); git || declared {
		t.Fatal("read markers from a replacement directory")
	}
	replacement, git, declared, err := p.InspectMarkers(project)
	if err != nil || replacement.Evidence() == proof.Evidence() || !git || declared {
		t.Fatal("replacement directory did not have its own proof and marker", err)
	}
}

func TestMarkerDirectoryOpenRefusesFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(nativeDirectory(t), "candidate")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		fd, err := openDirectory(path)
		if fd >= 0 {
			syscall.Close(fd)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotDirectory) {
			t.Fatalf("FIFO open error = %v, want ErrNotDirectory", err)
		}
	case <-time.After(time.Second):
		// Release an incorrect blocking FIFO open before the test returns.
		if fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			syscall.Close(fd)
		}
		t.Fatal("directory open blocked on a FIFO")
	}
}

func TestInspectMarkersRefusesSymlinkAndClassifiesErrors(t *testing.T) {
	base := nativeDirectory(t)
	realDir := filepath.Join(base, "real")
	if err := os.Mkdir(realDir, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	if fd, err := openDirectory(link); !errors.Is(err, ErrSymlink) {
		if fd >= 0 {
			syscall.Close(fd)
		}
		t.Fatalf("openDirectory(symlink) = %v, want ErrSymlink", err)
	}
	p := SystemPlatform()
	if _, _, _, err := p.InspectMarkers(link); !errors.Is(err, ErrSymlink) {
		t.Fatalf("InspectMarkers(symlink) = %v, want ErrSymlink", err)
	}
	if _, _, _, err := p.InspectMarkers(filepath.Join(base, "missing")); !errors.Is(err, ErrMissing) {
		t.Fatalf("InspectMarkers(missing) = %v, want ErrMissing", err)
	}
	file := filepath.Join(base, "plain")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := p.InspectMarkers(file); !errors.Is(err, ErrNotDirectory) {
		t.Fatalf("InspectMarkers(file) = %v, want ErrNotDirectory", err)
	}
}
