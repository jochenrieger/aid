//go:build !darwin

package prerequisites

func (*System) PrivateMetadata(string) (Entry, error) { return Entry{}, ErrUnsupported }
