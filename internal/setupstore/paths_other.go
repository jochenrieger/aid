//go:build !darwin

package setupstore

// SystemPlatform proves no directory outside darwin: there is no supported
// directory identity evidence, so every root and catalogue is refused.
func SystemPlatform() Platform { return Unsupported() }
