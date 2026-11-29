//go:build !darwin && !linux

package artifacts

import "context"

const configFileSupported = false

type configDirAnchor struct{}

func (a *configDirAnchor) Close()                               {}
func (a *configDirAnchor) lock(context.Context) (func(), error) { return nil, ErrConfigUnavailable }
func (a *configDirAnchor) readFile(string) ([]byte, error)      { return nil, ErrConfigUnavailable }
func (a *configDirAnchor) writeAtomic(string, []byte) (bool, error) {
	return false, ErrConfigUnavailable
}

func openConfigDirAnchor(string, uint32, bool) (*configDirAnchor, error) {
	return nil, ErrConfigUnavailable
}

func readVerifiedConfigFile(string, uint32) ([]byte, error) {
	return nil, ErrConfigUnavailable
}
