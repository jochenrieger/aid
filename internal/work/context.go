package work

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
)

// ValidContext accepts only the canonical public digest representation.
func ValidContext(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func contextDigest(parts ...string) string {
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// NoneContext proves an explicitly source-free configuration, never enrollments.
func NoneContext() string { return contextDigest("aid.catalogue-context/1", "none") }

// SourceContext revalidates the actual held reader, including without a projection.
// Once drift is observed this service never regains authority.
func (s *Service) SourceContext() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if value := s.sourceContext(); value != nil {
		return *value, true
	}
	return "", false
}
func (s *Service) sourceContext() *string {
	if s.closed || s.registrationLost {
		return nil
	}
	if s.config.Fixture != "" {
		if ValidContext(s.config.FixtureContext) {
			return pointer(s.config.FixtureContext)
		}
		return nil
	}
	if s.config.Directory == "" {
		return pointer(NoneContext())
	}
	if s.root == nil || s.root.verify() != nil {
		s.loseRegistration()
		return nil
	}
	e := s.root.evidence
	return pointer(contextDigest("aid.catalogue-context/1", "catalogue", s.config.Directory,
		strconv.FormatUint(e.Device, 10), strconv.FormatUint(e.Inode, 10), e.Birth))
}

// Close releases the actual reader and permanently withdraws its proof.
func (s *Service) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.pres = cachedPresentation{}
	if s.root != nil {
		s.root.Close()
		s.root = nil
	}
}
