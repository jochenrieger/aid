package state

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// ledgerDirectory is an existing private directory without any state in it.
func ledgerDirectory(t *testing.T) string {
	t.Helper()
	if !LedgerPersistent() {
		t.Skip("the ledger persists on darwin only")
	}
	dir := stateDirectory(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func ledgerHeaderLine(text string) []byte {
	line := bytes.Repeat([]byte{' '}, LedgerHeaderSize)
	copy(line, text)
	line[LedgerHeaderSize-1] = '\n'
	return line
}

// scanLedger collects the header and the accepted lines.
func scanLedger(t *testing.T, file *LedgerFile, accept func(string) bool) (LedgerScan, []string, error) {
	t.Helper()
	lines := []string{}
	scan, err := file.Scan(func([]byte) bool { return true }, func(line []byte) bool {
		if accept != nil && !accept(string(line)) {
			return false
		}
		lines = append(lines, string(line))
		return true
	})
	return scan, lines, err
}

func openTestLedger(t *testing.T, dir string) *LedgerFile {
	t.Helper()
	file, err := OpenLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return file
}

func TestLedgerNotPersistentOutsideDarwin(t *testing.T) {
	if LedgerPersistent() {
		t.Skip("darwin persists the ledger")
	}
	dir := stateDirectory(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if file, err := OpenLedger(dir); file != nil || !errors.Is(err, ErrLedgerNotPersistent) {
		t.Fatal("a ledger file was opened", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("the in-memory mode touched the directory")
	}
}

func TestLedgerOpenCreateScanAppendAndTruncate(t *testing.T) {
	dir := ledgerDirectory(t)
	if _, err := OpenLedger(filepath.Join(dir, "missing")); !errors.Is(err, ErrStateDirectoryMissing) {
		t.Fatal("a missing directory was accepted or created", err)
	}
	file := openTestLedger(t, dir)
	name := filepath.Join(dir, LedgerName)
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != 0 || file.Size() != 0 {
		t.Fatal("the new ledger is not an empty private file", err)
	}
	scan, lines, err := scanLedger(t, file, nil)
	if err != nil || scan.Header != nil || scan.End != 0 || scan.Torn || scan.Bad || len(lines) != 0 {
		t.Fatal("an empty file must scan as new", scan, err)
	}

	header := ledgerHeaderLine(`{"format":1}`)
	if err = file.Replace(append(append([]byte{}, header...), "one\ntwo\n"...)); err != nil {
		t.Fatal(err)
	}
	if err = file.Append([][]byte{[]byte("three"), []byte("four")}); err != nil {
		t.Fatal(err)
	}
	if err = file.Sync(); err != nil {
		t.Fatal(err)
	}
	scan, lines, err = scanLedger(t, file, nil)
	if err != nil || !bytes.Equal(scan.Header, header) || strings.Join(lines, ",") != "one,two,three,four" || scan.Torn || scan.Bad || scan.End != file.Size() || scan.End != int64(LedgerHeaderSize+19) {
		t.Fatal("scan after replace and append", scan.End, lines, err)
	}
	if info, err = os.Lstat(name); err != nil || info.Mode().Perm() != 0600 || info.Size() != file.Size() {
		t.Fatal("the replaced ledger is not private", err)
	}
	if _, err = os.Lstat(filepath.Join(dir, LedgerTempName)); !os.IsNotExist(err) {
		t.Fatal("the temp file outlived the compaction")
	}

	// A header callback that refuses the file stops the read before any line.
	seen := 0
	scan, err = file.Scan(func([]byte) bool { return false }, func([]byte) bool { seen++; return true })
	if err != nil || scan.Header == nil || seen != 0 || scan.End != LedgerHeaderSize {
		t.Fatal("a refused header was read past", err)
	}

	// A refused line ends the readable prefix.
	scan, lines, err = scanLedger(t, file, func(line string) bool { return line != "three" })
	if err != nil || !scan.Bad || scan.Torn || strings.Join(lines, ",") != "one,two" || scan.End != int64(LedgerHeaderSize+8) {
		t.Fatal("a bad interior line", scan.End, lines, err)
	}

	// An unterminated tail is torn, not bad, and is cut in place.
	raw, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw.WriteString(`{"sequence":9,"ki`)
	raw.Close()
	scan, lines, err = scanLedger(t, file, nil)
	if err != nil || !scan.Torn || scan.Bad || len(lines) != 4 || scan.End != int64(LedgerHeaderSize+19) {
		t.Fatal("a torn final line", scan, lines, err)
	}
	// This descriptor did not write the tail, so it learns the size by reopening.
	file.Close()
	file = openTestLedger(t, dir)
	if file.Truncate(LedgerHeaderSize-1) == nil || file.Truncate(file.Size()+1) == nil {
		t.Fatal("a cut inside the header or past the end was accepted")
	}
	if err = file.Truncate(scan.End); err != nil {
		t.Fatal(err)
	}
	if scan, lines, err = scanLedger(t, file, nil); err != nil || scan.Torn || len(lines) != 4 || file.Size() != scan.End {
		t.Fatal("the torn tail was not cut", scan, err)
	}
	if err = file.Append([][]byte{[]byte("five")}); err != nil {
		t.Fatal(err)
	}
	if _, lines, _ = scanLedger(t, file, nil); strings.Join(lines, ",") != "one,two,three,four,five" {
		t.Fatal("append after the cut", lines)
	}
}

func TestLedgerBoundsOfLinesAndSize(t *testing.T) {
	dir := ledgerDirectory(t)
	file := openTestLedger(t, dir)
	name := filepath.Join(dir, LedgerName)
	header := ledgerHeaderLine("{}")
	longest := strings.Repeat("x", LedgerLineLimit-1)
	if err := file.Replace(append(append([]byte{}, header...), "first\n"...)); err != nil {
		t.Fatal(err)
	}
	if err := file.Append([][]byte{[]byte(longest)}); err != nil {
		t.Fatal("a line of exactly the limit was refused", err)
	}
	size := file.Size()
	for _, lines := range [][][]byte{{[]byte(longest + "x")}, {[]byte("fits"), []byte("two\nlines")}} {
		if err := file.Append(lines); !errors.Is(err, ErrLedgerOversize) || file.Size() != size {
			t.Fatal("an oversize or multi-line entry was written", err)
		}
	}
	scan, lines, err := scanLedger(t, file, nil)
	if err != nil || scan.Bad || scan.Torn || len(lines) != 2 || lines[1] != longest {
		t.Fatal("a line of exactly the limit was not read", len(lines), err)
	}

	// A longer line on disk ends the readable prefix.
	content := append(append([]byte{}, header...), "first\n"+longest+"xx\nlast\n"...)
	if err = os.WriteFile(name, content, 0600); err != nil {
		t.Fatal(err)
	}
	if scan, lines, err = scanLedger(t, file, nil); err != nil || !scan.Bad || len(lines) != 1 || scan.End != int64(LedgerHeaderSize+6) {
		t.Fatal("an overlong line", scan.End, len(lines), err)
	}

	// The append that would pass the hard limit is refused before any byte.
	if err = os.WriteFile(name, append(append([]byte{}, header...), bytes.Repeat([]byte("0123456\n"), (LedgerSizeLimit-LedgerHeaderSize)/8)...), 0600); err != nil {
		t.Fatal(err)
	}
	file.Close()
	file = openTestLedger(t, dir)
	if file.Size() != LedgerSizeLimit {
		t.Fatal("the fixture is not at the limit", file.Size())
	}
	if _, _, err = scanLedger(t, file, nil); err != nil {
		t.Fatal("a file of exactly the limit must be readable", err)
	}
	if err = file.Append([][]byte{[]byte("x")}); !errors.Is(err, ErrLedgerOversize) || file.Size() != LedgerSizeLimit {
		t.Fatal("an append passed the hard limit", err)
	}
	if err = file.Replace(make([]byte, LedgerSizeLimit+1)); !errors.Is(err, ErrLedgerOversize) {
		t.Fatal("a compaction passed the hard limit", err)
	}
	if err = os.WriteFile(name, make([]byte, LedgerSizeLimit+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = scanLedger(t, file, nil); !errors.Is(err, ErrLedgerOversize) {
		t.Fatal("an oversize file was read", err)
	}
	for _, short := range [][]byte{[]byte("short"), bytes.Repeat([]byte("x"), LedgerHeaderSize)} {
		if err = os.WriteFile(name, short, 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err = scanLedger(t, file, nil); !errors.Is(err, ErrLedgerUnreadable) {
			t.Fatal("a short or unterminated header was read", err)
		}
	}
}

func TestLedgerUnsafeFilesAreReportedNotRepaired(t *testing.T) {
	for _, target := range []string{"mode", "symlink", "directory"} {
		t.Run(target, func(t *testing.T) {
			dir := ledgerDirectory(t)
			name := filepath.Join(dir, LedgerName)
			other := filepath.Join(filepath.Dir(dir), "elsewhere")
			switch target {
			case "mode":
				if err := os.WriteFile(name, []byte("kept"), 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.WriteFile(other, []byte("kept"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(other, name); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(name, 0700); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Lstat(name)
			if err != nil {
				t.Fatal(err)
			}
			if file, err := OpenLedger(dir); file != nil || !errors.Is(err, ErrLedgerUnsafe) {
				t.Fatal("an unsafe ledger was opened", err)
			}
			after, err := os.Lstat(name)
			if err != nil || after.Mode() != before.Mode() {
				t.Fatal("the unsafe file was repaired or removed")
			}
			if target == "symlink" {
				if data, err := os.ReadFile(other); err != nil || string(data) != "kept" {
					t.Fatal("the link target was touched")
				}
			}
		})
	}
	t.Run("unsafe directory", func(t *testing.T) {
		dir := ledgerDirectory(t)
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if file, err := OpenLedger(dir); file != nil || err == nil {
			t.Fatal("a ledger was opened in a directory that is not private")
		}
		if _, err := os.Lstat(filepath.Join(dir, LedgerName)); !os.IsNotExist(err) {
			t.Fatal("a ledger was created in an unsafe directory")
		}
	})
}

func TestLedgerCompactionTempFileAndHeaderRewrite(t *testing.T) {
	dir := ledgerDirectory(t)
	file := openTestLedger(t, dir)
	name, temp := filepath.Join(dir, LedgerName), filepath.Join(dir, LedgerTempName)
	header := ledgerHeaderLine(`{"sequenceFloor":4}`)
	content := append(append([]byte{}, header...), "one\ntwo\n"...)
	if err := file.Replace(content); err != nil {
		t.Fatal(err)
	}

	// A stale temp file blocks the exclusive create and stays as it is until
	// it is removed as this user's own leftover.
	if err := os.WriteFile(temp, []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := file.Replace(append(append([]byte{}, header...), "replaced\n"...)); !errors.Is(err, ErrLedgerWriteFailed) {
		t.Fatal("a compaction overwrote an existing temp file", err)
	}
	if data, err := os.ReadFile(temp); err != nil || string(data) != "stale" {
		t.Fatal("the failed compaction touched the temp file it did not create")
	}
	if data, err := os.ReadFile(name); err != nil || !bytes.Equal(data, content) {
		t.Fatal("the failed compaction changed the ledger")
	}
	if removed, err := file.RemoveStaleTemp(); err != nil || !removed {
		t.Fatal("the stale temp file was not removed", err)
	}
	if removed, err := file.RemoveStaleTemp(); err != nil || removed {
		t.Fatal("removing nothing must succeed", err)
	}

	// A temp name that is not this user's private file is reported and kept.
	other := filepath.Join(filepath.Dir(dir), "elsewhere")
	if err := os.WriteFile(other, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, temp); err != nil {
		t.Fatal(err)
	}
	if removed, err := file.RemoveStaleTemp(); removed || !errors.Is(err, ErrLedgerUnsafe) {
		t.Fatal("an unsafe temp entry was removed", err)
	}
	// A compaction did not create it either: it fails and leaves the entry.
	if err := file.Replace(append(append([]byte{}, header...), "replaced\n"...)); !errors.Is(err, ErrLedgerWriteFailed) {
		t.Fatal("a compaction wrote through an unsafe temp entry", err)
	}
	if info, err := os.Lstat(temp); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the unsafe temp entry is gone")
	}
	if data, err := os.ReadFile(other); err != nil || string(data) != "kept" {
		t.Fatal("the link target was touched")
	}
	if data, err := os.ReadFile(name); err != nil || !bytes.Equal(data, content) {
		t.Fatal("the failed compaction changed the ledger")
	}
	if err := os.Remove(temp); err != nil {
		t.Fatal(err)
	}

	// The descriptor is reopened: a later append lands in the renamed file.
	if err := file.Replace(append(append([]byte{}, header...), "kept\n"...)); err != nil {
		t.Fatal(err)
	}
	if err := file.Append([][]byte{[]byte("appended")}); err != nil {
		t.Fatal(err)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(name); err != nil || string(data[LedgerHeaderSize:]) != "kept\nappended\n" {
		t.Fatal("the append went to the replaced file")
	}

	// The header is rewritten in place: same length, same lines.
	next := ledgerHeaderLine(`{"sequenceFloor":6,"dropped":2}`)
	for _, invalid := range [][]byte{next[:LedgerHeaderSize-1], append(append([]byte{}, next...), '\n'), bytes.Repeat([]byte{' '}, LedgerHeaderSize)} {
		if file.WriteHeader(invalid) == nil {
			t.Fatal("a header of another width or without its newline was written")
		}
	}
	if err := file.WriteHeader(next); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(name)
	if err != nil || !bytes.Equal(data[:LedgerHeaderSize], next) || string(data[LedgerHeaderSize:]) != "kept\nappended\n" || int64(len(data)) != file.Size() {
		t.Fatal("the header rewrite changed more than the header", err)
	}
	if err := file.Append([][]byte{[]byte("after")}); err != nil {
		t.Fatal(err)
	}
	if data, err = os.ReadFile(name); err != nil || string(data[LedgerHeaderSize:]) != "kept\nappended\nafter\n" {
		t.Fatal("an append after the header rewrite did not land at the end")
	}
}

func TestLedgerLockOnlyHelperAndClear(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission and symlink checks")
	}
	dir := stateDirectory(t)
	if _, err := LockLedger(dir); !errors.Is(err, ErrStateDirectoryMissing) {
		t.Fatal("a missing directory was locked", err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal("the lock-only helper created the directory")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, LedgerName), []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LockLedger(dir); !errors.Is(err, ErrInstanceLockMissing) {
		t.Fatal("a directory without instance.lock was locked", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal("the lock-only helper created or removed something")
	}
	if err := os.Remove(filepath.Join(dir, LedgerName)); err != nil {
		t.Fatal(err)
	}

	running, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(dir), "elsewhere")
	if err = os.WriteFile(other, []byte("link target"), 0600); err != nil {
		t.Fatal(err)
	}
	// An unsafe ledger and a symlinked temp file: clear removes the entries
	// themselves, whatever they are.
	if err = os.WriteFile(filepath.Join(dir, LedgerName), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(other, filepath.Join(dir, LedgerTempName)); err != nil {
		t.Fatal(err)
	}
	if _, err = LockLedger(dir); !errors.Is(err, ErrStateDirectoryInUse) {
		t.Fatal("clear took the lock of a running dashboard", err)
	}
	if _, err = os.Lstat(filepath.Join(dir, LedgerName)); err != nil {
		t.Fatal("the ledger was removed while the lock was held")
	}
	if err = running.Close(); err != nil {
		t.Fatal(err)
	}

	lock, err := LockLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := Open(dir, ""); err == nil {
		again.Close()
		t.Fatal("a dashboard started while clear held the lock")
	}
	link, err := os.Lstat(filepath.Join(dir, LedgerTempName))
	if err != nil {
		t.Fatal(err)
	}
	files, err := lock.Files()
	if err != nil || len(files) != 2 || files[0] != (LedgerRemoval{Name: LedgerName, Bytes: 10}) || files[1] != (LedgerRemoval{Name: LedgerTempName, Bytes: link.Size()}) {
		t.Fatal("files to clear", files, err)
	}
	removed, err := lock.Clear()
	if err != nil || len(removed) != 2 || removed[0] != files[0] || removed[1] != files[1] {
		t.Fatal("removed files", removed, err)
	}
	for _, name := range []string{LedgerName, LedgerTempName} {
		if _, err = os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatal("clear left", name)
		}
	}
	if data, err := os.ReadFile(other); err != nil || string(data) != "link target" {
		t.Fatal("removing the symlink touched its target")
	}
	for _, name := range []string{"instance.lock", "installation.json", "auth.token"} {
		if _, err = os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Fatal("clear removed", name)
		}
	}
	if removed, err = lock.Clear(); err != nil || len(removed) != 0 {
		t.Fatal("clearing nothing must succeed", removed, err)
	}
	if err = lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err = lock.Close(); err != nil {
		t.Fatal("closing twice", err)
	}
	reopened, err := Open(dir, "")
	if err != nil {
		t.Fatal("the lock was not released", err)
	}
	reopened.Close()
}

func TestLedgerClearSyncsTheDirectoryAndReportsAFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission and symlink checks")
	}
	dir := stateDirectory(t)
	stopped, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = stopped.Close(); err != nil {
		t.Fatal(err)
	}
	lock, err := LockLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	name := filepath.Join(dir, LedgerName)
	sync := syncDirectory
	t.Cleanup(func() { syncDirectory = sync })
	synced := []string{}
	syncDirectory = func(directory string) error {
		// The sync follows the removal.
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Error("the directory was synced before the ledger was removed")
		}
		synced = append(synced, directory)
		return sync(directory)
	}

	// Nothing removed leaves nothing to make durable.
	if removed, err := lock.Clear(); err != nil || len(removed) != 0 || len(synced) != 0 {
		t.Fatal("clearing nothing", removed, synced, err)
	}
	if err = os.WriteFile(name, []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	if removed, err := lock.Clear(); err != nil || len(removed) != 1 || len(synced) != 1 || synced[0] != dir {
		t.Fatal("the removal was not synced", removed, synced, err)
	}

	// A failing sync is reported together with what was removed.
	if err = os.WriteFile(name, []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	syncDirectory = func(string) error { return errors.New("synthetic sync failure") }
	removed, err := lock.Clear()
	if err == nil || len(removed) != 1 || removed[0] != (LedgerRemoval{Name: LedgerName, Bytes: 10}) {
		t.Fatal("a failed directory sync was not reported", removed, err)
	}
	if _, err = os.Lstat(name); !os.IsNotExist(err) {
		t.Fatal("clear left the ledger")
	}
}

func TestLedgerDirectorySyncRefusesSymlinksAndFiles(t *testing.T) {
	dir := ledgerDirectory(t)
	for _, link := range []bool{false, true} {
		path := filepath.Join(dir, "entry")
		if link {
			if err := os.Symlink(dir, path); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := syncDirectory(path); err == nil {
			t.Fatal("synced a path that was not itself a directory")
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := syncDirectory(dir); err != nil {
		t.Fatal(err)
	}
}

func TestLedgerFailedReplaceInvalidatesOldAppendHandle(t *testing.T) {
	for _, step := range []string{"directory sync", "reopen"} {
		t.Run(step, func(t *testing.T) {
			dir := ledgerDirectory(t)
			file, err := OpenLedger(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			old := file.file
			header := ledgerHeaderLine("replacement")
			savedSync := syncDirectory
			defer func() { syncDirectory = savedSync }()
			replacement := file.name
			syncDirectory = func(string) error {
				if step == "directory sync" {
					return errors.New("synthetic directory sync failure")
				}
				replacement = file.name + ".saved"
				return os.Rename(file.name, replacement)
			}
			if err := file.Replace(header); !errors.Is(err, ErrLedgerWriteFailed) {
				t.Fatal(err)
			}
			if file.file != nil || old.Sync() == nil || !errors.Is(file.Append([][]byte{[]byte("stale")}), ErrLedgerWriteFailed) {
				t.Fatal("failed replacement left a usable stale append handle")
			}
			if got, err := os.ReadFile(replacement); err != nil || !bytes.Equal(got, header) {
				t.Fatal("replacement did not survive", err)
			}
		})
	}
}

func TestLedgerPartialAppendKeepsLastKnownSize(t *testing.T) {
	file, err := OpenLedger(ledgerDirectory(t))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := file.Replace(ledgerHeaderLine("original")); err != nil {
		t.Fatal(err)
	}
	before := file.Size()
	err = file.appendLines([][]byte{[]byte("synthetic line")}, func(data []byte) (int, error) {
		n, err := file.file.Write(data[:2])
		if err != nil {
			return n, err
		}
		return n, errors.New("synthetic partial append")
	})
	if !errors.Is(err, ErrLedgerWriteFailed) || file.Size() != before || file.file != nil {
		t.Fatalf("partial append advanced the ledger or retained its writer: size %d, error %v", file.Size(), err)
	}
}

// A ledger that was removed or replaced while open is not written again.
func TestLedgerReplaceRefusesARemovedOrReplacedFile(t *testing.T) {
	content := append(ledgerHeaderLine("new"), []byte("kept\n")...)
	for _, replaced := range []bool{false, true} {
		dir := ledgerDirectory(t)
		file := openTestLedger(t, dir)
		name := filepath.Join(dir, LedgerName)
		if err := file.Replace(append(ledgerHeaderLine("old"), []byte("secret\n")...)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		if replaced {
			if err := os.WriteFile(name, []byte("another file"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := file.Replace(content); !errors.Is(err, ErrLedgerWriteFailed) {
			t.Fatal("a removed ledger was written again", replaced, err)
		}
		data, err := os.ReadFile(name)
		if replaced && string(data) != "another file" || !replaced && !os.IsNotExist(err) {
			t.Fatal("the name was touched", replaced, string(data), err)
		}
		if _, err := os.Lstat(filepath.Join(dir, LedgerTempName)); !os.IsNotExist(err) {
			t.Fatal("the temp file stayed", err)
		}
	}
}
