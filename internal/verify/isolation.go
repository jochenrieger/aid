package verify

import (
	"encoding/json"
	"os"
	"path/filepath"
)

func privateParent(filename string) error {
	if !filepath.IsAbs(filename) || filepath.Clean(filename) != filename {
		return failure("absolute-private-path-required")
	}
	dir := filepath.Dir(filename)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return failure("private-parent-required")
	}
	for {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return failure("symlink-parent-rejected")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return nil
}
func validate(config Config, supported bool) error {
	if !config.Live {
		return failure("live-opt-in-required")
	}
	if !supported {
		return failure("unsupported-platform")
	}
	if config.Workload != "idle" && config.Workload != "busy" && config.Workload != "unspecified" {
		return failure("invalid-workload-label")
	}
	if config.StateDirectory == "" || config.SummaryFile == "" {
		return failure("isolated-state-and-summary-required")
	}
	if err := privateParent(config.StateDirectory); err != nil {
		return err
	}
	if err := privateParent(config.SummaryFile); err != nil {
		return err
	}
	if config.StateDirectory == config.SummaryFile || filepath.Dir(config.SummaryFile) == config.StateDirectory {
		return failure("summary-must-outlive-temporary-state")
	}
	for _, filename := range []string{config.StateDirectory, config.SummaryFile} {
		if _, err := os.Lstat(filename); !os.IsNotExist(err) {
			return failure("verification-path-already-exists")
		}
	}
	if config.DDEVReference != "" && (!filepath.IsAbs(config.DDEVReference) || filepath.Clean(config.DDEVReference) != config.DDEVReference) {
		return failure("absolute-ddev-reference-path-required")
	}
	return nil
}

type ownedState struct {
	path string
	info os.FileInfo
}

func createState(path string) (*ownedState, error) {
	if err := os.Mkdir(path, 0700); err != nil {
		return nil, failure("isolated-state-create-failed")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return nil, failure("isolated-state-create-failed")
	}
	return &ownedState{path: path, info: info}, nil
}
func (s *ownedState) remove() error {
	info, err := os.Lstat(s.path)
	if err != nil || !os.SameFile(info, s.info) || !info.IsDir() {
		return failure("owned-state-identity-changed")
	}
	if os.RemoveAll(s.path) != nil {
		return failure("owned-state-remove-failed")
	}
	return nil
}
func writeSummary(filename string, report Report) error {
	f, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return failure("summary-create-failed")
	}
	encoder := json.NewEncoder(f)
	encoder.SetIndent("", "  ")
	err = encoder.Encode(report)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return failure("summary-write-failed")
	}
	return nil
}
