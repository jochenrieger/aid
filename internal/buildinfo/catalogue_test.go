package buildinfo

import (
	"bytes"
	"encoding/json"
	"runtime"
	"testing"
)

func TestCatalogueProofReportsBuiltinEngineMetadata(t *testing.T) {
	p := ReadCatalogue()
	if runtime.GOOS != "darwin" {
		if p.Schema != "aid.catalogue-provenance/1" || p.Available || p.Engine() != "" || p.Module != "" || p.OwnerRevision != "" {
			t.Fatal("unsupported platform claimed native provenance", p)
		}
		return
	}
	if !p.Available || p.Schema != "aid.catalogue-provenance/1" || p.Module != CatalogueModule || p.OwnerRevision != CatalogueRevision || p.SchemaValidator != CatalogueValidator {
		t.Fatal(p)
	}
	if p.Engine() != CatalogueModule+"@"+CatalogueRevision {
		t.Fatal("unexpected engine identity", p.Engine())
	}
	var out bytes.Buffer
	if WriteCatalogue(&out) != nil || !json.Valid(out.Bytes()) || bytes.Contains(out.Bytes(), []byte("unavailable")) || bytes.Contains(out.Bytes(), []byte("bundled")) {
		t.Fatal(out.String())
	}
}
