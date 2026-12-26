package production

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/setupstore"
)

const DefinitionLimit = 64 * 1024

var errDefinition = errors.New("edited outside the operations; nothing was changed")

func serveArguments(j Job, s Spec) []string {
	args := []string{"/usr/bin/env", "-i"}
	args = append(args, envList(s.Env)...)
	args = append(args, s.Binary(j), "serve")
	if j == Dashboard {
		args = append(args, "--port", strconv.Itoa(s.effectivePort()), "--state-dir", s.State)
		if s.Version >= 2 {
			args = append(args, "--catalogue-mode", s.Mode)
		}
		if s.Catalogue != "" {
			args = append(args, "--work-catalogue", s.Catalogue)
		}
		if s.WorkspaceRoot != "" {
			args = append(args, "--workspace-root", s.WorkspaceRoot)
		}
		if s.Producer != "" {
			args = append(args, "--catalogue-producer", s.Producer)
		}
		if s.Tailscale != "" {
			args = append(args, "--tailscale-path", s.Tailscale)
		}
		args = append(args, "--history", "on")
	} else {
		args = append(args, "--state-dir", s.State)
		if s.Catalogue != "" {
			args = append(args, "--work-catalogue", s.Catalogue)
		}
	}
	if s.Version == 4 {
		args = append(args, "--launchd-socket", "Listeners")
	}
	return args
}

func definitionObject(p Layout, j Job, s Spec) map[string]any {
	args := serveArguments(j, s)
	object := map[string]any{"Label": j.Label(), "ProgramArguments": args, "RunAtLoad": true, "KeepAlive": map[string]any{"SuccessfulExit": false}, "ThrottleInterval": 60, "LimitLoadToSessionType": "Aqua", "WorkingDirectory": s.Release, "StandardOutPath": p.Log(j), "StandardErrorPath": p.Log(j)}
	if s.Version == 4 {
		// launchd caches ProgramArguments. Only the launcher reads AIDArguments
		// from the atomically replaced, private on-disk definition.
		object["ProgramArguments"] = []string{"/usr/bin/env", "-i", p.dashboardEntry(), "launch"}
		object["WorkingDirectory"] = p.Runtime
		object["AIDArguments"] = args
		object["Sockets"] = map[string]any{"Listeners": map[string]any{
			"SockFamily": "IPv4", "SockNodeName": "127.0.0.1",
			"SockServiceName": strconv.Itoa(s.effectivePort()), "SockType": "stream",
		}}
		// kickstart also observes the throttle. Stay within the command timeout.
		object["ThrottleInterval"] = 3
	}
	if j == Control {
		object["AbandonProcessGroup"] = true
	}
	if s.Version >= 2 {
		object["AIDDefinitionVersion"] = s.Version
	}
	return object
}

func RenderDefinition(p Layout, j Job, s Spec) ([]byte, error) {
	if !validJob(j) || validateSpec(p, j, s) != nil {
		return nil, errDefinition
	}
	var b bytes.Buffer
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\">\n")
	var value func(any)
	scalar := func(tag, text string) {
		fmt.Fprintf(&b, "<%s>", tag)
		_ = xml.EscapeText(&b, []byte(text))
		fmt.Fprintf(&b, "</%s>\n", tag)
	}
	value = func(v any) {
		switch x := v.(type) {
		case string:
			scalar("string", x)
		case int:
			scalar("integer", strconv.Itoa(x))
		case bool:
			fmt.Fprintf(&b, "<%t/>\n", x)
		case []string:
			b.WriteString("<array>\n")
			for _, v := range x {
				value(v)
			}
			b.WriteString("</array>\n")
		case map[string]any:
			b.WriteString("<dict>\n")
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				scalar("key", k)
				value(x[k])
			}
			b.WriteString("</dict>\n")
		}
	}
	value(definitionObject(p, j, s))
	b.WriteString("</plist>\n")
	if b.Len() > DefinitionLimit {
		return nil, errDefinition
	}
	return b.Bytes(), nil
}

func validateSpec(p Layout, j Job, s Spec) error {
	if (s.Version < 1 || s.Version > 4 || s.Version == 4 && j != Dashboard) || (s.Port != 0 && !validPort(s.Port)) || !cleanAbsolute(s.Release) || filepath.Dir(s.Release) != p.Releases() || !releaseName.MatchString(filepath.Base(s.Release)) || s.State != p.State {
		return errDefinition
	}
	for _, n := range envNames {
		if s.Env[n] == "" || strings.ContainsAny(s.Env[n], "\x00\r\n") {
			return errDefinition
		}
	}
	if len(s.Env) != 6 {
		return errDefinition
	}
	if !cleanAbsolute(s.Env["HOME"]) || !cleanAbsolute(s.Env["TMPDIR"]) || !localePattern.MatchString(s.Env["LANG"]) || len(s.Env["PATH"]) > 4096 || len(strings.Split(s.Env["PATH"], ":")) > 64 {
		return errDefinition
	}
	for _, v := range strings.Split(s.Env["PATH"], ":") {
		if !cleanAbsolute(v) {
			return errDefinition
		}
	}
	if s.Mode != "none" && s.Mode != "external" && !(s.Version >= 3 && j == Dashboard && s.Mode == "bundled") {
		return errDefinition
	}
	if s.Mode == "none" && s.Catalogue != "" || s.Mode == "external" && !cleanAbsolute(s.Catalogue) {
		return errDefinition
	}
	if j == Dashboard && s.Tailscale != "" && !cleanAbsolute(s.Tailscale) {
		return errDefinition
	}
	if s.Version == 1 && (s.Mode != "external" || j == Dashboard && s.Tailscale == "") {
		return errDefinition
	}
	// Legacy external installations have no frozen registration.
	if j == Control || s.Version < 3 || s.Mode == "none" || s.Version == 4 && s.Mode == "external" && s.Producer == "" {
		if s.Producer != "" || s.WorkspaceRoot != "" {
			return errDefinition
		}
	} else {
		if !setupstore.ValidID(setupstore.PrefixProducer, s.Producer) {
			return errDefinition
		}
		if s.Mode == "bundled" {
			dir, err := catalogueprovider.CatalogueDirectory(s.State, s.Producer)
			if err != nil || dir != s.Catalogue || !cleanAbsolute(s.WorkspaceRoot) {
				return errDefinition
			}
		} else if s.WorkspaceRoot != "" {
			return errDefinition
		}
	}
	return nil
}

// ParseDefinition compares the entire decoded object, including every fixed
// property and ordered argv. It retains no private state and invokes no tool.
func ParseDefinition(data []byte, p Layout, j Job) (Spec, error) {
	var s Spec
	object, err := parsePlist(data)
	if err != nil {
		return s, errDefinition
	}
	args, ok := definitionArgs(object)
	if !ok || len(args) < 12 {
		return s, errDefinition
	}
	s.Version = 1
	if v, found := object["AIDDefinitionVersion"]; found {
		if v != 2 && v != 3 && v != 4 {
			return s, errDefinition
		}
		s.Version = v.(int)
	}
	s.Env = map[string]string{}
	for i, n := range envNames {
		v, ok := strings.CutPrefix(args[2+i], n+"=")
		if !ok {
			return s, errDefinition
		}
		s.Env[n] = v
	}
	s.Release = filepath.Dir(filepath.Dir(args[8]))
	s.Mode = "external"
	if j == Dashboard {
		if len(args) < 16 || args[10] != "--port" {
			return s, errDefinition
		}
		parsedPort, portErr := strconv.Atoi(args[11])
		if portErr != nil || !validPort(parsedPort) {
			return s, errDefinition
		}
		if parsedPort != Port {
			s.Port = parsedPort
		}
		s.State = args[13]
		i := 14
		if s.Version >= 2 {
			if len(args) < i+2 {
				return s, errDefinition
			}
			s.Mode = args[i+1]
			i += 2
		}
		if len(args) > i+1 && args[i] == "--work-catalogue" {
			s.Catalogue = args[i+1]
			i += 2
		}
		if len(args) > i+1 && args[i] == "--workspace-root" {
			s.WorkspaceRoot = args[i+1]
			i += 2
		}
		if len(args) > i+1 && args[i] == "--catalogue-producer" {
			s.Producer = args[i+1]
			i += 2
		}
		if len(args) > i+1 && args[i] == "--tailscale-path" {
			s.Tailscale = args[i+1]
		}
	} else if j == Control {
		s.State = args[11]
		if len(args) > 13 {
			s.Catalogue = args[13]
		}
		if s.Catalogue == "" {
			s.Mode = "none"
		}
	} else {
		return s, errDefinition
	}
	if validateSpec(p, j, s) != nil || !reflect.DeepEqual(object, definitionObject(p, j, s)) {
		return s, errDefinition
	}
	return s, nil
}

func definitionArgs(m map[string]any) ([]string, bool) {
	key := "ProgramArguments"
	if m["AIDDefinitionVersion"] == 4 {
		key = "AIDArguments"
	}
	args, ok := m[key].([]string)
	return args, ok
}

// DefinitionArguments is shared with read-only doctor. It validates the whole
// XML structure and rejects duplicate keys; canonical operator validation also
// requires ParseDefinition with the verified account layout.
func DefinitionArguments(data []byte) ([]string, error) {
	m, e := parsePlist(data)
	if e != nil {
		return nil, e
	}
	a, ok := definitionArgs(m)
	if !ok || len(a) == 0 || len(a) > 64 {
		return nil, errDefinition
	}
	for _, v := range a {
		if len(v) > 8192 {
			return nil, errDefinition
		}
	}
	return a, nil
}

// PlistString parses a bounded XML plist dictionary, structurally validating
// all nested values, rejecting duplicate keys and nested copies of key, and
// returning the single top-level string value for key.
func PlistString(data []byte, key string) (string, error) {
	m, err := parsePlistWith(data, plistOptions{general: true, rootOnlyKey: key})
	if err != nil {
		return "", err
	}
	value, ok := m[key].(string)
	if !ok {
		return "", errDefinition
	}
	return value, nil
}

type plistOptions struct {
	general     bool
	rootOnlyKey string
}

// plistScalar wraps non-string scalar XML plist values parsed in general mode
// so PlistString's string type assertion accepts only XML <string> elements.
type plistScalar struct {
	tag   string
	value string
}

type plistParser struct {
	d                      *xml.Decoder
	opts                   plistOptions
	tokens                 int
	started, decl, doctype bool
}

func (p *plistParser) token() (xml.Token, error) {
	p.tokens++
	if p.tokens > 16384 {
		return nil, errDefinition
	}
	t, e := p.d.Token()
	if e != nil {
		return nil, e
	}
	switch v := t.(type) {
	case xml.Directive:
		if p.started || p.doctype || !strings.HasPrefix(strings.TrimSpace(string(v)), "DOCTYPE plist ") || bytes.ContainsAny(v, "[]") {
			return nil, errDefinition
		}
		p.doctype = true
	case xml.ProcInst:
		if p.started || p.decl || p.doctype || v.Target != "xml" {
			return nil, errDefinition
		}
		p.decl = true
	}
	return t, nil
}
func (p *plistParser) next() (xml.Token, error) {
	for {
		t, e := p.token()
		if e != nil {
			return nil, e
		}
		switch v := t.(type) {
		case xml.Comment, xml.Directive, xml.ProcInst:
			continue
		case xml.CharData:
			if len(bytes.TrimSpace(v)) != 0 {
				return nil, errDefinition
			}
		default:
			return t, nil
		}
	}
}
func (p *plistParser) scalar(start xml.StartElement) (string, error) {
	var b strings.Builder
	for {
		t, e := p.token()
		if e != nil {
			return "", e
		}
		switch v := t.(type) {
		case xml.CharData:
			b.Write(v)
		case xml.Comment:
		case xml.EndElement:
			if v.Name != start.Name {
				return "", errDefinition
			}
			return b.String(), nil
		default:
			return "", errDefinition
		}
	}
}
func (p *plistParser) value(start xml.StartElement, depth int) (any, error) {
	if depth > 32 || start.Name.Space != "" || len(start.Attr) != 0 {
		return nil, errDefinition
	}
	switch start.Name.Local {
	case "dict", "array":
		m := map[string]any{}
		a := []string{}
		var anyList []any
		for {
			t, e := p.next()
			if e != nil {
				return nil, e
			}
			if end, ok := t.(xml.EndElement); ok {
				if end.Name != start.Name {
					return nil, errDefinition
				}
				if start.Name.Local == "dict" {
					return m, nil
				}
				if p.opts.general {
					return anyList, nil
				}
				return a, nil
			}
			child, ok := t.(xml.StartElement)
			if !ok {
				return nil, errDefinition
			}
			if start.Name.Local == "dict" {
				if child.Name.Local != "key" || child.Name.Space != "" || len(child.Attr) != 0 {
					return nil, errDefinition
				}
				k, e := p.scalar(child)
				if e != nil {
					return nil, e
				}
				if _, found := m[k]; found || (p.opts.rootOnlyKey != "" && k == p.opts.rootOnlyKey && depth != 1) {
					return nil, errDefinition
				}
				t, e = p.next()
				child, ok = t.(xml.StartElement)
				if e != nil || !ok {
					return nil, errDefinition
				}
				v, e := p.value(child, depth+1)
				if e != nil {
					return nil, e
				}
				m[k] = v
			} else if p.opts.general {
				v, e := p.value(child, depth+1)
				if e != nil {
					return nil, e
				}
				anyList = append(anyList, v)
			} else {
				if child.Name.Local != "string" {
					return nil, errDefinition
				}
				v, e := p.value(child, depth+1)
				if e != nil {
					return nil, e
				}
				a = append(a, v.(string))
				if len(a) > 64 {
					return nil, errDefinition
				}
			}
		}
	case "string", "integer", "true", "false":
		s, e := p.scalar(start)
		if e != nil {
			return nil, e
		}
		switch start.Name.Local {
		case "string":
			return s, nil
		case "integer":
			if p.opts.general {
				return plistScalar{tag: "integer", value: s}, nil
			}
			n, e := strconv.Atoi(s)
			if e != nil {
				return nil, errDefinition
			}
			return n, nil
		default:
			if strings.TrimSpace(s) != "" {
				return nil, errDefinition
			}
			return start.Name.Local == "true", nil
		}
	case "real", "data", "date":
		if !p.opts.general {
			return nil, errDefinition
		}
		s, e := p.scalar(start)
		if e != nil {
			return nil, e
		}
		return plistScalar{tag: start.Name.Local, value: s}, nil
	default:
		return nil, errDefinition
	}
}
func parsePlist(data []byte) (map[string]any, error) {
	return parsePlistWith(data, plistOptions{rootOnlyKey: "ProgramArguments"})
}
func parsePlistWith(data []byte, opts plistOptions) (map[string]any, error) {
	if len(data) > DefinitionLimit {
		return nil, errDefinition
	}
	p := plistParser{d: xml.NewDecoder(bytes.NewReader(data)), opts: opts}
	t, e := p.next()
	root, ok := t.(xml.StartElement)
	if e != nil || !ok || root.Name.Local != "plist" || root.Name.Space != "" || len(root.Attr) > 1 {
		return nil, errDefinition
	}
	for _, a := range root.Attr {
		if a.Name.Space != "" || a.Name.Local != "version" || a.Value != "1.0" {
			return nil, errDefinition
		}
	}
	p.started = true
	t, e = p.next()
	start, ok := t.(xml.StartElement)
	if e != nil || !ok || start.Name.Local != "dict" {
		return nil, errDefinition
	}
	v, e := p.value(start, 1)
	if e != nil {
		return nil, errDefinition
	}
	t, e = p.next()
	end, ok := t.(xml.EndElement)
	if e != nil || !ok || end.Name != root.Name {
		return nil, errDefinition
	}
	if _, e = p.next(); e != io.EOF {
		return nil, errDefinition
	}
	return v.(map[string]any), nil
}
