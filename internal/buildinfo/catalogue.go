package buildinfo

import (
	"encoding/json"
	"io"
)

const (
	CatalogueValidator = "github.com/santhosh-tekuri/jsonschema/v6@v6.0.3"
	CatalogueModule    = "github.com/jochenrieger/aid/internal/catalogue"
	CatalogueRevision  = "builtin"
)

// CatalogueInfo reports whether the built-in catalogue engine is compiled into
// this binary. Engine presence alone does not claim a producer is running.
type CatalogueInfo struct {
	Schema           string `json:"schema"`
	Available        bool   `json:"available"`
	OwnerRevision    string `json:"ownerRevision,omitempty"`
	ImportLockSHA256 string `json:"importLockSHA256,omitempty"`
	Module           string `json:"module,omitempty"`
	SchemaValidator  string `json:"schemaValidator,omitempty"`
}

func ReadCatalogue() CatalogueInfo {
	if !catalogueEmbedded() {
		return CatalogueInfo{Schema: "aid.catalogue-provenance/1", Available: false}
	}
	return CatalogueInfo{
		Schema:          "aid.catalogue-provenance/1",
		Available:       true,
		OwnerRevision:   CatalogueRevision,
		Module:          CatalogueModule,
		SchemaValidator: CatalogueValidator,
	}
}

func (p CatalogueInfo) Engine() string {
	if !p.Available {
		return ""
	}
	return p.Module + "@" + p.OwnerRevision
}

func WriteCatalogue(w io.Writer) error { return json.NewEncoder(w).Encode(ReadCatalogue()) }
