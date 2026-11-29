package verify

import (
	"strings"
	"testing"
)

func TestLabelProbeUsesFixedProvenanceVocabulary(t *testing.T) {
	for _, provenance := range []string{"kernel-command-name", "process-argv0", "kernel-process-state"} {
		if got := labelProvenanceShape(provenance); got != "product-label-provenance="+provenance {
			t.Fatal("known provenance was not classified")
		}
	}
	for _, provenance := range []string{"", "/private/synthetic/provenance", strings.Repeat("private-value", 1000)} {
		if got := labelProvenanceShape(provenance); got != "product-label-provenance=other" {
			t.Fatal("probe emitted unrecognised provenance")
		}
	}
}

func TestLabelProbeReportsOnlyShapesAndAuthoredMarkerPredicate(t *testing.T) {
	probe := shape("(private-label)", "<defunct>")
	if !strings.Contains(probe, "reference-defunct=true") || strings.Contains(probe, "private-label") || strings.Contains(probe, "<defunct>") {
		t.Fatal("shape probe leaked a value or lost the fixed-marker predicate")
	}
	if probe := shape("<defunct>", "private-reference"); strings.Contains(probe, "private-reference") || !strings.Contains(probe, "reference-defunct=false") {
		t.Fatal("shape probe inferred the reference marker from the product")
	}
	// Literal parentheses still differ. There is no equivalence waiver for a
	// kernel fallback, a marker, or a process-controlled parenthesised label.
	for _, product := range []string{"(literal)", "<defunct>"} {
		cached := record{fields: map[string]any{"display-label": product}}
		reference := record{fields: map[string]any{"display-label": "literal"}}
		if equivalence("display-label", cached, reference) != "" {
			t.Fatal("the mismatch was hidden by a label equivalence")
		}
	}
}
