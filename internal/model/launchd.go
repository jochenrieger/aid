package model

import "time"

// LaunchdDefinition reports an on-disk definition, never loaded or enabled job
// state. Its opaque identity contains private scope and filename inputs.
type LaunchdDefinition struct {
	ID                string  `json:"id"`
	SourceID          string  `json:"sourceId"`
	DefinitionPresent *bool   `json:"definitionPresent"`
	FileName          *string `json:"fileName"`
	ParseStatus       string  `json:"parseStatus"`
	LaunchdDeclaration
	ObservedAt time.Time `json:"observedAt"`
}

// LaunchdDeclaration is a whitelist of declarations, not effective job state.
// Nil means absent or unparsed; fixed Issues distinguish unsupported supplied
// fields. Identity text is exact and must be escaped by its eventual renderer.
type LaunchdDeclaration struct {
	Label                 *string            `json:"label"`
	Disabled              *bool              `json:"disabled"`
	StartInterval         *int64             `json:"startInterval"`
	StartCalendarInterval *[]LaunchdCalendar `json:"startCalendarInterval"`
	RunAtLoad             *bool              `json:"runAtLoad"`
	KeepAlive             *LaunchdKeepAlive  `json:"keepAlive"`
	Issues                []string           `json:"issues"`
}

// Missing calendar components are declared wildcards, never computed dates.
type LaunchdCalendar struct {
	Minute  *int `json:"minute"`
	Hour    *int `json:"hour"`
	Day     *int `json:"day"`
	Weekday *int `json:"weekday"`
	Month   *int `json:"month"`
}

// Conditions contain only recognized kind names. Nested values and unknown
// kind names are deliberately absent. NetworkState is declared but unsupported
// by current launchd; the corresponding fixed issue makes that explicit.
type LaunchdKeepAlive struct {
	Kind       string   `json:"kind"` // boolean or conditional
	Value      *bool    `json:"value"`
	Conditions []string `json:"conditions"`
	Omitted    bool     `json:"omitted"`
}

// LaunchdRuntime is a selected-label fact in the collector caller context.
// A PID is reported evidence only; it is never joined to native processes.
type LaunchdRuntime struct {
	ID                  string    `json:"id"`
	SourceID            string    `json:"sourceId"`
	Label               string    `json:"label"`
	UID                 int64     `json:"uid"`
	ScopeID             string    `json:"scopeId"`
	SelectionScopeID    string    `json:"selectionScopeId"`
	SelectionGeneration uint64    `json:"selectionGeneration"`
	ObservedAt          time.Time `json:"observedAt"`
	Context             string    `json:"context"`
	Listed              *bool     `json:"listed"`
	PID                 *int      `json:"pid"`
	LastExit            *int32    `json:"lastExit"`
}

// LaunchdDisabled reports only a GUI-domain override, not effective enablement.
type LaunchdDisabled struct {
	ID                  string    `json:"id"`
	SourceID            string    `json:"sourceId"`
	Label               string    `json:"label"`
	UID                 int64     `json:"uid"`
	ScopeID             string    `json:"scopeId"`
	SelectionScopeID    string    `json:"selectionScopeId"`
	SelectionGeneration uint64    `json:"selectionGeneration"`
	ObservedAt          time.Time `json:"observedAt"`
	Context             string    `json:"context"`
	OverrideState       string    `json:"overrideState"`
}
