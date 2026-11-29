package collect

import (
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

func copyPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyTimePtr(p *time.Time) *time.Time {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyStrings(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func copyNonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func copyHost(h model.Host) model.Host {
	h.BootID = copyPtr(h.BootID)
	h.BootIDReason = copyPtr(h.BootIDReason)
	return h
}

func copyDiagnostics(in []model.Diagnostic) []model.Diagnostic {
	if in == nil {
		return nil
	}
	out := make([]model.Diagnostic, len(in))
	copy(out, in)
	return out
}

func copySourceState(s model.SourceState) model.SourceState {
	s.Version = copyPtr(s.Version)
	s.ExecutablePath = copyPtr(s.ExecutablePath)
	s.ResolvedExecutablePath = copyPtr(s.ResolvedExecutablePath)
	s.LastAttempt = copyTimePtr(s.LastAttempt)
	s.LastSuccess = copyTimePtr(s.LastSuccess)
	s.ObservationTime = copyTimePtr(s.ObservationTime)
	s.ObservationScopeID = copyPtr(s.ObservationScopeID)
	s.Diagnostics = copyDiagnostics(s.Diagnostics)
	return s
}

func copyProcess(p model.Process) model.Process {
	p.BootID = copyPtr(p.BootID)
	p.PPID = copyPtr(p.PPID)
	p.StartTime = copyTimePtr(p.StartTime)
	p.StartTimeReason = copyPtr(p.StartTimeReason)
	p.DisplayLabel = copyPtr(p.DisplayLabel)
	p.DisplayLabelReason = copyPtr(p.DisplayLabelReason)
	p.ExecutablePath = copyPtr(p.ExecutablePath)
	p.ExecutablePathReason = copyPtr(p.ExecutablePathReason)
	p.CWD = copyPtr(p.CWD)
	p.CWDReason = copyPtr(p.CWDReason)
	return p
}

func copyProcesses(in []model.Process) []model.Process {
	if in == nil {
		return nil
	}
	out := make([]model.Process, len(in))
	for i := range in {
		out[i] = copyProcess(in[i])
	}
	return out
}

func copyListener(l model.Listener) model.Listener {
	l.ProcessID = copyPtr(l.ProcessID)
	l.ProcessReason = copyPtr(l.ProcessReason)
	l.ReportedName = copyPtr(l.ReportedName)
	l.ReportedNameReason = copyPtr(l.ReportedNameReason)
	return l
}

func copyListeners(in []model.Listener) []model.Listener {
	if in == nil {
		return nil
	}
	out := make([]model.Listener, len(in))
	for i := range in {
		out[i] = copyListener(in[i])
	}
	return out
}

func copyProject(p model.Project) model.Project {
	p.StateReason = copyPtr(p.StateReason)
	p.URLs = copyStrings(p.URLs)
	return p
}

func copyProjects(in []model.Project) []model.Project {
	if in == nil {
		return nil
	}
	out := make([]model.Project, len(in))
	for i := range in {
		out[i] = copyProject(in[i])
	}
	return out
}

func copyExposure(e model.Exposure) model.Exposure {
	e.Funnel = copyPtr(e.Funnel)
	e.Reason = copyPtr(e.Reason)
	return e
}

func copyExposures(in []model.Exposure) []model.Exposure {
	if in == nil {
		return nil
	}
	out := make([]model.Exposure, len(in))
	for i := range in {
		out[i] = copyExposure(in[i])
	}
	return out
}

func copyContainerPort(p model.ContainerPort) model.ContainerPort {
	p.PublicPort = copyPtr(p.PublicPort)
	p.BindAddress = copyPtr(p.BindAddress)
	return p
}

func copyContainerPorts(in []model.ContainerPort) []model.ContainerPort {
	if in == nil {
		return nil
	}
	out := make([]model.ContainerPort, len(in))
	for i := range in {
		out[i] = copyContainerPort(in[i])
	}
	return out
}

func copyContainer(c model.Container) model.Container {
	c.Names = copyStrings(c.Names)
	c.State = copyPtr(c.State)
	c.ReportedHealth = copyPtr(c.ReportedHealth)
	c.Ports = copyContainerPorts(c.Ports)
	return c
}

func copyContainers(in []model.Container) []model.Container {
	if in == nil {
		return nil
	}
	out := make([]model.Container, len(in))
	for i := range in {
		out[i] = copyContainer(in[i])
	}
	return out
}

func copyLaunchdCalendar(c model.LaunchdCalendar) model.LaunchdCalendar {
	c.Minute = copyPtr(c.Minute)
	c.Hour = copyPtr(c.Hour)
	c.Day = copyPtr(c.Day)
	c.Weekday = copyPtr(c.Weekday)
	c.Month = copyPtr(c.Month)
	return c
}

func copyLaunchdCalendars(in *[]model.LaunchdCalendar) *[]model.LaunchdCalendar {
	if in == nil {
		return nil
	}
	if *in == nil {
		var out []model.LaunchdCalendar
		return &out
	}
	out := make([]model.LaunchdCalendar, len(*in))
	for i := range *in {
		out[i] = copyLaunchdCalendar((*in)[i])
	}
	return &out
}

func copyLaunchdKeepAlive(k *model.LaunchdKeepAlive) *model.LaunchdKeepAlive {
	if k == nil {
		return nil
	}
	out := *k
	out.Value = copyPtr(k.Value)
	out.Conditions = copyStrings(k.Conditions)
	return &out
}

func copyLaunchdDefinition(d model.LaunchdDefinition) model.LaunchdDefinition {
	d.DefinitionPresent = copyPtr(d.DefinitionPresent)
	d.FileName = copyPtr(d.FileName)
	d.Label = copyPtr(d.Label)
	d.Disabled = copyPtr(d.Disabled)
	d.StartInterval = copyPtr(d.StartInterval)
	d.StartCalendarInterval = copyLaunchdCalendars(d.StartCalendarInterval)
	d.RunAtLoad = copyPtr(d.RunAtLoad)
	d.KeepAlive = copyLaunchdKeepAlive(d.KeepAlive)
	d.Issues = copyStrings(d.Issues)
	return d
}

func copyLaunchdDefinitions(in []model.LaunchdDefinition) []model.LaunchdDefinition {
	if in == nil {
		return nil
	}
	out := make([]model.LaunchdDefinition, len(in))
	for i := range in {
		out[i] = copyLaunchdDefinition(in[i])
	}
	return out
}

func copyLaunchdRuntime(r model.LaunchdRuntime) model.LaunchdRuntime {
	r.Listed = copyPtr(r.Listed)
	r.PID = copyPtr(r.PID)
	r.LastExit = copyPtr(r.LastExit)
	return r
}

func copyLaunchdRuntimes(in []model.LaunchdRuntime) []model.LaunchdRuntime {
	if in == nil {
		return nil
	}
	out := make([]model.LaunchdRuntime, len(in))
	for i := range in {
		out[i] = copyLaunchdRuntime(in[i])
	}
	return out
}

func copyLaunchdDisableds(in []model.LaunchdDisabled) []model.LaunchdDisabled {
	if in == nil {
		return nil
	}
	out := make([]model.LaunchdDisabled, len(in))
	copy(out, in)
	return out
}

func copyEvidence(in []model.Evidence) []model.Evidence {
	if in == nil {
		return nil
	}
	out := make([]model.Evidence, len(in))
	for i := range in {
		e := in[i]
		e.ObservedAt = copyTimePtr(e.ObservedAt)
		out[i] = e
	}
	return out
}

func copyCorrelation(c model.Correlation) model.Correlation {
	c.ExposureID = copyPtr(c.ExposureID)
	c.ListenerIDs = copyStrings(c.ListenerIDs)
	c.ProcessIDs = copyStrings(c.ProcessIDs)
	c.ProjectIDs = copyStrings(c.ProjectIDs)
	c.Evidence = copyEvidence(c.Evidence)
	return c
}

func copyCorrelations(in []model.Correlation) []model.Correlation {
	if in == nil {
		return nil
	}
	out := make([]model.Correlation, len(in))
	for i := range in {
		out[i] = copyCorrelation(in[i])
	}
	return out
}

func copyMetadata(m *SourceMetadata) *SourceMetadata {
	if m == nil {
		return nil
	}
	return &SourceMetadata{
		Version:                copyPtr(m.Version),
		ExecutablePath:         copyPtr(m.ExecutablePath),
		ResolvedExecutablePath: copyPtr(m.ResolvedExecutablePath),
	}
}

func copyResult(r Result) Result {
	r.ObservationScopeID = copyPtr(r.ObservationScopeID)
	r.Diagnostics = copyDiagnostics(r.Diagnostics)
	r.Processes = copyProcesses(r.Processes)
	r.Listeners = copyListeners(r.Listeners)
	r.Projects = copyProjects(r.Projects)
	r.Exposures = copyExposures(r.Exposures)
	r.Containers = copyContainers(r.Containers)
	r.LaunchdDefinitions = copyLaunchdDefinitions(r.LaunchdDefinitions)
	r.LaunchdRuntime = copyLaunchdRuntimes(r.LaunchdRuntime)
	r.LaunchdDisabled = copyLaunchdDisableds(r.LaunchdDisabled)
	r.Metadata = copyMetadata(r.Metadata)
	r.VerifiedBootID = copyPtr(r.VerifiedBootID)
	return r
}

func normalizeResult(r *Result) {
	for i := range r.Projects {
		if r.Projects[i].URLs == nil {
			r.Projects[i].URLs = []string{}
		}
	}
	for i := range r.Containers {
		if r.Containers[i].Names == nil {
			r.Containers[i].Names = []string{}
		}
		if r.Containers[i].Ports == nil {
			r.Containers[i].Ports = []model.ContainerPort{}
		}
	}
	for i := range r.LaunchdDefinitions {
		row := &r.LaunchdDefinitions[i]
		if row.Issues == nil {
			row.Issues = []string{}
		}
		if row.KeepAlive != nil && row.KeepAlive.Conditions == nil {
			row.KeepAlive.Conditions = []string{}
		}
	}
}

func normalizeCorrelations(in []model.Correlation) []model.Correlation {
	if len(in) == 0 {
		return []model.Correlation{}
	}
	out := make([]model.Correlation, len(in))
	for i := range in {
		row := copyCorrelation(in[i])
		row.ListenerIDs = copyNonNilStrings(row.ListenerIDs)
		row.ProcessIDs = copyNonNilStrings(row.ProcessIDs)
		row.ProjectIDs = copyNonNilStrings(row.ProjectIDs)
		if row.Evidence == nil {
			row.Evidence = []model.Evidence{}
		}
		out[i] = row
	}
	return out
}

func copySources(in []model.SourceState) []model.SourceState {
	if in == nil {
		return nil
	}
	out := make([]model.SourceState, len(in))
	for i := range in {
		out[i] = copySourceState(in[i])
	}
	return out
}

func copySnapshot(s model.Snapshot) model.Snapshot {
	s.Host = copyHost(s.Host)
	s.Sources = copySources(s.Sources)
	s.Processes = copyProcesses(s.Processes)
	s.Listeners = copyListeners(s.Listeners)
	s.Projects = copyProjects(s.Projects)
	s.Exposures = copyExposures(s.Exposures)
	s.Containers = copyContainers(s.Containers)
	s.LaunchdDefinitions = copyLaunchdDefinitions(s.LaunchdDefinitions)
	s.LaunchdRuntime = copyLaunchdRuntimes(s.LaunchdRuntime)
	s.LaunchdDisabled = copyLaunchdDisableds(s.LaunchdDisabled)
	s.Correlations = copyCorrelations(s.Correlations)
	return s
}
