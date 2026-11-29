package catalogue

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	yaml "go.yaml.in/yaml/v3"
	"io"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var errYAMLCollection = errors.New("YAML constructor collection failure")

// parseYAML bounds the node graph before owner construction, then completes
// deferred container constructors before attempting JSON representability.
func parseYAML(raw []byte) (Object, error) {
	if len(raw) > 256*1024 || !utf8.Valid(raw) {
		return nil, errors.New("invalid declaration YAML: invalid text")
	}
	d := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := d.Decode(&doc); err != nil {
		if err == io.EOF {
			return Object{}, nil
		}
		return nil, errors.New("invalid declaration YAML: parse error")
	}
	var extra yaml.Node
	if err := d.Decode(&extra); err != io.EOF {
		return nil, errors.New("invalid declaration YAML: multiple documents")
	}
	active := map[*yaml.Node]bool{}
	events, weight := 0, 0
	var bound func(*yaml.Node, int) error
	bound = func(n *yaml.Node, depth int) error {
		events++
		weight += len(n.Value) + 8
		if events > 65536 || weight > 256*1024*4 {
			return errors.New("declaration exceeds expanded YAML bounds")
		}
		if active[n] {
			return errors.New("declaration contains a recursive YAML alias")
		}
		if depth > 32 {
			return errors.New("declaration exceeds YAML nesting bounds")
		}
		active[n] = true
		defer delete(active, n)
		if n.Kind == yaml.AliasNode {
			return bound(n.Alias, depth)
		}
		for _, child := range n.Content {
			next := depth + 1
			if n.Kind == yaml.DocumentNode {
				next = depth
			}
			if err := bound(child, next); err != nil {
				return err
			}
		}
		return nil
	}
	if err := bound(&doc, 0); err != nil {
		return nil, err
	}
	cache := map[*yaml.Node]any{}
	jobs := []func() error{}
	var construct func(*yaml.Node) (any, error)
	var mapping func(*yaml.Node, *ownerYAMLMap) error
	mapping = func(n *yaml.Node, out *ownerYAMLMap) error {
		entries, err := ownerFlattenMapping(n)
		if err != nil {
			return err
		}
		for i := 0; i < len(entries); i += 2 {
			key, err := construct(entries[i])
			if err != nil {
				return err
			}
			if _, err := ownerKeyIdentity(key); err != nil {
				return err
			}
			value, err := construct(entries[i+1])
			if err != nil {
				return err
			}
			if err := out.put(key, value); err != nil {
				return err
			}
		}
		return nil
	}
	construct = func(n *yaml.Node) (any, error) {
		if n.Kind == yaml.DocumentNode {
			if len(n.Content) == 0 {
				return nil, nil
			}
			return construct(n.Content[0])
		}
		if n.Kind == yaml.AliasNode {
			return construct(n.Alias)
		}
		original := n
		if value, ok := cache[n]; ok {
			return value, nil
		}
		if err := ownerYAMLTag(n); err != nil {
			return nil, err
		}
		switch n.Tag {
		case "!!map", "!!set":
			out := &ownerYAMLMap{}
			if n.Tag == "!!set" {
				cache[n] = &ownerYAMLNonJSON{kind: "set"}
			} else {
				cache[n] = out
			}
			jobs = append(jobs, func() error { return mapping(n, out) })
		case "!!seq", "!!omap", "!!pairs":
			out := &ownerYAMLSeq{}
			cache[n] = out
			jobs = append(jobs, func() error {
				if n.Kind != yaml.SequenceNode {
					return errors.New("invalid declaration YAML: parse error")
				}
				for _, child := range n.Content {
					if n.Tag == "!!seq" {
						value, err := construct(child)
						if err != nil {
							return err
						}
						out.values = append(out.values, value)
						continue
					}
					if child.Kind != yaml.MappingNode || len(child.Content) != 2 {
						return errors.New("invalid declaration YAML: parse error")
					}
					key, err := construct(child.Content[0])
					if err != nil {
						return err
					}
					value, err := construct(child.Content[1])
					if err != nil {
						return err
					}
					out.values = append(out.values, []any{key, value})
				}
				return nil
			})
		default:
			var value any
			var err error
			if n.Kind == yaml.MappingNode {
				// SafeConstructor's explicit scalar wrapper reads only its
				// YAML value key, without constructing ignored sibling values.
				if n.Tag == "!!timestamp" {
					return nil, errors.New("invalid declaration YAML: parse error")
				}
				text, err := ownerScalarValue(n)
				if err != nil {
					return nil, err
				}
				copy := *n
				copy.Kind = yaml.ScalarNode
				copy.Value = text
				n = &copy
			}
			if n.Tag == "!!null" {
				value = nil
			} else if n.Style&yaml.TaggedStyle != 0 {
				value, err = ownerYAMLScalar(n)
			} else {
				value = n.Value
			}
			if err != nil {
				return nil, err
			}
			cache[original] = value
		}
		return cache[original], nil
	}
	value, err := construct(&doc)
	if err != nil {
		return nil, err
	}
	// SafeLoader runs one queued generation at a time. A nested container's
	// constructor does not run before later scalar siblings in its parent.
	for len(jobs) > 0 {
		batch := jobs
		jobs = nil
		for _, job := range batch {
			if err := job(); err != nil {
				return nil, err
			}
		}
	}
	if value == nil {
		return Object{}, nil
	}
	m, ok := value.(*ownerYAMLMap)
	if !ok {
		return nil, errors.New("top level expected a mapping")
	}
	if err := ownerJSONCheck(m); err != nil {
		return nil, err
	}
	return ownerYAMLJSON(m).(map[string]any), nil
}

type ownerYAMLSeq struct{ values []any }
type ownerYAMLNonJSON struct{ kind, key string }

func ownerFlattenMapping(n *yaml.Node) ([]*yaml.Node, error) {
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Kind != yaml.MappingNode {
		return nil, errors.New("invalid declaration YAML: parse error")
	}
	merged, explicit := []*yaml.Node{}, []*yaml.Node{}
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if key.Tag != "!!merge" {
			if key.Tag == "!!value" {
				key.Tag = "!!str"
			}
			explicit = append(explicit, key, value)
			continue
		}
		for value.Kind == yaml.AliasNode {
			value = value.Alias
		}
		if value.Kind == yaml.MappingNode {
			pairs, err := ownerFlattenMapping(value)
			if err != nil {
				return nil, err
			}
			merged = append(merged, pairs...)
		} else if value.Kind == yaml.SequenceNode {
			for j := len(value.Content) - 1; j >= 0; j-- {
				pairs, err := ownerFlattenMapping(value.Content[j])
				if err != nil {
					return nil, err
				}
				merged = append(merged, pairs...)
			}
		} else {
			return nil, errors.New("invalid declaration YAML: merge requires mapping")
		}
	}
	return append(merged, explicit...), nil
}
func ownerJSONCheck(value any) error {
	total := 0
	add := func(n int) error {
		total += n
		if total > FileLimit*4 {
			return errors.New("expanded declaration exceeds limit")
		}
		return nil
	}
	var visit func(any) error
	visit = func(value any) error {
		switch x := value.(type) {
		case *ownerYAMLNonJSON:
			return errors.New("declaration is not JSON representable")
		case float64:
			if math.IsNaN(x) || math.IsInf(x, 0) {
				return errors.New("declaration is not JSON representable")
			}
			return add(pythonJSONSize(x))
		case *ownerYAMLMap:
			if err := add(1); err != nil {
				return err
			}
			for i, p := range x.pairs {
				if i > 0 {
					if err := add(2); err != nil {
						return err
					}
				}
				if _, bad := p.key.(*ownerYAMLNonJSON); bad {
					return errors.New("declaration is not JSON representable")
				}
				if f, ok := p.key.(float64); ok && (math.IsNaN(f) || math.IsInf(f, 0)) {
					return errors.New("declaration is not JSON representable")
				}
				if err := add(pythonJSONSize(ownerKeyJSON(p.key)) + 2); err != nil {
					return err
				}
				if err := visit(p.value); err != nil {
					return err
				}
			}
			return add(1)
		case *ownerYAMLSeq:
			return visit(x.values)
		case []any:
			if err := add(1); err != nil {
				return err
			}
			for i, v := range x {
				if i > 0 {
					if err := add(2); err != nil {
						return err
					}
				}
				if err := visit(v); err != nil {
					return err
				}
			}
			return add(1)
		default:
			return add(pythonJSONSize(value))
		}
	}
	return visit(value)
}

// Only SafeLoader constructors accepted by the pinned owner are permitted.
// Do not delegate tag construction to Node.Decode: it accepts local tags and
// marshals time.Time to JSON, unlike the owner's unknown/date refusal paths.
func ownerYAMLTag(n *yaml.Node) error {
	if n.Kind == yaml.DocumentNode || n.Kind == yaml.AliasNode {
		return nil
	}
	switch n.Tag {
	case "!!str", "!!null", "!!bool", "!!int", "!!float", "!!timestamp", "!!binary":
		if n.Kind != yaml.ScalarNode && n.Kind != yaml.MappingNode {
			return errors.New("invalid declaration YAML: parse error")
		}
	case "!!map", "!!set", "!!seq", "!!omap", "!!pairs":
		// Container kind checks run with the deferred constructor, like SafeLoader.
	default:
		return errors.New("invalid declaration YAML: unknown tag")
	}
	return nil
}
func ownerYAMLScalar(n *yaml.Node) (any, error) {
	invalid := func() (any, error) { return nil, errors.New("invalid declaration YAML: parse error") }
	switch n.Tag {
	case "!!str":
		return n.Value, nil
	case "!!null":
		return nil, nil
	case "!!binary":
		return ownerYAMLBinary(n.Value)
	case "!!timestamp":
		return ownerYAMLTimestamp(n.Value)
	case "!!bool":
		switch strings.ToLower(n.Value) {
		case "yes", "true", "on":
			return true, nil
		case "no", "false", "off":
			return false, nil
		}
		// SafeLoader raises KeyError, outside the owner source-error boundary.
		return nil, errYAMLCollection
	case "!!int":
		if n.Value == "" {
			return nil, errYAMLCollection
		}
		value := strings.ReplaceAll(n.Value, "_", "")
		if value == "" {
			return nil, errYAMLCollection
		}
		sign := 1
		if strings.HasPrefix(value, "-") {
			sign = -1
		}
		if strings.HasPrefix(value, "-") || strings.HasPrefix(value, "+") {
			value = value[1:]
		}
		if value == "" {
			return nil, errYAMLCollection
		}
		result := new(big.Int)
		if strings.Contains(value, ":") && !strings.HasPrefix(value, "0") {
			for _, part := range strings.Split(value, ":") {
				digit, ok := ownerInteger(part, 10)
				if !ok {
					return invalid()
				}
				result.Mul(result, big.NewInt(60))
				result.Add(result, digit)
			}
		} else {
			base := 10
			if strings.HasPrefix(value, "0b") {
				base = 2
				value = value[2:]
			} else if strings.HasPrefix(value, "0x") {
				base = 16
				value = value[2:]
			} else if strings.HasPrefix(value, "0") {
				base = 8
			}
			var ok bool
			result, ok = ownerInteger(value, base)
			if !ok {
				return invalid()
			}
		}
		if sign < 0 {
			result.Neg(result)
		}
		text := result.String()
		if len(strings.TrimPrefix(text, "-")) > 4300 {
			return invalid()
		}
		return json.Number(text), nil
	case "!!float":
		if n.Value == "" {
			return nil, errYAMLCollection
		}
		value := strings.ToLower(strings.ReplaceAll(n.Value, "_", ""))
		if value == "" {
			return nil, errYAMLCollection
		}
		sign := 1.0
		if strings.HasPrefix(value, "-") {
			sign = -1
		}
		if strings.HasPrefix(value, "-") || strings.HasPrefix(value, "+") {
			value = value[1:]
		}
		if value == ".inf" || value == ".nan" {
			if value == ".inf" {
				return sign * math.Inf(1), nil
			}
			return math.NaN(), nil
		}
		var result float64
		if strings.Contains(value, ":") {
			parts := strings.Split(value, ":")
			base := 1.0
			for i := len(parts) - 1; i >= 0; i-- {
				digit, err := ownerFloat(parts[i])
				if err != nil {
					return invalid()
				}
				result += digit * base
				base *= 60
			}
		} else {
			var err error
			result, err = ownerFloat(value)
			if err != nil {
				return invalid()
			}
		}
		result *= sign
		return result, nil
	}
	return invalid()
}

// Preserve Python key equality/insertion identity until the JSON boundary.
// bool/int/float equivalents share a dict key; strings remain distinct. Scalar
// aliases are constructed by walk, while sequence/mapping keys are unhashable.
type ownerYAMLPair struct{ key, value any }
type ownerYAMLMap struct {
	pairs   []ownerYAMLPair
	indices map[string]int
}

func ownerKeyIdentity(key any) (string, error) {
	switch x := key.(type) {
	case nil:
		return "null", nil
	case string:
		return "string:" + x, nil
	case bool:
		if x {
			return "number:1", nil
		}
		return "number:0", nil
	case json.Number:
		r, ok := new(big.Rat).SetString(string(x))
		if ok {
			return "number:" + r.RatString(), nil
		}
	case *ownerYAMLNonJSON:
		if x.kind != "set" {
			return "opaque:" + x.kind + ":" + x.key, nil
		}
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "nonfinite:" + strconv.FormatFloat(x, 'g', -1, 64), nil
		}
		r := new(big.Rat).SetFloat64(x)
		if r != nil {
			return "number:" + r.RatString(), nil
		}
	}
	return "", errors.New("invalid declaration YAML: unhashable key")
}
func (m *ownerYAMLMap) put(key, value any) error {
	identity, err := ownerKeyIdentity(key)
	if err != nil {
		return err
	}
	if m.indices == nil {
		m.indices = map[string]int{}
	}
	if i, ok := m.indices[identity]; ok {
		m.pairs[i].value = value
	} else {
		m.indices[identity] = len(m.pairs)
		m.pairs = append(m.pairs, ownerYAMLPair{key, value})
	}
	return nil
}
func pythonFloat(value float64) string {
	scientific := strconv.FormatFloat(value, 'e', -1, 64)
	parts := strings.Split(scientific, "e")
	exponent, _ := strconv.Atoi(parts[1])
	if exponent >= -4 && exponent < 16 {
		fixed := strconv.FormatFloat(value, 'f', -1, 64)
		if !strings.Contains(fixed, ".") {
			fixed += ".0"
		}
		return fixed
	}
	return scientific
}
func ownerKeyJSON(key any) string {
	switch x := key.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case json.Number:
		return string(x)
	case float64:
		return pythonFloat(x)
	}
	panic("non-JSON YAML key")
}
func ownerYAMLJSON(value any) any {
	switch x := value.(type) {
	case *ownerYAMLMap:
		r := Object{}
		for _, p := range x.pairs {
			r[ownerKeyJSON(p.key)] = ownerYAMLJSON(p.value)
		}
		return r
	case *ownerYAMLSeq:
		return ownerYAMLJSON(x.values)
	case []any:
		r := make([]any, len(x))
		for i, v := range x {
			r[i] = ownerYAMLJSON(v)
		}
		return r
	}
	return value
}

// SafeLoader ultimately calls Python int/float, not Go's lexical parsers.
// Decimal Unicode digits are admitted; surrounding numeric whitespace excludes
// the ASCII file/group/record/unit separators admitted by str.strip().
func ownerNumericText(s string) string {
	s = strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) })
	return strings.Map(func(r rune) rune {
		if r < 128 || !unicode.IsDigit(r) {
			return r
		}
		for _, group := range unicode.Digit.R16 {
			if uint32(r) >= uint32(group.Lo) && uint32(r) <= uint32(group.Hi) && (uint32(r)-uint32(group.Lo))%uint32(group.Stride) == 0 {
				return '0' + rune(((uint32(r)-uint32(group.Lo))/uint32(group.Stride))%10)
			}
		}
		for _, group := range unicode.Digit.R32 {
			if uint32(r) >= group.Lo && uint32(r) <= group.Hi && (uint32(r)-group.Lo)%group.Stride == 0 {
				return '0' + rune(((uint32(r)-group.Lo)/group.Stride)%10)
			}
		}
		return r
	}, s)
}
func ownerInteger(s string, base int) (*big.Int, bool) {
	s = ownerNumericText(s)
	sign := ""
	if strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-") {
		sign, s = s[:1], s[1:]
	}
	prefix := map[int]string{2: "0b", 8: "0o", 16: "0x"}[base]
	if prefix != "" && strings.HasPrefix(strings.ToLower(s), prefix) {
		s = s[2:]
	}
	if s == "" {
		return nil, false
	}
	// The pinned Python decimal constructor enforces its default digit bound.
	if base == 10 && len(s) > 4300 {
		return nil, false
	}
	return new(big.Int).SetString(sign+s, base)
}

var ownerFloatSyntax = regexp.MustCompile(`\A[+-]?(?:(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:e[+-]?[0-9]+)?|inf(?:inity)?|nan)\z`)

func ownerFloat(s string) (float64, error) {
	s = ownerNumericText(s)
	if !ownerFloatSyntax.MatchString(s) {
		return 0, errors.New("invalid float")
	}
	value, err := strconv.ParseFloat(s, 64)
	if num, ok := err.(*strconv.NumError); ok && num.Err == strconv.ErrRange {
		return value, nil
	}
	return value, err
}

// FleetSourceError exposes only a closed safe code. Source bytes and parser
// diagnostics never cross this adapter boundary.
type FleetSourceError struct{ Code string }

func (e *FleetSourceError) Error() string {
	if e.Code == "collection-failed" {
		return messages["collection-failed"]
	}
	return messages["fleet-source-malformed"]
}

// ParseFleetSource parses one bounded capture using owner scalar semantics.
// No path, filesystem, profile or ambient configuration is read. Empty/null
// YAML means a present empty mapping; only the caller can declare absence.
// Callers retain the same captured bytes for raw SHA and lexical provenance.
func ParseFleetSource(raw []byte) (Object, error) {
	if len(raw) > FileLimit {
		return nil, &FleetSourceError{Code: "fleet-source-malformed"}
	}
	value, err := parseYAML(raw)
	if err != nil {
		code := "fleet-source-malformed"
		if errors.Is(err, errYAMLCollection) {
			code = "collection-failed"
		}
		return nil, &FleetSourceError{Code: code}
	}
	return value, nil
}

// Python3.15 nonstrict base64 ignores nonalphabet ASCII and internal padding,
// but the final partial quantum still requires enough trailing padding.
func ownerYAMLBinary(value string) (any, error) {
	filtered := []byte{}
	padding := 0
	for _, r := range value {
		if r > 127 {
			return nil, errors.New("invalid declaration YAML: parse error")
		}
		if r == '=' {
			padding++
			continue
		}
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '/' {
			filtered = append(filtered, byte(r))
			padding = 0
		}
	}
	rem := len(filtered) % 4
	if rem == 1 || rem > 0 && padding < 4-rem {
		return nil, errors.New("invalid declaration YAML: parse error")
	}
	decoded, err := base64.RawStdEncoding.DecodeString(string(filtered))
	if err != nil {
		return nil, errors.New("invalid declaration YAML: parse error")
	}
	return &ownerYAMLNonJSON{kind: "binary", key: digest(decoded)}, nil
}

var ownerTimestampSyntax = regexp.MustCompile(`\A([0-9]{4})-([0-9]{1,2})-([0-9]{1,2})(?:(?:[Tt]|[ \t]+)([0-9]{1,2}):([0-9]{2}):([0-9]{2})(?:\.([0-9]*))?(?:[ \t]*(?:Z|([-+])([0-9]{1,2})(?::([0-9]{2}))?))?)?\z`)

func ownerYAMLTimestamp(value string) (any, error) {
	match := ownerTimestampSyntax.FindStringSubmatch(strings.TrimSuffix(value, "\n"))
	if match == nil {
		return nil, errYAMLCollection
	}
	ints := func(i int) int { v, _ := strconv.Atoi(match[i]); return v }
	year, month, day, hour, minute, second := ints(1), ints(2), ints(3), ints(4), ints(5), ints(6)
	date := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	if year < 1 || year > 9999 || int(date.Month()) != month || date.Day() != day || hour > 23 || minute > 59 || second > 59 || ints(9)*60+ints(10) >= 24*60 {
		return nil, errors.New("invalid declaration YAML: parse error")
	}
	return &ownerYAMLNonJSON{kind: "timestamp", key: value}, nil
}

func ownerScalarValue(n *yaml.Node) (string, error) {
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Kind == yaml.ScalarNode {
		return n.Value, nil
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			for key.Kind == yaml.AliasNode {
				key = key.Alias
			}
			if key.Tag == "!!value" || key.Kind == yaml.ScalarNode && key.Value == "=" && key.Style == 0 {
				return ownerScalarValue(n.Content[i+1])
			}
		}
	}
	return "", errors.New("invalid declaration YAML: parse error")
}
