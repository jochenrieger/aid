// Package model defines the schema 7 transport contract. IDs are opaque;
// names and paths are private attributes, not anonymized by those IDs.
package model

import "time"

type Availability string

const (
	Initializing Availability = "initializing"
	OK           Availability = "ok"
	Partial      Availability = "partial"
	Unavailable  Availability = "unavailable"
	Unsupported  Availability = "unsupported"
	OutOfScope   Availability = "out-of-scope"
)

type Freshness string

const (
	Unknown Freshness = "unknown"
	Fresh   Freshness = "fresh"
	Stale   Freshness = "stale"
)

const SchemaVersion = "7"

// CollectorVersion is the application version and its only source. buildinfo
// reports it in `aid version`, /healthz and the page header. api/openapi.yaml
// repeats it as the published contract and a schema test keeps the two equal.
const CollectorVersion = "1.0.0"

type Host struct {
	ID               string  `json:"id"`
	OS               string  `json:"os"`
	Architecture     string  `json:"architecture"`
	CollectorVersion string  `json:"collectorVersion"`
	BootID           *string `json:"bootId"`
	BootIDReason     *string `json:"bootIdReason"`
}

type Diagnostic struct {
	Code string `json:"code"`
	// Message must be authored, bounded prose, never command stderr or argv.
	Message string `json:"message"`
}

type SourceState struct {
	ID                     string       `json:"id"`
	Version                *string      `json:"version"`
	ExecutablePath         *string      `json:"executablePath"`
	ResolvedExecutablePath *string      `json:"resolvedExecutablePath"`
	Availability           Availability `json:"availability"`
	Freshness              Freshness    `json:"freshness"`
	Complete               bool         `json:"complete"`
	Coverage               string       `json:"coverage"`
	LastAttempt            *time.Time   `json:"lastAttempt"`
	LastSuccess            *time.Time   `json:"lastSuccess"`
	ObservationTime        *time.Time   `json:"observationTime"`
	ObservationScopeID     *string      `json:"observationScopeId"`
	ObservationGeneration  uint64       `json:"observationGeneration"`
	DurationMillis         int64        `json:"durationMillis"`
	IntervalMillis         int64        `json:"intervalMillis"`
	TTLMillis              int64        `json:"ttlMillis"`
	RecordCount            int          `json:"recordCount"`
	Diagnostics            []Diagnostic `json:"diagnostics"`
}

type Process struct {
	ID                     string     `json:"id"`
	SourceID               string     `json:"sourceId"`
	HostID                 string     `json:"hostId"`
	BootID                 *string    `json:"bootId"`
	PID                    int        `json:"pid"`
	PPID                   *int       `json:"ppid"`
	UID                    int64      `json:"uid"`
	StartTime              *time.Time `json:"startTime"`
	StartTimeReason        *string    `json:"startTimeReason"`
	IdentityAuthoritative  bool       `json:"identityAuthoritative"`
	DisplayLabel           *string    `json:"displayLabel"`
	DisplayLabelReason     *string    `json:"displayLabelReason"`
	DisplayLabelProvenance string     `json:"displayLabelProvenance"`
	DisplayLabelTruncated  bool       `json:"displayLabelTruncated"`
	ExecutablePath         *string    `json:"executablePath"`
	ExecutablePathReason   *string    `json:"executablePathReason"`
	CWD                    *string    `json:"cwd"`
	CWDReason              *string    `json:"cwdReason"`
	ObservedAt             time.Time  `json:"observedAt"`
}

type Listener struct {
	ID                     string    `json:"id"`
	SourceID               string    `json:"sourceId"`
	ProcessID              *string   `json:"processId"`
	ProcessReason          *string   `json:"processReason"`
	ReportedName           *string   `json:"reportedName"`
	ReportedNameProvenance string    `json:"reportedNameProvenance"`
	ReportedNameReason     *string   `json:"reportedNameReason"`
	Protocol               string    `json:"protocol"`
	Family                 string    `json:"family"`
	Address                string    `json:"address"`
	Port                   int       `json:"port"`
	ObservedAt             time.Time `json:"observedAt"`
}

type Project struct {
	ID       string `json:"id"`
	SourceID string `json:"sourceId"`
	Name     string `json:"name"`
	Root     string `json:"root"`
	State    string `json:"state"`
	// StateReason says why State is "unknown"; nil for every other state.
	StateReason   *string   `json:"stateReason"`
	ReportedState string    `json:"reportedState"`
	URLs          []string  `json:"urls"`
	Locality      string    `json:"locality"`
	Coverage      string    `json:"coverage"`
	ObservedAt    time.Time `json:"observedAt"`
}

type Exposure struct {
	ID           string    `json:"id"`
	SourceID     string    `json:"sourceId"`
	Scope        string    `json:"scope"`
	ScopeID      string    `json:"scopeId"`
	Host         string    `json:"host"`
	Port         int       `json:"port"`
	Mount        string    `json:"mount"`
	ListenerMode string    `json:"listenerMode"`
	TargetType   string    `json:"targetType"`
	Target       string    `json:"target"`
	Funnel       *bool     `json:"funnel"`
	Supported    bool      `json:"supported"`
	Reason       *string   `json:"reason"`
	ObservedAt   time.Time `json:"observedAt"`
}

// Container is a source-reported inventory record, not a reachability check.
// EngineID is an opaque namespace; ContainerID is the complete source ID.
type Container struct {
	ID             string          `json:"id"`
	SourceID       string          `json:"sourceId"`
	EngineID       string          `json:"engineId"`
	ContainerID    string          `json:"containerId"`
	Names          []string        `json:"names"`
	State          *string         `json:"state"`
	ReportedHealth *string         `json:"reportedHealth"`
	Ports          []ContainerPort `json:"ports"`
	ObservedAt     time.Time       `json:"observedAt"`
}

type ContainerPort struct {
	PrivatePort int     `json:"privatePort"`
	Protocol    string  `json:"protocol"`
	PublicPort  *int    `json:"publicPort"`
	BindAddress *string `json:"bindAddress"`
}

type Evidence struct {
	SourceID   string     `json:"sourceId"`
	Generation uint64     `json:"generation"`
	ObservedAt *time.Time `json:"observedAt"`
	Freshness  Freshness  `json:"freshness"`
}

type Correlation struct {
	ID          string     `json:"id"`
	ExposureID  *string    `json:"exposureId"`
	ListenerIDs []string   `json:"listenerIds"`
	ProcessIDs  []string   `json:"processIds"`
	ProjectIDs  []string   `json:"projectIds"`
	Outcome     string     `json:"outcome"`
	Method      string     `json:"method"`
	Explanation string     `json:"explanation"`
	Coverage    string     `json:"coverage"`
	Evidence    []Evidence `json:"evidence"`
}

type Snapshot struct {
	SchemaVersion      string              `json:"schemaVersion"`
	CollectorInstance  string              `json:"collectorInstance"`
	Generation         uint64              `json:"generation"`
	GeneratedAt        time.Time           `json:"generatedAt"`
	Mode               string              `json:"mode"`
	Host               Host                `json:"host"`
	Sources            []SourceState       `json:"sources"`
	Processes          []Process           `json:"processes"`
	Listeners          []Listener          `json:"listeners"`
	Projects           []Project           `json:"projects"`
	Exposures          []Exposure          `json:"exposures"`
	Containers         []Container         `json:"containers"`
	LaunchdDefinitions []LaunchdDefinition `json:"launchdDefinitions"`
	LaunchdRuntime     []LaunchdRuntime    `json:"launchdRuntime"`
	LaunchdDisabled    []LaunchdDisabled   `json:"launchdDisabled"`
	Correlations       []Correlation       `json:"correlations"`
}

type SourcesResponse struct {
	SchemaVersion     string        `json:"schemaVersion"`
	CollectorInstance string        `json:"collectorInstance"`
	Generation        uint64        `json:"generation"`
	GeneratedAt       time.Time     `json:"generatedAt"`
	Mode              string        `json:"mode"`
	Sources           []SourceState `json:"sources"`
}

func Pointer[T any](v T) *T { return &v }
