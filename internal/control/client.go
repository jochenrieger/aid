package control

// NewClient returns the dashboard's live provider: a read-only client of the
// supervisor's private socket below <stateDir>/control. It creates nothing,
// spawns nothing and holds no lock. Where the supervisor is absent, cannot
// be verified, or this build cannot verify socket peers, every view is an
// unavailable envelope and every action is refused. Fixture mode and default
// tests use NewFixture instead and never call this.
func NewClient(stateDir string) Provider { return newSystemClient(stateDir) }
