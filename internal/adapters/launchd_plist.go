package adapters

import (
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/model"
)

const (
	LaunchdMaxFileBytes       = 256 << 10
	LaunchdMaxDepth           = 32
	LaunchdMaxTokens          = 16384
	LaunchdMaxLabelBytes      = 256
	LaunchdMaxCalendarEntries = 64
	LaunchdMaxPathEntries     = 64
)

// launchdTargets holds bounded, clean local paths extracted transiently from a
// parsed plist for read-only stat verification. It is never serialized.
type launchdTargets struct {
	programs    []string
	pathEntries []string
}

type launchdValue struct {
	kind, text string
	dict       map[string]*launchdValue
	array      []*launchdValue
}

type launchdXML struct {
	ctx         context.Context
	decoder     *xml.Decoder
	tokens      int
	issue       string
	started     bool
	doctype     bool
	declaration bool
}

// DecodeLaunchdPlist parses one bounded XML dictionary. It never resolves a
// DTD or external entity and never retains omitted fields in its result.
func DecodeLaunchdPlist(ctx context.Context, data []byte) model.LaunchdDeclaration {
	value, issue := decodeLaunchdRoot(ctx, data)
	if issue != "" {
		return model.LaunchdDeclaration{Issues: []string{issue}}
	}
	return projectLaunchd(value)
}

func decodeLaunchdRoot(ctx context.Context, data []byte) (*launchdValue, string) {
	if ctx.Err() != nil {
		return nil, "definition-canceled"
	}
	if len(data) > LaunchdMaxFileBytes {
		return nil, "definition-file-limit"
	}
	if bytes.HasPrefix(data, []byte("bplist")) {
		return nil, "definition-binary-unsupported"
	}
	p := launchdXML{ctx: ctx, decoder: xml.NewDecoder(bytes.NewReader(data))}
	t, err := p.next()
	root, ok := t.(xml.StartElement)
	if err != nil || !ok || root.Name.Space != "" || root.Name.Local != "plist" {
		return nil, p.failure()
	}
	p.started = true
	if len(root.Attr) > 1 {
		return nil, "definition-malformed"
	}
	for _, a := range root.Attr {
		if a.Name.Space != "" || a.Name.Local != "version" || a.Value != "1.0" {
			return nil, "definition-malformed"
		}
	}
	t, err = p.next()
	start, ok := t.(xml.StartElement)
	if err != nil || !ok || start.Name.Local != "dict" {
		return nil, p.failure()
	}
	v, err := p.value(start, 1)
	if err != nil {
		return nil, p.failure()
	}
	t, err = p.next()
	end, ok := t.(xml.EndElement)
	if err != nil || !ok || end.Name != root.Name {
		return nil, p.failure()
	}
	if _, err = p.next(); err != io.EOF {
		return nil, p.failure()
	}
	return v, ""
}

func (p *launchdXML) failure() string {
	if p.issue != "" {
		return p.issue
	}
	return "definition-malformed"
}

func (p *launchdXML) token() (xml.Token, error) {
	if p.ctx.Err() != nil {
		p.issue = "definition-canceled"
		return nil, io.ErrUnexpectedEOF
	}
	p.tokens++
	if p.tokens >= LaunchdMaxTokens {
		p.issue = "definition-token-limit"
		return nil, io.ErrUnexpectedEOF
	}
	t, err := p.decoder.Token()
	if err != nil {
		return nil, err
	}
	switch v := t.(type) {
	case xml.Directive:
		// encoding/xml never loads the external DTD. Reject internal subsets
		// rather than accept custom entities or an alternate grammar.
		if p.started || p.doctype || !strings.HasPrefix(strings.TrimSpace(string(v)), "DOCTYPE plist ") || bytes.ContainsAny(v, "[]") {
			return nil, io.ErrUnexpectedEOF
		}
		p.doctype = true
	case xml.ProcInst:
		if p.started || p.doctype || p.declaration || v.Target != "xml" {
			return nil, io.ErrUnexpectedEOF
		}
		p.declaration = true
	}
	return t, nil
}

func (p *launchdXML) next() (xml.Token, error) {
	for {
		t, err := p.token()
		if err != nil {
			return nil, err
		}
		switch v := t.(type) {
		case xml.CharData:
			if len(bytes.TrimSpace(v)) != 0 {
				return nil, io.ErrUnexpectedEOF
			}
		case xml.Comment, xml.Directive, xml.ProcInst:
		default:
			return t, nil
		}
	}
}

func (p *launchdXML) value(start xml.StartElement, depth int) (*launchdValue, error) {
	if depth >= LaunchdMaxDepth {
		p.issue = "definition-depth-limit"
		return nil, io.ErrUnexpectedEOF
	}
	if start.Name.Space != "" || len(start.Attr) != 0 {
		return nil, io.ErrUnexpectedEOF
	}
	v := &launchdValue{kind: start.Name.Local}
	switch v.kind {
	case "dict":
		v.dict = map[string]*launchdValue{}
		for {
			t, err := p.next()
			if err != nil {
				return nil, err
			}
			if end, ok := t.(xml.EndElement); ok && end.Name == start.Name {
				return v, nil
			}
			key, ok := t.(xml.StartElement)
			if !ok || key.Name.Local != "key" {
				return nil, io.ErrUnexpectedEOF
			}
			k, err := p.scalar(key)
			if err != nil {
				return nil, err
			}
			if _, exists := v.dict[k]; exists {
				p.issue = "definition-duplicate-key"
				return nil, io.ErrUnexpectedEOF
			}
			t, err = p.next()
			if err != nil {
				return nil, err
			}
			child, ok := t.(xml.StartElement)
			if !ok {
				return nil, io.ErrUnexpectedEOF
			}
			value, err := p.value(child, depth+1)
			if err != nil {
				return nil, err
			}
			v.dict[k] = value
		}
	case "array":
		for {
			t, err := p.next()
			if err != nil {
				return nil, err
			}
			if end, ok := t.(xml.EndElement); ok && end.Name == start.Name {
				return v, nil
			}
			child, ok := t.(xml.StartElement)
			if !ok {
				return nil, io.ErrUnexpectedEOF
			}
			value, err := p.value(child, depth+1)
			if err != nil {
				return nil, err
			}
			v.array = append(v.array, value)
		}
	case "string", "integer", "real", "date", "data", "true", "false":
		text, err := p.scalar(start)
		if err != nil {
			return nil, err
		}
		if (v.kind == "true" || v.kind == "false") && strings.TrimSpace(text) != "" {
			return nil, io.ErrUnexpectedEOF
		}
		v.text = text
		return v, nil
	default:
		return nil, io.ErrUnexpectedEOF
	}
}

func (p *launchdXML) scalar(start xml.StartElement) (string, error) {
	if start.Name.Space != "" || len(start.Attr) != 0 {
		return "", io.ErrUnexpectedEOF
	}
	var b strings.Builder
	for {
		t, err := p.token()
		if err != nil {
			return "", err
		}
		switch v := t.(type) {
		case xml.CharData:
			b.Write(v)
		case xml.Comment:
		case xml.EndElement:
			if v.Name == start.Name {
				return b.String(), nil
			}
			return "", io.ErrUnexpectedEOF
		default:
			return "", io.ErrUnexpectedEOF
		}
	}
}

func launchdBool(v *launchdValue) *bool {
	if v.kind == "true" {
		return model.Pointer(true)
	}
	if v.kind == "false" {
		return model.Pointer(false)
	}
	return nil
}

func launchdInt(v *launchdValue, min, max int64) *int64 {
	if v.kind != "integer" {
		return nil
	}
	s := strings.TrimSpace(v.text)
	if s == "" {
		return nil
	}
	for i, c := range s {
		if (c < '0' || c > '9') && !(i == 0 && (c == '-' || c == '+')) {
			return nil
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < min || n > max {
		return nil
	}
	return &n
}

func projectLaunchd(v *launchdValue) model.LaunchdDeclaration {
	out := model.LaunchdDeclaration{Issues: []string{}}
	issue := func(code string) { out.Issues = append(out.Issues, code) }
	if label := v.dict["Label"]; label != nil && label.kind == "string" && len(label.text) > 0 && len(label.text) <= LaunchdMaxLabelBytes {
		out.Label = model.Pointer(label.text)
	} else {
		issue("definition-label-invalid")
	}
	if field := v.dict["Disabled"]; field != nil {
		out.Disabled = launchdBool(field)
		if out.Disabled == nil {
			issue("definition-disabled-invalid")
		}
	}
	if field := v.dict["RunAtLoad"]; field != nil {
		out.RunAtLoad = launchdBool(field)
		if out.RunAtLoad == nil {
			issue("definition-run-at-load-invalid")
		}
	}
	if field := v.dict["StartInterval"]; field != nil {
		out.StartInterval = launchdInt(field, 1, 2147483647)
		if out.StartInterval == nil {
			issue("definition-start-interval-invalid")
		}
	}
	if field := v.dict["StartCalendarInterval"]; field != nil {
		entries := field.array
		if field.kind == "dict" {
			entries = []*launchdValue{field}
		}
		valid := field.kind == "dict" || field.kind == "array"
		if len(entries) >= LaunchdMaxCalendarEntries {
			issue("definition-calendar-limit")
			if len(entries) > LaunchdMaxCalendarEntries {
				valid = false
			}
		}
		calendars := []model.LaunchdCalendar{}
		if valid {
			for _, entry := range entries {
				calendar, ok := projectLaunchdCalendar(entry)
				if !ok {
					valid = false
					break
				}
				calendars = append(calendars, calendar)
			}
		}
		if valid {
			out.StartCalendarInterval = &calendars
		} else {
			issue("definition-calendar-invalid")
		}
	}
	if field := v.dict["KeepAlive"]; field != nil {
		if b := launchdBool(field); b != nil {
			out.KeepAlive = &model.LaunchdKeepAlive{Kind: "boolean", Value: b, Conditions: []string{}}
		} else if field.kind == "dict" {
			k := &model.LaunchdKeepAlive{Kind: "conditional", Conditions: []string{}}
			valid := true
			for name, value := range field.dict {
				switch name {
				case "SuccessfulExit", "Crashed", "NetworkState":
					if launchdBool(value) == nil {
						valid = false
					}
				case "PathState", "OtherJobEnabled":
					if value.kind != "dict" {
						valid = false
					} else {
						for _, nested := range value.dict {
							if launchdBool(nested) == nil {
								valid = false
							}
						}
					}
				default:
					k.Omitted = true
					continue
				}
				k.Conditions = append(k.Conditions, name)
				if name == "NetworkState" {
					issue("definition-network-state-unimplemented")
				}
			}
			sort.Strings(k.Conditions)
			if k.Omitted {
				issue("definition-keep-alive-omitted")
			}
			if valid {
				out.KeepAlive = k
			} else {
				issue("definition-keep-alive-invalid")
			}
		} else {
			issue("definition-keep-alive-invalid")
		}
	}
	return out
}

func projectLaunchdCalendar(v *launchdValue) (model.LaunchdCalendar, bool) {
	out := model.LaunchdCalendar{}
	if v.kind != "dict" {
		return out, false
	}
	for name, value := range v.dict {
		var dest **int
		var min, max int64
		switch name {
		case "Minute":
			dest = &out.Minute
			max = 59
		case "Hour":
			dest = &out.Hour
			max = 23
		case "Day":
			dest = &out.Day
			min = 1
			max = 31
		case "Weekday":
			dest = &out.Weekday
			max = 7
		case "Month":
			dest = &out.Month
			min = 1
			max = 12
		default:
			return model.LaunchdCalendar{}, false
		}
		n := launchdInt(value, min, max)
		if n == nil {
			return model.LaunchdCalendar{}, false
		}
		*dest = model.Pointer(int(*n))
	}
	return out, true
}

func cleanLocalLaunchdPath(raw string) (string, bool) {
	if raw == "" || len(raw) > 4096 || !utf8.ValidString(raw) {
		return "", false
	}
	if strings.ContainsAny(raw, "\x00\r\n") || !strings.HasPrefix(raw, "/") {
		return "", false
	}
	for _, segment := range strings.Split(raw, "/") {
		if segment == ".." {
			return "", false
		}
	}
	cleaned := path.Clean(raw)
	// Skip macOS autofs/network mount points and device nodes to avoid blocking
	// or triggering automounts during read-only stat checks.
	for _, prefix := range []string{"/net", "/Network", "/dev", "/home", "/System/Volumes/Data/home"} {
		if cleaned == prefix || strings.HasPrefix(cleaned, prefix+"/") {
			return "", false
		}
	}
	return cleaned, true
}

func launchdStringArray(v *launchdValue) ([]string, bool) {
	if v == nil || v.kind != "array" {
		return nil, false
	}
	out := make([]string, 0, len(v.array))
	for _, item := range v.array {
		if item == nil || item.kind != "string" {
			return nil, false
		}
		out = append(out, item.text)
	}
	return out, true
}

func parseEnvInvocation(args []string) (clearEnv bool, envPath string, hasPath bool, invoked string) {
	i := 0
	for i < len(args) {
		arg := args[i]
		if arg == "--" {
			i++
			break
		}
		if arg == "-i" {
			clearEnv = true
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return false, "", false, ""
		}
		break
	}
	for i < len(args) {
		arg := args[i]
		eq := strings.IndexByte(arg, '=')
		if eq <= 0 || strings.HasPrefix(arg, "/") {
			break
		}
		if arg[:eq] == "PATH" {
			envPath = arg[eq+1:]
			hasPath = true
		}
		i++
	}
	if i < len(args) {
		invoked = args[i]
	}
	return clearEnv, envPath, hasPath, invoked
}

func extractLaunchdTargets(v *launchdValue) launchdTargets {
	var out launchdTargets
	seenPrograms := map[string]bool{}
	addProgram := func(raw string) {
		cleaned, ok := cleanLocalLaunchdPath(raw)
		if !ok || seenPrograms[cleaned] {
			return
		}
		seenPrograms[cleaned] = true
		out.programs = append(out.programs, cleaned)
	}
	seenPaths := map[string]bool{}
	addPathValue := func(raw string) {
		if raw == "" {
			return
		}
		for _, segment := range strings.Split(raw, ":") {
			if len(out.pathEntries) >= LaunchdMaxPathEntries {
				return
			}
			cleaned, ok := cleanLocalLaunchdPath(segment)
			if !ok || seenPaths[cleaned] {
				continue
			}
			seenPaths[cleaned] = true
			out.pathEntries = append(out.pathEntries, cleaned)
		}
	}

	envClearedOrOverridden := false
	inspectArgv := func(program string, args []string) {
		execPath := program
		if execPath == "" && len(args) > 0 {
			execPath = args[0]
		}
		if execPath == "" {
			return
		}
		cleaned, ok := cleanLocalLaunchdPath(execPath)
		if ok && cleaned == "/usr/bin/env" {
			if len(args) <= 1 {
				addProgram(cleaned)
				return
			}
			clearEnv, envPath, hasPath, invoked := parseEnvInvocation(args[1:])
			if clearEnv || hasPath {
				envClearedOrOverridden = true
			}
			if hasPath {
				addPathValue(envPath)
			}
			if invoked != "" {
				addProgram(invoked)
			}
			return
		}
		addProgram(execPath)
	}

	var program string
	if field := v.dict["Program"]; field != nil && field.kind == "string" {
		program = field.text
	}
	programArgs, _ := launchdStringArray(v.dict["ProgramArguments"])
	inspectArgv(program, programArgs)

	if aidArgs, ok := launchdStringArray(v.dict["AIDArguments"]); ok && len(aidArgs) > 0 {
		inspectArgv("", aidArgs)
	}

	// Only inspect EnvironmentVariables.PATH; never retain or expose any other
	// environment variable names or values.
	if !envClearedOrOverridden {
		if env := v.dict["EnvironmentVariables"]; env != nil && env.kind == "dict" {
			if pathField := env.dict["PATH"]; pathField != nil && pathField.kind == "string" {
				addPathValue(pathField.text)
			}
		}
	}
	return out
}
