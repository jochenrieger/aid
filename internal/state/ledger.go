package state

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// The retained-history ledger is one private JSON-lines file in the state
// directory: a fixed-width header line followed by entry lines. This file
// holds its file primitives only. What a header or a line means, and which
// sanitised observation changes are written, is the collector's business.
// Persistence is darwin only: elsewhere OpenLedger reports
// ErrLedgerNotPersistent and the collector keeps its ledger in memory.

const (
	LedgerName     = "history.jsonl"
	LedgerTempName = "history.jsonl.tmp"
	// LedgerHeaderSize is the width of the header line, newline included.
	LedgerHeaderSize = 512
	// LedgerLineLimit bounds one entry line, newline included.
	LedgerLineLimit = 8 << 10
	// LedgerSizeLimit is the hard limit of the reader. The writer keeps the
	// file below it.
	LedgerSizeLimit = 5 << 20
)

var (
	// ErrLedgerUnsafe reports a file that is not a private regular file of
	// this user: a symlink, another type, another mode or another owner.
	// Nothing is repaired.
	ErrLedgerUnsafe        = errors.New("ledger-unsafe-file")
	ErrLedgerOversize      = errors.New("ledger-oversize")
	ErrLedgerUnreadable    = errors.New("ledger-unreadable")
	ErrLedgerWriteFailed   = errors.New("ledger-write-failed")
	ErrLedgerNotPersistent = errors.New("ledger-not-persistent")
	// The lock-only helper creates nothing, so both absences are errors.
	ErrStateDirectoryMissing = errors.New("state-directory-missing")
	ErrInstanceLockMissing   = errors.New("instance-lock-missing")
	ErrStateDirectoryInUse   = errors.New("state-directory-in-use")
)

// LedgerPersistent reports whether this platform keeps the ledger on disk.
func LedgerPersistent() bool { return runtime.GOOS == "darwin" }

// existingDirectory applies the checks of secureDirectory to a directory that
// must already exist. It creates and repairs nothing.
func existingDirectory(directory string) (string, error) {
	abs, err := filepath.Abs(directory)
	if err != nil {
		return "", errors.New("state-directory-invalid")
	}
	info, err := os.Lstat(abs)
	if os.IsNotExist(err) {
		return "", ErrStateDirectoryMissing
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("state-directory-unsafe")
	}
	canonical, err := canonicalParent(abs)
	if err != nil {
		return "", err
	}
	info, err = os.Lstat(canonical)
	if os.IsNotExist(err) {
		return "", ErrStateDirectoryMissing
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !privateMode(info, 0700) || !owned(info) {
		return "", errors.New("state-directory-unsafe")
	}
	f, err := openNoFollow(canonical, os.O_RDONLY, 0)
	if err != nil {
		return "", errors.New("state-directory-unsafe")
	}
	defer f.Close()
	held, err := f.Stat()
	if err != nil || !os.SameFile(info, held) || !privateMode(held, 0700) || !owned(held) || !NoACLGrants(f) {
		return "", errors.New("state-directory-unsafe")
	}
	return canonical, nil
}

// inspectPrivate is the unsafe-file check. It reports whether a name exists
// and, with ErrLedgerUnsafe, that it is not a private regular file of this
// user. It only reports and never repairs.
func inspectPrivate(filename string) (bool, error) {
	info, err := os.Lstat(filename)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, ErrLedgerUnreadable
	}
	if !info.Mode().IsRegular() || !privateMode(info, 0600) || !owned(info) {
		return true, ErrLedgerUnsafe
	}
	return true, nil
}

// openLedgerFile opens the ledger through the private-open helper and maps
// its outcomes to the ledger errors.
func openLedgerFile(filename string, flags int) (*os.File, error) {
	if _, err := inspectPrivate(filename); err != nil {
		return nil, err
	}
	file, err := openPrivate(filename, flags)
	if err != nil {
		if errors.Is(err, errPrivateFileUnsafe) {
			return nil, ErrLedgerUnsafe
		}
		return nil, ErrLedgerUnreadable
	}
	return file, nil
}

// LedgerFile is the open ledger. It is not safe for concurrent use: one
// writer owns it.
type LedgerFile struct {
	directory, name, temp string
	file                  *os.File
	size                  int64
}

// OpenLedger opens or creates history.jsonl in the private state directory,
// which must exist. The caller holds the instance lock for as long as the
// ledger is open. The descriptor appends; a new file is empty and has no
// header yet.
func OpenLedger(directory string) (*LedgerFile, error) {
	if !LedgerPersistent() {
		return nil, ErrLedgerNotPersistent
	}
	directory, err := existingDirectory(directory)
	if err != nil {
		return nil, err
	}
	name := filepath.Join(directory, LedgerName)
	file, err := openLedgerFile(name, os.O_WRONLY|os.O_APPEND|os.O_CREATE)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, ErrLedgerUnreadable
	}
	return &LedgerFile{directory: directory, name: name, temp: filepath.Join(directory, LedgerTempName), file: file, size: info.Size()}, nil
}

// Size is the length of the file as this descriptor left it.
func (f *LedgerFile) Size() int64 { return f.size }

// LedgerScan is the outcome of one bounded read.
type LedgerScan struct {
	// Header is the header line, nil for an empty file.
	Header []byte
	// End is the offset behind the last accepted line.
	End int64
	// Torn reports an unterminated tail behind End: a write that never
	// finished.
	Torn bool
	// Bad reports a terminated line that was refused or exceeds the line
	// limit. Reading stopped in front of it.
	Bad bool
}

// Scan streams the file with bounded memory. An empty file yields no header.
// header receives the header line and stops the read by returning false; accept
// receives each further line without its newline, valid only during the call,
// and ends the readable prefix by returning false. A file beyond the size
// limit is ErrLedgerOversize; a short or unterminated header and a failing
// read are ErrLedgerUnreadable.
func (f *LedgerFile) Scan(header func(line []byte) bool, accept func(line []byte) bool) (LedgerScan, error) {
	var scan LedgerScan
	file, err := openLedgerFile(f.name, os.O_RDONLY)
	if err != nil {
		return scan, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return scan, ErrLedgerUnreadable
	}
	if info.Size() > LedgerSizeLimit {
		return scan, ErrLedgerOversize
	}
	if info.Size() == 0 {
		return scan, nil
	}
	reader := bufio.NewReaderSize(io.LimitReader(file, LedgerSizeLimit+1), LedgerLineLimit)
	line := make([]byte, LedgerHeaderSize)
	if _, err = io.ReadFull(reader, line); err != nil || line[LedgerHeaderSize-1] != '\n' {
		return scan, ErrLedgerUnreadable
	}
	scan.Header, scan.End = line, LedgerHeaderSize
	if !header(line) {
		return scan, nil
	}
	for {
		line, err = reader.ReadSlice('\n')
		switch {
		case err == nil:
			if !accept(line[:len(line)-1]) {
				scan.Bad = true
				return scan, nil
			}
			scan.End += int64(len(line))
		case errors.Is(err, io.EOF):
			scan.Torn = len(line) > 0
			return scan, nil
		case errors.Is(err, bufio.ErrBufferFull):
			scan.Bad = true
			return scan, nil
		default:
			return scan, ErrLedgerUnreadable
		}
		// The file grew past the limit while it was read.
		if scan.End > LedgerSizeLimit {
			return scan, ErrLedgerOversize
		}
	}
}

// Truncate cuts a torn tail in place and syncs.
func (f *LedgerFile) Truncate(size int64) error {
	if f.file == nil || size < LedgerHeaderSize || size > f.size {
		return ErrLedgerWriteFailed
	}
	if f.file.Truncate(size) != nil || f.file.Sync() != nil {
		return ErrLedgerWriteFailed
	}
	f.size = size
	return nil
}

// Append writes whole lines with one write and does not sync. Each line comes
// without its newline. A line beyond the line limit, or an append that would
// take the file beyond the reader's hard limit, is refused before any byte is
// written.
func (f *LedgerFile) Append(lines [][]byte) error {
	if f.file == nil {
		return ErrLedgerWriteFailed
	}
	return f.appendLines(lines, f.file.Write)
}

func (f *LedgerFile) appendLines(lines [][]byte, write func([]byte) (int, error)) error {
	total := 0
	for _, line := range lines {
		if len(line)+1 > LedgerLineLimit || bytes.IndexByte(line, '\n') >= 0 {
			return ErrLedgerOversize
		}
		total += len(line) + 1
	}
	if total == 0 {
		return nil
	}
	if f.size+int64(total) > LedgerSizeLimit {
		return ErrLedgerOversize
	}
	buffer := make([]byte, 0, total)
	for _, line := range lines {
		buffer = append(append(buffer, line...), '\n')
	}
	written, err := write(buffer)
	if err != nil || written != len(buffer) {
		if written > 0 {
			// The durable size is unknown until a fresh scan of the tail.
			_ = f.Close()
		}
		return ErrLedgerWriteFailed
	}
	f.size += int64(written)
	return nil
}

// Sync makes the appended lines durable.
func (f *LedgerFile) Sync() error {
	if f.file == nil || f.file.Sync() != nil {
		return ErrLedgerWriteFailed
	}
	return nil
}

// syncDirectory makes a rename or a removal inside the directory durable. It
// is a variable so a test can stand in for a failing sync.
var syncDirectory = func(directory string) error {
	file, err := openForDirectorySync(directory)
	if err != nil {
		return err
	}
	err = file.Sync()
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

// Replace is the compaction writer. It writes the complete new content to
// history.jsonl.tmp with the exclusive-create and fsync helper, renames it
// over the ledger, syncs the directory and reopens the append descriptor. A
// failure before the rename leaves the old ledger as it was. A ledger that was
// removed or replaced while open is never written again: the user deletes its
// history that way, and the retained entries must not come back.
func (f *LedgerFile) Replace(content []byte) error {
	if len(content) < LedgerHeaderSize || len(content) > LedgerSizeLimit {
		return ErrLedgerOversize
	}
	if f.file == nil {
		return ErrLedgerWriteFailed
	}
	// A temp entry that is there already is not this call's and stays.
	if exists, err := inspectPrivate(f.temp); exists || err != nil {
		return ErrLedgerWriteFailed
	}
	if err := writeNew(f.temp, content); err != nil {
		return ErrLedgerWriteFailed
	}
	// Checked last, so that a removal during the write above counts as well.
	if !f.named() || os.Rename(f.temp, f.name) != nil {
		os.Remove(f.temp)
		return ErrLedgerWriteFailed
	}
	// The old descriptor now names an unlinked inode. Invalidate it even
	// when syncing the replacement or reopening the new ledger fails.
	_ = f.Close()
	if syncDirectory(f.directory) != nil {
		return ErrLedgerWriteFailed
	}
	file, err := openLedgerFile(f.name, os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return ErrLedgerWriteFailed
	}
	f.file, f.size = file, int64(len(content))
	return nil
}

// named reports that the ledger's name still leads to the open file.
func (f *LedgerFile) named() bool {
	held, err := f.file.Stat()
	if err != nil {
		return false
	}
	present, err := os.Lstat(f.name)
	return err == nil && os.SameFile(held, present)
}

// WriteHeader rewrites the header line in place with one synced write of
// exactly LedgerHeaderSize bytes. It uses its own descriptor because the
// append descriptor cannot write at an offset.
func (f *LedgerFile) WriteHeader(header []byte) error {
	if f.file == nil || len(header) != LedgerHeaderSize || header[LedgerHeaderSize-1] != '\n' || f.size < LedgerHeaderSize {
		return ErrLedgerWriteFailed
	}
	// A file that replaced the ledger under its name is not the ledger.
	if !f.named() {
		return ErrLedgerWriteFailed
	}
	file, err := openLedgerFile(f.name, os.O_WRONLY)
	if err != nil {
		return ErrLedgerWriteFailed
	}
	if _, err = file.WriteAt(header, 0); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err != nil || closeErr != nil {
		return ErrLedgerWriteFailed
	}
	return nil
}

// RemoveStaleTemp removes a compaction temp file that an interrupted process
// of this user left behind and reports whether there was one. Anything else
// under that name is ErrLedgerUnsafe and stays.
func (f *LedgerFile) RemoveStaleTemp() (bool, error) {
	exists, err := inspectPrivate(f.temp)
	if err != nil || !exists {
		return false, err
	}
	if os.Remove(f.temp) != nil {
		return false, ErrLedgerWriteFailed
	}
	return true, nil
}

func (f *LedgerFile) Close() error {
	if f.file == nil {
		return nil
	}
	err := f.file.Close()
	f.file = nil
	return err
}

// LedgerLock is the instance lock alone, taken for `history clear`.
type LedgerLock struct {
	directory string
	lock      *os.File
}

// LedgerRemoval holds one of the two fixed ledger file names and the size of
// that directory entry. It never holds content.
type LedgerRemoval struct {
	Name  string
	Bytes int64
}

// LockLedger takes instance.lock without creating anything. A missing
// directory, a missing lock file and a lock held by a running dashboard are
// distinct errors. Creating nothing holds for the kernel lock on darwin only:
// the fixture-only fallback elsewhere keeps a marker file beside the lock
// while it is held.
func LockLedger(directory string) (*LedgerLock, error) {
	directory, err := existingDirectory(directory)
	if err != nil {
		return nil, err
	}
	name := filepath.Join(directory, "instance.lock")
	if _, err = os.Lstat(name); os.IsNotExist(err) {
		return nil, ErrInstanceLockMissing
	}
	lock, err := openPrivate(name, os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if lockFile(lock) != nil {
		lock.Close()
		return nil, ErrStateDirectoryInUse
	}
	return &LedgerLock{directory: directory, lock: lock}, nil
}

// Files lists the ledger and its temp file as far as they exist, with the
// size of each directory entry itself: for a symlink that is the link.
func (l *LedgerLock) Files() ([]LedgerRemoval, error) {
	files := []LedgerRemoval{}
	for _, name := range []string{LedgerName, LedgerTempName} {
		info, err := os.Lstat(filepath.Join(l.directory, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, errors.New("history-file-unreadable")
		}
		files = append(files, LedgerRemoval{Name: name, Bytes: info.Size()})
	}
	return files, nil
}

// Clear removes the ledger and its temp file whatever they hold: a foreign,
// newer, older, corrupt or unsafe entry goes as well. Removing a symlink
// removes the link and leaves its target. The directory is synced after the
// removals, as after a compaction's rename. It returns what it removed, also
// beside an error.
func (l *LedgerLock) Clear() ([]LedgerRemoval, error) {
	files, err := l.Files()
	if err != nil {
		return nil, err
	}
	removed := []LedgerRemoval{}
	for _, file := range files {
		if os.Remove(filepath.Join(l.directory, file.Name)) != nil {
			err = errors.New("history-file-remove-failed")
			break
		}
		removed = append(removed, file)
	}
	// A failed removal is reported ahead of a failed sync.
	if len(removed) > 0 && syncDirectory(l.directory) != nil && err == nil {
		err = errors.New("history-directory-sync-failed")
	}
	return removed, err
}

// Close releases the lock.
func (l *LedgerLock) Close() error {
	if l.lock == nil {
		return nil
	}
	unlockFile(l.lock)
	err := l.lock.Close()
	l.lock = nil
	return err
}
