package catalogueprovider

import (
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/setupstore"
)

const (
	fixtureHost     = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	fixtureProducer = "pr_AAAAAAAAAAAAAAAAAAAAAA"
	fixtureRoot     = "rt_AAAAAAAAAAAAAAAAAAAAAA"
	fixtureState    = "/synthetic/aid-state"
)

func pointer[T any](value T) *T { return &value }

func external() Registration {
	return Registration{
		Schema: Schema, HostID: fixtureHost, ProducerID: fixtureProducer,
		Mode: setupstore.ModeExternal, StateDirectory: fixtureState,
		CatalogueDirectory: "/synthetic/external-catalogue",
		CatalogueEvidence:  setupstore.Evidence{Device: 1, Inode: 2, Birth: "2025-03-01T10:00:00.123456789Z"},
	}
}

func bundled() Registration {
	r := external()
	r.Mode = setupstore.ModeBundled
	r.CatalogueDirectory = fixtureState + "/catalogue-providers/" + fixtureProducer + "/catalogue"
	r.RootID = pointer(fixtureRoot)
	r.WorkspaceRoot = pointer("/synthetic/workspace")
	r.RootEvidence = &setupstore.Evidence{Device: 1, Inode: 3, Birth: "2025-03-01T10:00:00Z"}
	return r
}

func expectations() Expectations {
	return Expectations{HostID: fixtureHost, StateDirectory: fixtureState, ProducerID: fixtureProducer}
}

func TestRoundTripAndEncodeOwnership(t *testing.T) {
	for _, r := range []Registration{external(), bundled()} {
		t.Run(r.Mode, func(t *testing.T) {
			before := r
			encoded, err := Encode(r)
			if err != nil {
				t.Fatal(err)
			}
			decoded, digest, err := Decode(encoded, expectations())
			if err != nil || !reflect.DeepEqual(decoded, r) || len(digest) != 64 || !reflect.DeepEqual(before, r) {
				t.Fatalf("roundtrip failed: %v", err)
			}
			again, err := Encode(r)
			if err != nil || string(encoded) != string(again) || encoded[len(encoded)-1] != '}' {
				t.Fatal("encoding was not deterministic compact JSON", err)
			}
			encoded[0] = '!'
			if again[0] != '{' {
				t.Fatal("separate encoded results share storage")
			}
			if r.Mode == setupstore.ModeExternal && !strings.HasSuffix(string(again), `"rootId":null,"workspaceRoot":null,"rootEvidence":null}`) {
				t.Fatal("external fields must be explicit nulls")
			}
			if r.RootID != nil {
				*r.RootID = "changed"
				*r.WorkspaceRoot = "changed"
				r.RootEvidence.Inode = 99
				if *decoded.RootID != fixtureRoot || *decoded.WorkspaceRoot != "/synthetic/workspace" || decoded.RootEvidence.Inode != 3 {
					t.Fatal("decoded record aliases caller pointers")
				}
			}
		})
	}
}

func TestModeShapeCannotGrantAnotherModeAuthority(t *testing.T) {
	tests := []struct {
		name string
		make func() Registration
		edit func(*Registration)
	}{
		{"none has no record", external, func(r *Registration) { r.Mode = setupstore.ModeNone }},
		{"unknown mode", external, func(r *Registration) { r.Mode = "future" }},
		{"external with root ID", external, func(r *Registration) { r.RootID = pointer(fixtureRoot) }},
		{"external with workspace", external, func(r *Registration) { r.WorkspaceRoot = pointer("/workspace") }},
		{"external with evidence", external, func(r *Registration) { r.RootEvidence = bundled().RootEvidence }},
		{"bundled without root ID", bundled, func(r *Registration) { r.RootID = nil }},
		{"bundled without workspace", bundled, func(r *Registration) { r.WorkspaceRoot = nil }},
		{"bundled without evidence", bundled, func(r *Registration) { r.RootEvidence = nil }},
		{"bundled cannot claim external path", bundled, func(r *Registration) { r.CatalogueDirectory = external().CatalogueDirectory }},
		{"bundled wrong producer child", bundled, func(r *Registration) {
			r.CatalogueDirectory = strings.Replace(r.CatalogueDirectory, fixtureProducer, "pr_BAAAAAAAAAAAAAAAAAAAAA", 1)
		}},
		{"bundled old fixed path", bundled, func(r *Registration) { r.CatalogueDirectory = fixtureState + "/catalogue" }},
		{"bundled wrong leaf", bundled, func(r *Registration) { r.CatalogueDirectory += "-other" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.make()
			tt.edit(&r)
			if Validate(r) == nil {
				t.Fatal("invalid authority shape accepted")
			}
			if data, err := Encode(r); err == nil || data != nil {
				t.Fatal("encoding bypassed value checks")
			}
		})
	}
}

func TestLexicalSeparationAndSiblingPrefixes(t *testing.T) {
	for _, tt := range []struct {
		name, directory string
		bundled         bool
		valid           bool
	}{
		{"external same state", fixtureState, false, false},
		{"external inside state", fixtureState + "/external", false, false},
		{"external contains state", "/synthetic", false, false},
		{"external slash", "/", false, false},
		{"external sibling prefix", fixtureState + "-external", false, true},
		{"root same state", fixtureState, true, false},
		{"root inside state", fixtureState + "/workspace", true, false},
		{"root contains state", "/synthetic", true, false},
		{"root inside catalogue", bundled().CatalogueDirectory + "/workspace", true, false},
		{"root contains catalogue", fixtureState + "/catalogue-providers", true, false},
		{"root sibling prefix", fixtureState + "-workspace", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := external()
			if tt.bundled {
				r = bundled()
				r.WorkspaceRoot = pointer(tt.directory)
			} else {
				r.CatalogueDirectory = tt.directory
			}
			if got := Validate(r) == nil; got != tt.valid {
				t.Fatalf("valid = %v, want %v", got, tt.valid)
			}
		})
	}
}

func TestCanonicalValuesAndEvidence(t *testing.T) {
	for _, directory := range []string{"", "relative", "~/work", "/a/../b", "/a/./b", "/a//b", "/a/", "/a\x00b", "/a\xff", "/" + strings.Repeat("x", 1024)} {
		for _, field := range []string{"state", "catalogue", "workspace"} {
			r := bundled()
			switch field {
			case "state":
				r.StateDirectory = directory
			case "catalogue":
				r = external()
				r.CatalogueDirectory = directory
			case "workspace":
				r.WorkspaceRoot = pointer(directory)
			}
			if Validate(r) == nil {
				t.Fatalf("invalid %s path accepted", field)
			}
		}
	}
	r := external()
	r.CatalogueDirectory = "/" + strings.Repeat("x", 1023)
	if Validate(r) != nil {
		t.Fatal("exact path byte boundary rejected")
	}
	for _, edit := range []func(*Registration){
		func(r *Registration) { r.Schema = "aid.catalogue-registration/2" },
		func(r *Registration) { r.HostID = fixtureHost[:42] },
		func(r *Registration) { r.HostID = fixtureHost[:42] + "B" },
		func(r *Registration) { r.HostID = strings.Repeat("+", 43) },
		func(r *Registration) { r.ProducerID = "pr_" + strings.Repeat("A", 21) + "B" },
		func(r *Registration) { r.ProducerID = fixtureRoot },
		func(r *Registration) { r.RootID = pointer(fixtureProducer) },
		func(r *Registration) { r.RootID = pointer(fixtureRoot[:24] + "B") },
	} {
		r := bundled()
		edit(&r)
		if Validate(r) == nil {
			t.Fatal("invalid schema or identity accepted")
		}
	}
	for _, evidence := range []setupstore.Evidence{
		{Device: 0, Inode: 2, Birth: "2025-03-01T10:00:00Z"},
		{Device: 1, Inode: 0, Birth: "2025-03-01T10:00:00Z"},
		{Device: names.MaxRevision + 1, Inode: 2, Birth: "2025-03-01T10:00:00Z"},
		{Device: 1, Inode: names.MaxRevision + 1, Birth: "2025-03-01T10:00:00Z"},
		{Device: 1, Inode: 2, Birth: ""},
		{Device: 1, Inode: 2, Birth: "not-a-date"},
		{Device: 1, Inode: 2, Birth: "0001-01-01T00:00:00Z"},
		{Device: 1, Inode: 2, Birth: "2025-03-01T10:00:00+00:00"},
		{Device: 1, Inode: 2, Birth: "2025-03-01T11:00:00+01:00"},
		{Device: 1, Inode: 2, Birth: "2025-03-01T10:00:00.100Z"},
		{Device: 1, Inode: 2, Birth: "2025-03-01T10:00:00.1234567891Z"},
		{Device: 1, Inode: 2, Birth: "2025-02-29T10:00:00Z"},
	} {
		for _, root := range []bool{false, true} {
			r := bundled()
			if root {
				r.RootEvidence = &evidence
			} else {
				r.CatalogueEvidence = evidence
			}
			if Validate(r) == nil {
				t.Fatal("invalid directory evidence accepted")
			}
		}
	}
}

func TestFixedLayoutHelpers(t *testing.T) {
	for _, tt := range []struct {
		build func(string, string) (string, error)
		tail  string
	}{
		{CapsuleDirectory, ""},
		{RegistrationPath, "/registration.json"},
		{CatalogueDirectory, "/catalogue"},
	} {
		got, err := tt.build(fixtureState, fixtureProducer)
		if err != nil || got != fixtureState+"/catalogue-providers/"+fixtureProducer+tt.tail {
			t.Fatal("wrong fixed child", err)
		}
		for _, producer := range []string{"", "../outside", fixtureProducer + "/other", fixtureRoot, "pr_" + strings.Repeat("A", 21) + "B"} {
			if result, err := tt.build(fixtureState, producer); err == nil || result != "" {
				t.Fatal("arbitrary segment accepted")
			}
		}
		for _, state := range []string{"", "relative", "/a/..", "/a\x00b", "/a\xff", "/" + strings.Repeat("x", 1023)} {
			if result, err := tt.build(state, fixtureProducer); err == nil || result != "" {
				t.Fatal("invalid or overlong generated layout accepted")
			}
		}
	}
}

func TestEncodingByteLimitAfterEscaping(t *testing.T) {
	r := bundled()
	r.StateDirectory = "/s" + strings.Repeat("<", 940)
	r.CatalogueDirectory, _ = CatalogueDirectory(r.StateDirectory, r.ProducerID)
	r.WorkspaceRoot = pointer("/w" + strings.Repeat("<", 1000))
	if Validate(r) != nil {
		t.Fatal("authored paths should fit the value bounds")
	}
	if data, err := Encode(r); err == nil || data != nil {
		t.Fatal("encoded byte bound bypassed by JSON escaping")
	}
}

func TestDarwinRegistrationRefusesCaseVariantStateOverlap(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin exclusion policy")
	}
	r := external()
	r.CatalogueDirectory = strings.ToUpper(r.StateDirectory) + "/catalogue"
	if Validate(r) == nil {
		t.Fatal("state directory alias was accepted as an external catalogue")
	}
}
