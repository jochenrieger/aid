//go:build unix

package control

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/work"
)

type wireField struct {
	index int
	bit   uint32
}

type wireObject struct {
	fields   map[string]wireField
	required uint32
}

var wireObjects sync.Map

func wireSchema(typ reflect.Type) wireObject {
	if saved, ok := wireObjects.Load(typ); ok {
		return saved.(wireObject)
	}
	schema := wireObject{fields: make(map[string]wireField, typ.NumField())}
	for i := range typ.NumField() {
		name, option, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		bit := uint32(1) << i
		schema.fields[name] = wireField{index: i, bit: bit}
		if option != "omitempty" {
			schema.required |= bit
		}
	}
	wireObjects.Store(typ, schema)
	return schema
}

// wireDecoder assigns each value while checking the exact schema. Required
// fields, duplicates, nulls and case changes are checked even in nested rows.
type wireDecoder struct {
	*json.Decoder
}

func decodeWire[T any](data []byte) (out T, seen uint32, ok bool) {
	if !utf8.Valid(data) {
		return out, 0, false
	}
	reader := wireDecoder{json.NewDecoder(bytes.NewReader(data))}
	reader.UseNumber()
	seen, ok = reader.object(reflect.ValueOf(&out).Elem())
	if !ok {
		return out, 0, false
	}
	_, err := reader.Token()
	return out, seen, err == io.EOF
}

func (d wireDecoder) delimiter(want json.Delim) bool {
	got, err := d.Token()
	return err == nil && got == want
}

func (d wireDecoder) object(out reflect.Value) (uint32, bool) {
	if !d.delimiter('{') {
		return 0, false
	}
	schema := wireSchema(out.Type())
	var seen uint32
	for d.More() {
		token, err := d.Token()
		name, _ := token.(string)
		field, exists := schema.fields[name]
		if err != nil || !exists || seen&field.bit != 0 || !d.value(out.Field(field.index)) {
			return 0, false
		}
		seen |= field.bit
	}
	return seen, d.delimiter('}') && seen&schema.required == schema.required
}

func (d wireDecoder) value(out reflect.Value) bool {
	switch out.Kind() {
	case reflect.Pointer:
		out.Set(reflect.New(out.Type().Elem()))
		return d.value(out.Elem())
	case reflect.Struct:
		_, ok := d.object(out)
		return ok
	case reflect.Slice:
		if !d.delimiter('[') {
			return false
		}
		out.Set(reflect.MakeSlice(out.Type(), 0, 0))
		for d.More() {
			value := reflect.New(out.Type().Elem()).Elem()
			if !d.value(value) {
				return false
			}
			out.Set(reflect.Append(out, value))
		}
		return d.delimiter(']')
	}
	token, err := d.Token()
	if err != nil {
		return false
	}
	switch value := token.(type) {
	case string:
		if out.Kind() == reflect.String {
			out.SetString(value)
			return true
		}
	case bool:
		if out.Kind() == reflect.Bool {
			out.SetBool(value)
			return true
		}
	case json.Number:
		switch out.Kind() {
		case reflect.Uint64:
			value, ok := names.StrictRevision(json.RawMessage(value))
			if ok {
				out.SetUint(value)
			}
			return ok
		case reflect.Int:
			value, err := strconv.ParseInt(string(value), 10, strconv.IntSize)
			if err == nil {
				out.SetInt(value)
			}
			return err == nil
		}
	}
	return false
}

// A distinct unsigned version retains the request's plain-revision syntax,
// while the response decoder preserves the signed integer version check.
type wireRequest struct {
	Version  uint64  `json:"v"`
	Op       string  `json:"op"`
	Action   *Action `json:"action,omitempty"`
	ID       string  `json:"id,omitempty"`
	StopRuns bool    `json:"stop_runs,omitempty"`
	Context  string  `json:"context,omitempty"`
}

func decodeRequest(data []byte) (request, bool) {
	r, seen, ok := decodeWire[wireRequest](data)
	if !ok || uint64(int(r.Version)) != r.Version {
		return request{}, false
	}
	schema := wireSchema(reflect.TypeFor[wireRequest]())
	fields := schema.required
	switch r.Op {
	case opView:
	case opAct:
		fields |= schema.fields["action"].bit
	case opReconcile:
		fields |= schema.fields["id"].bit
	case opShutdown:
		fields |= seen & schema.fields["stop_runs"].bit
	case opViewBound:
		fields |= schema.fields["context"].bit
	case opActBound:
		fields |= schema.fields["context"].bit | schema.fields["action"].bit
	case opReconcileBound:
		fields |= schema.fields["context"].bit | schema.fields["id"].bit
	default:
		return request{}, false
	}
	if seen != fields ||
		(seen&schema.fields["context"].bit != 0 && !work.ValidContext(r.Context)) ||
		(seen&schema.fields["id"].bit != 0 && !enrollmentID.MatchString(r.ID)) ||
		(r.Action != nil && ValidateAction(*r.Action) != nil) {
		return request{}, false
	}
	return request{Version: int(r.Version), Op: r.Op, Action: r.Action, ID: r.ID, StopRuns: r.StopRuns, Context: r.Context}, true
}

func decodeResponse(data []byte, bound bool) (response, bool) {
	out, seen, ok := decodeWire[response](data)
	contextBit := wireSchema(reflect.TypeFor[response]()).fields["context"].bit
	if !ok || out.Envelope == nil || (seen&contextBit != 0 && (!bound || !work.ValidContext(out.Context))) {
		return response{}, false
	}
	return out, true
}
