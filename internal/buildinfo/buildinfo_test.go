package buildinfo

import (
	"encoding/json"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/model"
)

func TestEmbeddedIdentity(t *testing.T) {
	for _, test := range []struct {
		name, revision, modified string
		wantRevision             bool
		wantModified             *bool
	}{
		{"clean", strings.Repeat("a", 40), "false", true, model.Pointer(false)},
		{"modified", strings.Repeat("B", 64), "true", true, model.Pointer(true)},
		{"missing revision", "", "false", false, nil},
		{"short revision", "abcdef0", "false", false, nil},
		{"malformed revision", strings.Repeat("z", 40), "true", false, nil},
		{"path revision", "/fixture/private", "false", false, nil},
		{"missing modified", strings.Repeat("c", 40), "", true, nil},
		{"malformed modified", strings.Repeat("d", 40), "False", true, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			info := From(&debug.BuildInfo{Main: debug.Module{Path: "/fixture/private", Version: "private-version"}, Settings: []debug.BuildSetting{
				{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: test.revision}, {Key: "vcs.modified", Value: test.modified},
				{Key: "secret", Value: "private-secret"}, {Key: "vcs.time", Value: "private-time"},
			}})
			if info.Version != model.CollectorVersion || (info.Revision != nil) != test.wantRevision ||
				(info.Modified == nil) != (test.wantModified == nil) || (info.Modified != nil && *info.Modified != *test.wantModified) {
				t.Fatal("incorrect identity projection", info)
			}
			if info.Revision != nil && *info.Revision != strings.ToLower(test.revision[:12]) {
				t.Fatal("revision is not bounded canonical hex")
			}
			encoded, err := json.Marshal(info)
			if err != nil || strings.Contains(string(encoded), "private") || strings.Contains(info.Label(), "private") {
				t.Fatal("unapproved build metadata escaped")
			}
		})
	}
}

func TestAbsentOrAmbiguousProvenanceStaysUnknown(t *testing.T) {
	for _, metadata := range []*debug.BuildInfo{nil, {},
		{Settings: []debug.BuildSetting{{Key: "vcs", Value: "hg"}, {Key: "vcs.revision", Value: strings.Repeat("a", 40)}, {Key: "vcs.modified", Value: "false"}}},
		{Settings: []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: strings.Repeat("a", 40)}, {Key: "vcs.revision", Value: strings.Repeat("b", 40)}, {Key: "vcs.modified", Value: "false"}}},
	} {
		info := From(metadata)
		if info.Revision != nil || info.Modified != nil || info.Label() != model.CollectorVersion+" (revision unavailable; modification unknown)" {
			t.Fatal("missing provenance claimed a revision or clean build")
		}
	}
}

func TestLabelsDistinguishModifiedAndUnknown(t *testing.T) {
	revision := "0123456789ab"
	for _, test := range []struct {
		modified *bool
		label    string
	}{{model.Pointer(false), model.CollectorVersion + " · " + revision},
		{model.Pointer(true), model.CollectorVersion + " · " + revision + " (modified)"},
		{nil, model.CollectorVersion + " · " + revision + " (modification unknown)"}} {
		if (Info{Version: model.CollectorVersion, Revision: &revision, Modified: test.modified}).Label() != test.label {
			t.Fatal("incorrect provenance label")
		}
	}
}
