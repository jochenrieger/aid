package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// The setup and organization documents use the names file's primitive with
// their own names and limits. These tests pin the two openers; the
// replacement sequence itself is covered by the names tests.

func TestSetupDocumentsKeepTheirOwnNamesAndLimits(t *testing.T) {
	dir := namesDirectory(t)
	for _, test := range []struct {
		open        func(string) (*NamesFile, error)
		name, temp  string
		limit, want int
	}{
		{OpenSetup, SetupName, SetupTempName, SetupSizeLimit, 2 << 20},
		{OpenWorkOrganization, WorkOrganizationName, WorkOrganizationTempName, WorkOrganizationSizeLimit, 1 << 20},
	} {
		if test.limit != test.want {
			t.Fatal("the limit is not the contract's", test.name)
		}
		file, err := test.open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if data, exists, err := file.Load(); err != nil || exists || data != nil {
			t.Fatal("a missing document is not revision 0", test.name, err)
		}
		if err := file.Replace([]byte("synthetic")); err != nil || loadedNames(t, file) != "synthetic" {
			t.Fatal("the document was not replaced", test.name, err)
		}
		info, err := os.Lstat(filepath.Join(dir, test.name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("the document is not private", test.name)
		}
		if err := file.Replace(make([]byte, test.limit+1)); !errors.Is(err, ErrNamesOversize) {
			t.Fatal("content beyond the limit was written", test.name, err)
		}
		// An unsafe temp entry under the document's own temp name refuses the open.
		if err := os.Symlink(filepath.Join(dir, test.name), filepath.Join(dir, test.temp)); err != nil {
			t.Fatal(err)
		}
		if _, err := test.open(dir); !errors.Is(err, ErrNamesUnsafe) {
			t.Fatal("a linked temp name was accepted", test.name, err)
		}
		os.Remove(filepath.Join(dir, test.temp))
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatal("the openers wrote something besides their two documents")
	}
}
