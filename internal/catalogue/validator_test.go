package catalogue

import (
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	js "github.com/santhosh-tekuri/jsonschema/v6"
)

func vTuples(diagnostics []Diagnostic) [][4]string {
	result := make([][4]string, 0, len(diagnostics))
	for _, d := range diagnostics {
		result = append(result, [4]string{d.File, d.InstancePath, d.Category, d.Severity})
	}
	sort.Slice(result, func(i, j int) bool {
		for n := range result[i] {
			if result[i][n] != result[j][n] {
				return result[i][n] < result[j][n]
			}
		}
		return false
	})
	return result
}

func TestValidatorEmbeddedBytes(t *testing.T) {
	for _, name := range []string{"project", "fleet", "tools"} {
		b, err := RawSchema(name)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) == 0 {
			t.Fatalf("%s schema empty", name)
		}
		b[0] = '!'
		again, _ := RawSchema(name)
		if again[0] == '!' {
			t.Fatal("mutable embedded bytes escaped")
		}
	}
	doc, _ := SchemaDocument("project")
	doc["properties"].(map[string]any)["catalogue"] = nil
	again, _ := SchemaDocument("project")
	if again["properties"].(map[string]any)["catalogue"] == nil {
		t.Fatal("mutable schema document escaped")
	}
}

func TestValidatorIndependentSiblingDiagnostics(t *testing.T) {
	schema := map[string]any{
		"type": "object", "required": []any{"first", "second"},
		"additionalProperties": false,
		"properties": map[string]any{"a~/b": map[string]any{
			"type": "string", "enum": []any{"allowed"}, "minLength": 3,
			"not": map[string]any{"const": "x"},
		}},
		"allOf": []any{map[string]any{"required": []any{"third"}}},
	}
	v, err := vNewValidator(map[string]any{"probe": schema}, rxCompile)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics, err := v.Validate("probe", map[string]any{"a~/b": "x", "extra1": true, "extra2": true}, "test")
	if err != nil {
		t.Fatal(err)
	}
	want := [][4]string{
		{"test", "", "additional-property", "error"},
		{"test", "", "required", "error"}, {"test", "", "required", "error"}, {"test", "", "required", "error"},
		{"test", "/a~0~1b", "bounds", "error"}, {"test", "/a~0~1b", "composition", "error"}, {"test", "/a~0~1b", "enum", "error"},
	}
	if got := vTuples(diagnostics); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v; want %v", got, want)
	}
	// A type error must not suppress an independent enum or not error.
	diagnostics, err = v.Validate("probe", map[string]any{"first": true, "second": true, "third": true, "a~/b": 42.0}, "test")
	if err != nil {
		t.Fatal(err)
	}
	var categories []string
	for _, d := range diagnostics {
		if d.InstancePath == "/a~0~1b" {
			categories = append(categories, d.Category)
		}
	}
	if !reflect.DeepEqual(categories, []string{"enum", "type"}) {
		t.Fatal(categories)
	}
}

func TestValidatorCompositionAndReferenceDiagnostics(t *testing.T) {
	schema := map[string]any{
		"$defs": map[string]any{"r": map[string]any{"type": "object", "required": []any{"a", "b"}}},
		"allOf": []any{
			map[string]any{"$ref": "#/$defs/r"},
			map[string]any{"anyOf": []any{map[string]any{"required": []any{"x", "y"}}, map[string]any{"type": "string"}}},
			map[string]any{"oneOf": []any{map[string]any{"type": "number"}, map[string]any{"type": "string"}}},
			map[string]any{"not": map[string]any{"type": "object"}},
		},
	}
	v, err := vNewValidator(map[string]any{"probe": schema}, rxCompile)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics, err := v.Validate("probe", map[string]any{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	got := vTuples(diagnostics)
	want := [][4]string{{"test", "", "composition", "error"}, {"test", "", "composition", "error"}, {"test", "", "composition", "error"}, {"test", "", "required", "error"}, {"test", "", "required", "error"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v; want %v", got, want)
	}
}

func TestValidatorDeniesEveryExternalReference(t *testing.T) {
	for _, ref := range []string{"https://example.invalid/schema", "file:///etc/passwd", "../schema", "https://schemas.example.org/schemas/cag-project/2", "https://catalogue.invalid/embedded/other"} {
		t.Run(ref, func(t *testing.T) {
			_, err := vNewValidator(map[string]any{"probe": map[string]any{"$ref": ref}, "other": map[string]any{}}, rxCompile)
			var unavailable *ErrValidatorUnavailable
			if !errors.As(err, &unavailable) || unavailable.Reason != "external-reference" {
				t.Fatalf("not refused: %v", err)
			}
		})
	}
	if _, err := (vDenyLoader{}).Load("https://example.invalid"); err == nil {
		t.Fatal("loader allowed external read")
	}
}

type vFailMatcher struct {
	err        error
	panicValue any
}

func (m vFailMatcher) MatchString(string) (bool, error) {
	if m.panicValue != nil {
		panic(m.panicValue)
	}
	return false, m.err
}

func TestValidatorTypedFailureContainment(t *testing.T) {
	schema := map[string]any{"type": "object", "required": []any{"missing"}, "properties": map[string]any{"secret": map[string]any{"pattern": "^x$"}}}
	for _, fault := range []string{"timeout", "matcher-error", "unsupported"} {
		t.Run("injected-"+fault, func(t *testing.T) {
			engine := func(pattern string) (js.Regexp, error) {
				if fault == "unsupported" {
					panic(rxFault{"regexp-unsupported"})
				}
				return &pythonRegexp{pattern: pattern, matcher: vFailMatcher{err: errors.New(fault + " secret source value")}}, nil
			}
			v, err := vNewValidator(map[string]any{"probe": schema}, engine)
			var diagnostics []Diagnostic
			if err == nil {
				diagnostics, err = v.Validate("probe", map[string]any{"secret": "secret source value"}, "test")
			}
			var unavailable *ErrValidatorUnavailable
			if !errors.As(err, &unavailable) || diagnostics != nil {
				t.Fatalf("not contained: %v %v", diagnostics, err)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatal("unsafe error")
			}
		})
	}
	// Do not hide programming panics behind ordinary validator refusals.
	v, err := vNewValidator(map[string]any{"probe": schema}, func(p string) (js.Regexp, error) {
		return &pythonRegexp{p, vFailMatcher{panicValue: "programming panic"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() != "programming panic" {
			t.Error("untyped panic swallowed")
		}
	}()
	_, _ = v.Validate("probe", map[string]any{"secret": "x"}, "test")
}

func TestValidatorGenuineInvalidPattern(t *testing.T) {
	// A real bounded compile error, separate from injected failures. No
	// pathological match or wall-clock timeout timing assumption is involved.
	if _, err := rxCompile("["); err == nil {
		t.Fatal("invalid regex compiled")
	} else {
		var unavailable *ErrValidatorUnavailable
		if !errors.As(err, &unavailable) || unavailable.Reason != "regexp-compile" {
			t.Fatalf("not compile failure: %#v", err)
		}
	}
	if _, err := vNewValidator(map[string]any{"probe": map[string]any{"pattern": "["}}, rxCompile); err == nil {
		t.Fatal("malformed pattern accepted")
	}
}

func TestValidatorFormatContentAssertionsOff(t *testing.T) {
	v, err := vNewValidator(map[string]any{"probe": map[string]any{"type": "string", "format": "date-time", "contentEncoding": "base64", "contentMediaType": "application/json"}}, rxCompile)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics, err := v.Validate("probe", "not a date, base64 or JSON", "test")
	if err != nil || len(diagnostics) != 0 {
		t.Fatalf("assertions enabled: %v %v", diagnostics, err)
	}
}

func TestValidatorConcurrentAndSafeDiagnostics(t *testing.T) {
	v, err := NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	for i := 0; i < 16; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 4; j++ {
				diagnostics, err := v.Validate("project", map[string]any{"name": 42, "catalogue": map[string]any{"status": "private source value"}}, "test")
				if err != nil || len(diagnostics) != 2 {
					t.Errorf("diagnostics = %d, err = %v", len(diagnostics), err)
					return
				}
				b, err := json.Marshal(diagnostics)
				if err != nil || strings.Contains(string(b), "private source value") {
					t.Error("unsafe diagnostic JSON")
				}
			}
		}()
	}
	workers.Wait()
}
