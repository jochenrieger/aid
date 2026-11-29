//go:build darwin && !cgo

package production

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManagedFilesRequireDarwinACLInspection(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "entry")
	put(t, p, []byte("original"), 0600)
	if data, err := readOptional(p, 32, os.Getuid(), 0600); err == nil || data != nil {
		t.Fatal("read managed bytes without ACL inspection")
	}
	if err := clearPrivateDirectoryACL(dir); err == nil {
		t.Fatal("reported ACL cleanup without native support")
	}
	if err := new(Operator).atomic(p, []byte("replacement"), 0600, "", ""); err == nil {
		t.Fatal("published a replacement without ACL inspection")
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "original" {
		t.Fatal("failed replacement changed original entry", err)
	}
}
