// Package platformtest supplies an authored platform.Inspector for tests that
// publish native observations. It never reads the host.
package platformtest

import "github.com/jochenrieger/aid/internal/platform"

// Process is one authored process with the metadata an inspector reports.
type Process struct {
	Row   platform.RawProcess
	Label string
	Name  string
	CWD   string
	// Executable is the authored kernel-reported path; empty answers Gone.
	Executable string
	Listeners  []platform.RawListener
}

// Inspector answers every read from Processes and counts the calls.
type Inspector struct {
	Rows  []Process
	Calls int
}

func (i *Inspector) find(pid int) (Process, bool) {
	i.Calls++
	for _, p := range i.Rows {
		if p.Row.PID == pid {
			return p, true
		}
	}
	return Process{}, false
}
func (i *Inspector) Backend() string { return "synthetic" }
func (i *Inspector) Processes() ([]platform.RawProcess, platform.Outcome) {
	i.Calls++
	rows := []platform.RawProcess{}
	for _, p := range i.Rows {
		rows = append(rows, p.Row)
	}
	return rows, platform.Found
}
func (i *Inspector) Label(pid int) ([]byte, platform.Outcome) {
	if p, ok := i.find(pid); ok && p.Label != "" {
		return []byte(p.Label), platform.Found
	}
	return nil, platform.Gone
}
func (i *Inspector) Listeners(pid int) ([]platform.RawListener, platform.Outcome) {
	if p, ok := i.find(pid); ok {
		return p.Listeners, platform.Found
	}
	return nil, platform.Gone
}
func (i *Inspector) Identity(pid int) (platform.RawIdentity, platform.Outcome) {
	if p, ok := i.find(pid); ok {
		return platform.RawIdentity{UID: p.Row.UID, Start: p.Row.Start, Name: []byte(p.Name)}, platform.Found
	}
	return platform.RawIdentity{}, platform.Gone
}
func (i *Inspector) CWD(pid int) ([]byte, platform.Outcome) {
	if p, ok := i.find(pid); ok && p.CWD != "" {
		return []byte(p.CWD), platform.Found
	}
	return nil, platform.Gone
}
func (i *Inspector) Executable(pid int) ([]byte, platform.Outcome) {
	if p, ok := i.find(pid); ok && p.Executable != "" {
		return []byte(p.Executable), platform.Found
	}
	return nil, platform.Gone
}
