// Package catalogue collects bounded, read-only declaration evidence. It has no
// profile, publication, process execution, network or service-control authority.
package catalogue

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
	"unicode/utf8"
)

type Object = map[string]any

const SnapshotSchema = "cag-catalogue/1"
const DirectorySchema = "aid-directory/1"
const RequestSchema = "cag.catalogue-request/1"
const ResultSchema = "cag.catalogue-result/1"
const FileLimit = 64 * 1024
const StateLimit = 32 * 1024 * 1024

// Limits may be lowered by tests or consumers, never raised beyond owner bounds.
type Limits struct{ Directories, Projects, Records, StateBytes int }
type Options struct {
	FileSystem FileSystem
	Clock      func() time.Time
	Generation func() (string, error)
	Limits     *Limits
}
type Engine struct {
	fs         FileSystem
	clock      func() time.Time
	generation func() (string, error)
	limits     Limits
	validator  *Validator
}

func New(opts Options) (*Engine, error) {
	v, err := NewValidator()
	if err != nil {
		return nil, err
	}
	e := &Engine{fs: opts.FileSystem, clock: opts.Clock, generation: opts.Generation, limits: Limits{50000, 4096, 8192, StateLimit}, validator: v}
	if e.fs == nil {
		e.fs = OSFileSystem{}
	}
	if e.clock == nil {
		e.clock = time.Now
	}
	if e.generation == nil {
		e.generation = func() (string, error) {
			var b [16]byte
			_, err := rand.Read(b[:])
			b[6] = (b[6] & 0x0f) | 0x40
			b[8] = (b[8] & 0x3f) | 0x80
			return hex.EncodeToString(b[:]), err
		}
	}
	if opts.Limits != nil {
		l := *opts.Limits
		for _, n := range []int{l.Directories, l.Projects, l.Records, l.StateBytes} {
			if n < 0 {
				return nil, errors.New("negative limits")
			}
		}
		if l.Directories > 50000 || l.Projects > 4096 || l.Records > 8192 || l.StateBytes > StateLimit {
			return nil, errors.New("limits exceed owner bounds")
		}
		e.limits = l
	}
	return e, nil
}
func obj(v any) Object {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return Object{}
}
func arr(v any) []any {
	if a, ok := v.([]any); ok && a != nil {
		return a
	}
	return []any{}
}
func str(v any) string { s, _ := v.(string); return s }
func truth(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	case int:
		return x != 0
	}
	return true
}
func fallback(v any, d any) any {
	if truth(v) {
		return v
	}
	return d
}
func keys(m Object) []string {
	r := make([]string, 0, len(m))
	for k := range m {
		r = append(r, k)
	}
	sort.Strings(r)
	return r
}
func clone(v any) any {
	switch x := v.(type) {
	case map[string]any:
		r := Object{}
		for k, value := range x {
			r[k] = clone(value)
		}
		return r
	case []any:
		r := make([]any, len(x))
		for i, value := range x {
			r[i] = clone(value)
		}
		return r
	default:
		return v
	}
}

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func vals(v ...string) []any {
	r := make([]any, len(v))
	for i, s := range v {
		r[i] = s
	}
	return r
}
func texts(a any) []string {
	r := []string{}
	for _, v := range arr(a) {
		r = append(r, str(v))
	}
	return r
}
func stringsAny(a []string) []any {
	r := make([]any, len(a))
	for i, s := range a {
		r[i] = s
	}
	return r
}
func get(m Object, k string, d any) any {
	if v, ok := m[k]; ok {
		return v
	}
	return d
}
func pick(m Object, ks ...string) Object {
	r := Object{}
	for _, k := range ks {
		if v, ok := m[k]; ok {
			r[k] = v
		}
	}
	return r
}
func nullable(m Object, ks ...string) Object {
	r := Object{}
	for _, k := range ks {
		r[k] = m[k]
	}
	return r
}
func short(a []string) []any {
	r := []any{}
	for i, s := range a {
		if i >= 12 {
			break
		}
		lines := pythonSplitlines(s)
		if len(lines) > 0 {
			s = lines[0]
		} else {
			s = ""
		}
		runes := []rune(s)
		if len(runes) > 240 {
			s = string(runes[:240])
		}
		r = append(r, s)
	}
	return r
}

type collectionFailure string

func fail(code string) { panic(collectionFailure(code)) }

var messages = map[string]string{"fleet-invalid": "Fleet configuration is invalid.", "fleet-source-malformed": "Fleet source could not be parsed.", "fleet-source-unavailable": "Fleet source is unavailable.", "discovery-budget": "Discovery directory budget exceeded.", "project-budget": "Project budget exceeded.", "record-budget": "Record budget exceeded.", "cache-budget": "Metadata cache budget exceeded.", "source-containment": "Project registration escapes the authorized root.", "collection-failed": "Catalogue collection failed.", "validator-unavailable": "Catalogue validator is unavailable.", "request-invalid": "Catalogue request refused."}

type Failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type Result struct {
	Schema    string   `json:"schema"`
	Snapshot  Object   `json:"snapshot"`
	Directory Object   `json:"directory"`
	Failure   *Failure `json:"failure"`
}
type StatusError struct {
	Exit int
	Code string
}

func (e *StatusError) Error() string { return messages[e.Code] }
func (e *Engine) failure(ctx context.Context, code string, previous Object) (Result, error) {
	r := Result{Schema: ResultSchema, Failure: &Failure{code, messages[code]}}
	exit := 1
	if code == "request-invalid" {
		exit = 2
	} else if previous != nil {
		r.Snapshot = obj(clone(previous))
		r.Directory = e.directory(previous)
	}
	return r, &StatusError{exit, code}
}
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var s *StatusError
	if errors.As(err, &s) {
		return s.Exit
	}
	return 1
}
func (e *Engine) stamp() string { return e.clock().UTC().Format("2006-01-02T15:04:05+00:00") }
func safeSize(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return StateLimit + 1
	}
	return len(b)
}
func display(v any) string {
	if v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return fmt.Sprintf("'%s'", s)
	}
	return fmt.Sprint(v)
}

// pythonJSONSize preserves the existing metadata cache's ensure_ascii=True,
// comma/colon-space accounting independently of the compact native wire format.
func pythonJSONSize(v any) int {
	switch x := v.(type) {
	case *ownerYAMLMap:
		n := 2
		for _, p := range x.pairs {
			n += pythonJSONSize(ownerKeyJSON(p.key)) + 2 + pythonJSONSize(p.value) + 2
		}
		if len(x.pairs) > 0 {
			n -= 2
		}
		return n
	case float64:
		return len(pythonFloat(x))
	case string:
		n := 2
		for _, r := range x {
			switch {
			case r == '"' || r == '\\' || r == '\b' || r == '\f' || r == '\n' || r == '\r' || r == '\t':
				n += 2
			case r < 32 || r > 126:
				if r > 0xffff {
					n += 12
				} else {
					n += 6
				}
			default:
				n++
			}
		}
		return n
	case map[string]any:
		n := 2
		for k, value := range x {
			n += pythonJSONSize(k) + 2 + pythonJSONSize(value) + 2
		}
		if len(x) > 0 {
			n -= 2
		}
		return n
	case []any:
		n := 2
		for _, value := range x {
			n += pythonJSONSize(value) + 2
		}
		if len(x) > 0 {
			n -= 2
		}
		return n
	default:
		return safeSize(v)
	}
}

// Python str.splitlines() boundaries, including CRLF as one boundary and no
// synthetic empty line after a terminal separator. Byte budgets/readline are
// deliberately separate: frontmatter capture still recognizes physical LF.
func pythonSplitlines(s string) []string {
	lines := []string{}
	start := 0
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == '\n' || r == '\r' || r == '\v' || r == '\f' || r == '\x1c' || r == '\x1d' || r == '\x1e' || r == '\u0085' || r == '\u2028' || r == '\u2029' {
			next := i + n
			if r == '\r' && next < len(s) && s[next] == '\n' {
				next++
			}
			lines = append(lines, s[start:i])
			start = next
			i = next
		} else {
			i += n
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
