package workorg

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const (
	nsWork     = "ns_AwMDAwMDAwMDAwMDAwMDAw"
	nsPersonal = "ns_BAQEBAQEBAQEBAQEBAQEBA"
	bindingA   = "bd_AAAAAAAAAAAAAAAAAAAAAA"
	bindingB   = "bd_BBBBBBBBBBBBBBBBBBBBBA"
)

func TestDecodeTakesExactlyTheShape(t *testing.T) {
	valid := `{"namespaces":[{"id":"` + nsWork + `","label":"Work"}],"assignments":[{"bindingId":"` + bindingA + `","namespaceId":null,"displayName":"Mine"}],"legacyMigration":"available"}`
	if _, ok := Decode(json.RawMessage(valid)); !ok {
		t.Fatal("a valid organization was refused")
	}
	for name, raw := range map[string]string{
		"unknown member":           strings.Replace(valid, `"legacyMigration"`, `"extra":1,"legacyMigration"`, 1),
		"repeated member":          strings.Replace(valid, `"legacyMigration":"available"`, `"legacyMigration":"available","legacyMigration":"dismissed"`, 1),
		"repeated namespace field": strings.Replace(valid, `"label":"Work"`, `"label":"Work","label":"Other"`, 1),
		"missing displayName":      strings.Replace(valid, `,"displayName":"Mine"`, ``, 1),
		"number label":             strings.Replace(valid, `"label":"Work"`, `"label":7`, 1),
		"object namespaces":        strings.Replace(valid, `"namespaces":[`, `"namespaces":{"a":`, 1),
		"trailing content":         valid + `{}`,
	} {
		if _, ok := Decode(json.RawMessage(raw)); ok {
			t.Error("accepted", name)
		}
	}
}

func space(id, label string) Namespace { return Namespace{ID: id, Label: label} }

func TestValidateJudgesLabelsIDsAndReferences(t *testing.T) {
	known := func(id string) bool { return id == bindingA }
	ns := nsWork
	for _, test := range []struct {
		name string
		org  Organization
		want error
	}{
		{"valid", Organization{Namespaces: []Namespace{space(nsWork, "Work"), space(nsPersonal, "Personal")}, Assignments: []Assignment{{BindingID: bindingA, NamespaceID: &ns}}, LegacyMigration: MigrationNotApplicable}, nil},
		{"case-folded duplicate", Organization{Namespaces: []Namespace{space(nsWork, "Work"), space(nsPersonal, "WORK")}, LegacyMigration: MigrationNotApplicable}, ErrLabelDuplicate},
		{"NFC and NFD are distinct", Organization{Namespaces: []Namespace{space(nsWork, "Kundä"), space(nsPersonal, "Kundä")}, LegacyMigration: MigrationNotApplicable}, nil},
		{"surrounding space", Organization{Namespaces: []Namespace{space(nsWork, "Work ")}, LegacyMigration: MigrationNotApplicable}, ErrLabelInvalid},
		{"format character", Organization{Namespaces: []Namespace{space(nsWork, "W​ork")}, LegacyMigration: MigrationNotApplicable}, ErrLabelInvalid},
		{"duplicate namespace ID", Organization{Namespaces: []Namespace{space(nsWork, "A"), space(nsWork, "B")}, LegacyMigration: MigrationNotApplicable}, ErrInvalid},
		{"malformed namespace ID", Organization{Namespaces: []Namespace{space("ns_x", "A")}, LegacyMigration: MigrationNotApplicable}, ErrInvalid},
		{"binding twice", Organization{Namespaces: []Namespace{space(nsWork, "A")}, Assignments: []Assignment{{BindingID: bindingA, NamespaceID: &ns}, {BindingID: bindingA}}, LegacyMigration: MigrationNotApplicable}, ErrInvalid},
		{"unlisted namespace", Organization{Assignments: []Assignment{{BindingID: bindingA, NamespaceID: &ns}}, LegacyMigration: MigrationNotApplicable}, ErrNamespaceUnknown},
		{"unknown binding", Organization{Namespaces: []Namespace{space(nsWork, "A")}, Assignments: []Assignment{{BindingID: bindingB, NamespaceID: &ns}}, LegacyMigration: MigrationNotApplicable}, ErrBindingUnknown},
		{"unknown migration state", Organization{LegacyMigration: "pending"}, ErrInvalid},
	} {
		if err := validate(test.org, known); !errors.Is(err, test.want) && err != test.want {
			t.Errorf("%s: %v", test.name, err)
		}
	}
	many := Organization{LegacyMigration: MigrationNotApplicable}
	for range MaxNamespaces + 1 {
		many.Namespaces = append(many.Namespaces, space(nsWork, "x"))
	}
	if validate(many, nil) != ErrNamespaceLimit {
		t.Error("the namespace limit was not applied first")
	}
}
