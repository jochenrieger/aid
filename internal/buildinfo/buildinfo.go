// Package buildinfo exposes only bounded public identity embedded in the binary.
// It never reads a repository, environment, path or running host state.
package buildinfo

import (
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/jochenrieger/aid/internal/model"
)

var fullRevision = regexp.MustCompile(`^(?:[a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)

type Info struct {
	Version  string  `json:"version"`
	Revision *string `json:"revision"`
	Modified *bool   `json:"modified"`
}

func Read() Info {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return From(nil)
	}
	return From(info)
}

// From ignores module names, versions, dependencies and all other build settings.
// Missing, duplicate or malformed VCS evidence cannot establish a clean build.
func From(info *debug.BuildInfo) Info {
	out := Info{Version: model.CollectorVersion}
	if info == nil {
		return out
	}
	settings := map[string]string{}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs", "vcs.revision", "vcs.modified":
			if _, exists := settings[setting.Key]; exists {
				return out
			}
			settings[setting.Key] = setting.Value
		}
	}
	if settings["vcs"] != "git" || !fullRevision.MatchString(settings["vcs.revision"]) {
		return out
	}
	revision := strings.ToLower(settings["vcs.revision"][:12])
	out.Revision = &revision
	switch settings["vcs.modified"] {
	case "true":
		out.Modified = model.Pointer(true)
	case "false":
		out.Modified = model.Pointer(false)
	}
	return out
}

func (info Info) Label() string {
	if info.Revision == nil {
		return info.Version + " (revision unavailable; modification unknown)"
	}
	label := info.Version + " · " + *info.Revision
	if info.Modified == nil {
		return label + " (modification unknown)"
	}
	if *info.Modified {
		return label + " (modified)"
	}
	return label
}
