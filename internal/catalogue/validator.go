package catalogue

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strconv"
	"strings"

	embedded "github.com/jochenrieger/aid/internal/catalogue/internal/schema"
	js "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// ErrValidatorUnavailable signals an operational validator failure, never an
// ordinary invalid document. Reason is a closed, source-free operational label.
type ErrValidatorUnavailable struct{ Reason string }

func (*ErrValidatorUnavailable) Error() string { return "Catalogue validator is unavailable." }

type Diagnostic struct {
	File         string `json:"file"`
	InstancePath string `json:"instancePath"`
	Category     string `json:"category"`
	Severity     string `json:"severity"`
	Message      string `json:"message,omitempty"`
	raw          *js.ValidationError
	orderPath    string
}

// SchemaError is an optional in-process seam for reviewed prose normalization.
// It can contain source values; it is deliberately excluded from JSON output.
func (d Diagnostic) SchemaError() *js.ValidationError { return d.raw }

// Validator is immutable after construction and safe for concurrent validation.
// All schema bytes and regular expressions are trusted embedded owner inputs.
type Validator struct {
	schemas   map[string]*js.Schema
	locations map[string]*js.Schema
	orders    map[string]*schemaOrder
}

// RawSchema returns the exact generated schema bytes, never a rewritten schema.
func RawSchema(name string) ([]byte, error) { return embedded.Read(name) }

// SchemaDocument returns an independent decoded owner schema for custom checks.
func SchemaDocument(name string) (map[string]any, error) {
	b, err := RawSchema(name)
	if err != nil {
		return nil, &ErrValidatorUnavailable{Reason: "schema-name"}
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, &ErrValidatorUnavailable{Reason: "schema-decode"}
	}
	return doc, nil
}

func (*Validator) SchemaDocument(name string) (map[string]any, error) {
	return SchemaDocument(name)
}

// ValidatePattern shares exactly the schema engine's compatibility and failure
// boundary for the owner's additional descriptor shape checks.
func (*Validator) ValidatePattern(pattern, value string) (matched bool, err error) {
	defer vContain(&err)
	re, err := rxCompile(pattern)
	if err != nil {
		return false, err
	}
	return re.MatchString(value), nil
}

type vDenyLoader struct{}

func (vDenyLoader) Load(string) (any, error) {
	return nil, &ErrValidatorUnavailable{Reason: "external-reference"}
}

func NewValidator() (v *Validator, err error) {
	defer vContain(&err)
	docs := make(map[string]any)
	for _, name := range []string{"project", "fleet", "tools"} {
		doc, e := SchemaDocument(name)
		if e != nil {
			return nil, e
		}
		docs[name] = doc
	}
	v, err = vNewValidator(docs, rxCompile)
	if err != nil {
		return nil, err
	}
	v.orders = map[string]*schemaOrder{}
	for name := range docs {
		raw, _ := RawSchema(name)
		v.orders[name], err = readSchemaOrder(json.NewDecoder(bytes.NewReader(raw)))
		if err != nil {
			return nil, &ErrValidatorUnavailable{Reason: "schema-order"}
		}
	}
	return v, nil
}

// vNewValidator is also the package-private test seam for synthetic schemas and
// injected regex failures. Production has no caller-provided schema surface.
func vNewValidator(docs map[string]any, engine js.RegexpEngine) (v *Validator, err error) {
	defer vContain(&err)
	c := js.NewCompiler()
	c.DefaultDraft(js.Draft2020)
	c.UseLoader(vDenyLoader{})
	c.UseRegexpEngine(engine)
	// Format/content assertions intentionally remain disabled.
	names := make([]string, 0, len(docs))
	for name := range docs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		// Refusal is structural, including an external reference to another
		// preloaded resource. The deny-loader is the second line of defence.
		if !vLocalRefs(docs[name]) {
			return nil, &ErrValidatorUnavailable{Reason: "external-reference"}
		}
		if e := c.AddResource(vURI(name), docs[name]); e != nil {
			return nil, &ErrValidatorUnavailable{Reason: "schema-resource"}
		}
	}
	v = &Validator{schemas: make(map[string]*js.Schema), locations: make(map[string]*js.Schema)}
	for _, name := range names {
		s, e := c.Compile(vURI(name))
		if e != nil {
			return nil, &ErrValidatorUnavailable{Reason: "schema-compile"}
		}
		v.schemas[name] = s
		v.index(s)
	}
	return v, nil
}

func vURI(name string) string { return "https://catalogue.invalid/embedded/" + name }

func vLocalRefs(value any) bool {
	switch x := value.(type) {
	case map[string]any:
		for key, child := range x {
			if key == "$ref" || key == "$dynamicRef" || key == "$recursiveRef" {
				ref, ok := child.(string)
				if !ok || !strings.HasPrefix(ref, "#") {
					return false
				}
			}
			if !vLocalRefs(child) {
				return false
			}
		}
	case []any:
		for _, child := range x {
			if !vLocalRefs(child) {
				return false
			}
		}
	}
	return true
}

func vContain(err *error) {
	if recovered := recover(); recovered != nil {
		if fault, ok := recovered.(rxFault); ok {
			*err = &ErrValidatorUnavailable{Reason: fault.reason}
		} else {
			panic(recovered)
		}
	}
}

func (v *Validator) index(s *js.Schema) {
	if s == nil || v.locations[s.Location] != nil {
		return
	}
	v.locations[s.Location] = s
	for _, child := range []*js.Schema{s.Ref, s.Not, s.If, s.Then, s.Else, s.Items2020, s.PropertyNames, s.Contains, s.UnevaluatedItems, s.UnevaluatedProperties} {
		v.index(child)
	}
	for _, group := range [][]*js.Schema{s.AllOf, s.AnyOf, s.OneOf, s.PrefixItems} {
		for _, child := range group {
			v.index(child)
		}
	}
	for _, group := range []map[string]*js.Schema{s.Properties, s.DependentSchemas} {
		for _, child := range group {
			v.index(child)
		}
	}
	for _, child := range s.PatternProperties {
		v.index(child)
	}
	for _, child := range []any{s.Items, s.AdditionalItems, s.AdditionalProperties} {
		if child, ok := child.(*js.Schema); ok {
			v.index(child)
		}
	}
}

// Validate returns a sorted multiset. Missing required properties each retain
// one diagnostic; anyOf/oneOf/not retain one parent finding, not their causes.
func (v *Validator) Validate(name string, value any, file string) (diagnostics []Diagnostic, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if fault, ok := recovered.(rxFault); ok {
				err = &ErrValidatorUnavailable{Reason: fault.reason}
			} else {
				panic(recovered)
			}
		}
		if err != nil {
			diagnostics = nil
		}
	}()
	if v == nil || v.schemas[name] == nil {
		return nil, &ErrValidatorUnavailable{Reason: "schema-name"}
	}
	diagnostics = []Diagnostic{}
	err = v.diagnose(v.schemas[name], value, nil, file, &diagnostics)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(diagnostics, func(i, j int) bool {
		a, b := diagnostics[i], diagnostics[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.InstancePath != b.InstancePath {
			return a.InstancePath < b.InstancePath
		}
		if a.Category != b.Category {
			return a.Category < b.Category
		}
		return a.Severity < b.Severity
	})
	return diagnostics, nil
}

// jsonschema/v6 returns early for type, const and enum. Python iter_errors
// continues with independent sibling keywords. Evaluate those three assertions
// separately on compiled copies, then evaluate the remaining compiled schema.
// Applicator branches keep the original schemas, preserving their validity.
// No generated bytes or compiled shared schema is changed.
func (v *Validator) diagnose(s *js.Schema, value any, base []string, file string, out *[]Diagnostic) error {
	for _, atom := range []*js.Schema{
		{Location: s.Location, DraftVersion: s.DraftVersion, Types: s.Types},
		{Location: s.Location, DraftVersion: s.DraftVersion, Const: s.Const},
		{Location: s.Location, DraftVersion: s.DraftVersion, Enum: s.Enum},
	} {
		if e := atom.Validate(value); e != nil {
			var ve *js.ValidationError
			if !errors.As(e, &ve) {
				return &ErrValidatorUnavailable{Reason: "schema-validation"}
			}
			for _, child := range ve.Causes {
				if _, bad := child.ErrorKind.(*kind.InvalidJsonValue); bad {
					return &ErrValidatorUnavailable{Reason: "instance-type"}
				}
				if e := vAppend(child, base, file, out); e != nil {
					return e
				}
			}
		}
	}
	rest := *s
	rest.Types, rest.Const, rest.Enum = nil, nil, nil
	if e := rest.Validate(value); e != nil {
		var ve *js.ValidationError
		if !errors.As(e, &ve) {
			return &ErrValidatorUnavailable{Reason: "schema-validation"}
		}
		return v.normalize(ve, value, base, file, out)
	}
	return nil
}

func (v *Validator) normalize(e *js.ValidationError, root any, base []string, file string, out *[]Diagnostic) error {
	switch e.ErrorKind.(type) {
	case *kind.Schema, *kind.Group, *kind.AllOf, *kind.Reference:
		for _, child := range e.Causes {
			if err := v.normalize(child, root, base, file, out); err != nil {
				return err
			}
		}
		return nil
	case *kind.Type, *kind.Enum, *kind.Const:
		s := v.locations[e.SchemaURL]
		value, ok := vAt(root, e.InstanceLocation)
		if s == nil || !ok {
			return &ErrValidatorUnavailable{Reason: "diagnostic-location"}
		}
		return v.diagnose(s, value, append(append([]string(nil), base...), e.InstanceLocation...), file, out)
	default:
		return vAppend(e, base, file, out)
	}
}

func vAt(value any, parts []string) (any, bool) {
	for _, part := range parts {
		switch x := value.(type) {
		case map[string]any:
			var ok bool
			value, ok = x[part]
			if !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			value = x[i]
		default:
			return nil, false
		}
	}
	return value, true
}

func vAppend(e *js.ValidationError, base []string, file string, out *[]Diagnostic) error {
	category := ""
	switch e.ErrorKind.(type) {
	case *kind.Type:
		category = "type"
	case *kind.Required:
		category = "required"
	case *kind.AdditionalProperties:
		category = "additional-property"
	case *kind.Enum:
		category = "enum"
	case *kind.Const:
		category = "const"
	case *kind.Pattern:
		category = "pattern"
	case *kind.UniqueItems:
		category = "unique"
	case *kind.Not, *kind.OneOf, *kind.AnyOf, *kind.FalseSchema:
		category = "composition"
	case *kind.MinLength, *kind.MaxLength, *kind.MinItems, *kind.MaxItems,
		*kind.MinProperties, *kind.MaxProperties, *kind.Minimum, *kind.Maximum,
		*kind.ExclusiveMinimum, *kind.ExclusiveMaximum, *kind.MultipleOf:
		category = "bounds"
	default:
		return &ErrValidatorUnavailable{Reason: "diagnostic-kind"}
	}
	path := ""
	for _, part := range append(append([]string(nil), base...), e.InstanceLocation...) {
		path += "/" + strings.ReplaceAll(strings.ReplaceAll(part, "~", "~0"), "/", "~1")
	}
	orderPath := path
	if _, isFalse := e.ErrorKind.(*kind.FalseSchema); isFalse {
		// Python descend(false) emits before attaching the child path. The
		// raw traversal path is retained separately for schema-order selection.
		parts := strings.Split(e.SchemaURL, "/")
		if len(parts) > 1 && (parts[len(parts)-2] == "properties" || parts[len(parts)-1] == "items" || len(parts) > 2 && parts[len(parts)-2] == "prefixItems") {
			if at := strings.LastIndex(path, "/"); at >= 0 {
				path = path[:at]
			}
		}
	}
	appendOne := func(raw *js.ValidationError) {
		*out = append(*out, Diagnostic{File: file, InstancePath: path, Category: category,
			Severity: "error", Message: "Schema " + category + " constraint failed.", raw: raw, orderPath: orderPath})
	}
	if required, ok := e.ErrorKind.(*kind.Required); ok {
		for _, property := range required.Missing {
			raw := *e
			raw.ErrorKind = &kind.Required{Missing: []string{property}}
			appendOne(&raw)
		}
	} else {
		appendOne(e)
	}
	return nil
}

// schemaOrder retains authored JSON keyword/property order without changing the
// schema bytes or the public sorted diagnostic multiset. Python's collector
// selects its first twelve findings in this order, before comparison sorting.
type schemaPair struct {
	key   string
	value *schemaOrder
}
type schemaOrder struct {
	pairs   []schemaPair
	items   []*schemaOrder
	boolean *bool
}

func readSchemaOrder(d *json.Decoder) (*schemaOrder, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	n := &schemaOrder{}
	if b, ok := token.(bool); ok {
		n.boolean = &b
	}
	switch token {
	case json.Delim('{'):
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			child, err := readSchemaOrder(d)
			if err != nil {
				return nil, err
			}
			n.pairs = append(n.pairs, schemaPair{key.(string), child})
		}
		_, err = d.Token()
	case json.Delim('['):
		for d.More() {
			child, e := readSchemaOrder(d)
			if e != nil {
				return nil, e
			}
			n.items = append(n.items, child)
		}
		_, err = d.Token()
	}
	return n, err
}
func schemaPointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}
func (v *Validator) projectDiagnostics(value any, file string) ([]Diagnostic, error) {
	diagnostics, err := v.Validate("project", value, file)
	if err != nil || len(diagnostics) == 0 {
		return diagnostics, err
	}
	if v.orders["project"] == nil {
		return nil, &ErrValidatorUnavailable{Reason: "diagnostic-order"}
	}
	type key struct{ schema, instance, keyword string }
	buckets := map[key][]Diagnostic{}
	for _, d := range diagnostics {
		name := reflect.TypeOf(d.raw.ErrorKind).Elem().Name()
		keyword := strings.ToLower(name[:1]) + name[1:]
		k := key{d.raw.SchemaURL, d.orderPath, keyword}
		buckets[k] = append(buckets[k], d)
	}
	ordered := []Diagnostic{}
	var walk func(*schemaOrder, any, string, string)
	walk = func(n *schemaOrder, instance any, uri, ptr string) {
		if n.boolean != nil && !*n.boolean {
			k := key{uri, ptr, "falseSchema"}
			ordered = append(ordered, buckets[k]...)
			delete(buckets, k)
			return
		}
		for _, pair := range n.pairs {
			keyword, child := pair.key, pair.value
			switch keyword {
			case "properties":
				if m, ok := instance.(map[string]any); ok {
					for _, property := range child.pairs {
						if val, present := m[property.key]; present {
							part := schemaPointer(property.key)
							walk(property.value, val, uri+"/properties/"+part, ptr+"/"+part)
						}
					}
				}
			case "items":
				if values, ok := instance.([]any); ok {
					for i, val := range values {
						walk(child, val, uri+"/items", ptr+"/"+strconv.Itoa(i))
					}
				}
			case "allOf":
				for i, sub := range child.items {
					walk(sub, instance, uri+"/allOf/"+strconv.Itoa(i), ptr)
				}
			case "if":
				// The validator already selected the active branch. Only that
				// branch has diagnostics; Python emits them at the if keyword.
				for _, branch := range n.pairs {
					if branch.key == "then" || branch.key == "else" {
						walk(branch.value, instance, uri+"/"+branch.key, ptr)
					}
				}
			case "then", "else":
			default:
				k := key{uri, ptr, keyword}
				ordered = append(ordered, buckets[k]...)
				delete(buckets, k)
			}
		}
	}
	walk(v.orders["project"], value, vURI("project")+"#", "")
	if len(ordered) != len(diagnostics) {
		return nil, &ErrValidatorUnavailable{Reason: "diagnostic-order"}
	}
	return ordered, nil
}

// child follows authored schema structure for the owner's shape validator.
func (n *schemaOrder) child(keys ...string) *schemaOrder {
	for _, key := range keys {
		if n == nil {
			return nil
		}
		var found *schemaOrder
		for _, pair := range n.pairs {
			if pair.key == key {
				found = pair.value
				break
			}
		}
		n = found
	}
	return n
}
