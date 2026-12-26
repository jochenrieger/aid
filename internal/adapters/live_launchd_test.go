//go:build darwin && cgo

package adapters

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// TestLiveLaunchdObservation performs no job control or commands. It compares a
// product observation with a second anchored inspection and an independently
// implemented XML whitelist decoder. The file inspector is shared, so this is
// not independent verification of filesystem locality. Churn can invalidate the
// comparison. Only fixed verdicts/counts/version/timings are printed.
func TestLiveLaunchdObservation(t *testing.T) {
	if os.Getenv("AID_LIVE_LAUNCHD") != "1" {
		t.Skip("set AID_LIVE_LAUNCHD=1 to compare real current-user definitions")
	}
	version, _ := syscall.Sysctl("kern.osproductversion")
	if len(version) == 0 || len(version) > 32 || strings.Trim(version, "0123456789.") != "" {
		version = "unknown"
	}
	identity := model.NewIdentity("live-definition-check", [32]byte{8})
	source := LaunchdDefinitionsSource(LaunchdDefinitionsConfig{Identity: identity, Inspector: platform.NewDefinitionInspector()})
	for round := 1; round <= 2; round++ {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		cpuBefore, haveCPU := definitionReferenceCPU()
		started := time.Now()
		result := source.Collect(ctx)
		wall := time.Since(started)
		cpuAfter, haveAfter := definitionReferenceCPU()
		cpu := "unknown"
		if haveCPU && haveAfter && cpuAfter >= cpuBefore {
			cpu = (cpuAfter - cpuBefore).Round(time.Microsecond).String()
		}
		cancel()
		if result.Availability != model.OK || !result.Complete {
			t.Errorf("round=%d verdict=live-coverage-unverified macos=%s context=current-uid-account definitions=%d complete=false product-wall=%s product-cpu=%s", round, version, len(result.LaunchdDefinitions), wall.Round(time.Microsecond), cpu)
			continue
		}
		ctx, cancel = context.WithTimeout(context.Background(), 4*time.Second)
		inspection := platform.NewDefinitionInspector().InspectDefinitions(ctx)
		if inspection.Availability != model.OK || !inspection.Complete || inspection.Scope == nil {
			cancel()
			t.Fatal("reference inspection incomplete or scope changed")
		}
		scope := inspection.Scope
		home := identity.ID("launchd-home", strconv.FormatInt(scope.UID, 10), scope.Home, strconv.FormatUint(scope.HomeDevice, 10), strconv.FormatUint(scope.HomeInode, 10))
		directory := identity.ID("launchd-directory", home, strconv.FormatUint(scope.DirectoryDevice, 10), strconv.FormatUint(scope.DirectoryInode, 10))
		expectedScope := identity.ID("launchd-definition-scope", home, directory)
		if result.ObservationScopeID == nil || *result.ObservationScopeID != expectedScope {
			cancel()
			t.Fatal("definition namespace differs or changed")
		}
		want := map[string]liveDefinitionProjection{}
		for _, entry := range inspection.Entries {
			if entry.Present == nil || !*entry.Present || len(entry.Issues) != 0 {
				cancel()
				t.Fatal("reference candidate unverified")
			}
			declaration, err := independentDefinitionXML(ctx, entry.Data)
			if err != nil {
				cancel()
				t.Fatal("reference XML projection unavailable")
			}
			id := identity.ID("launchd-definition", "launchd-definitions", home, directory, entry.RelativeName)
			if _, duplicate := want[id]; duplicate {
				cancel()
				t.Fatal("reference identity ambiguous")
			}
			fileName := entry.RelativeName
			if len(fileName) > 255 || strings.ContainsAny(fileName, "/\\\x00") || !strings.HasSuffix(fileName, ".plist") {
				cancel()
				t.Fatal("reference filename invalid")
			}
			status := "parsed"
			if declaration.Label == nil {
				status = "empty-dictionary"
			}
			want[id] = liveDefinitionProjection{Declaration: declaration, FileName: model.Pointer(fileName), ParseStatus: status}
		}
		cancel()
		got := map[string]liveDefinitionProjection{}
		for _, row := range result.LaunchdDefinitions {
			if row.SourceID != "launchd-definitions" || row.DefinitionPresent == nil || !*row.DefinitionPresent || len(row.ID) != 64 {
				t.Fatal("product record identity invalid")
			}
			if _, duplicate := got[row.ID]; duplicate {
				t.Fatal("product identity ambiguous")
			}
			decl := row.LaunchdDeclaration
			filtered := make([]string, 0, len(decl.Issues))
			for _, code := range decl.Issues {
				switch code {
				case "definition-program-missing", "definition-program-not-executable", "definition-path-missing":
					continue
				}
				filtered = append(filtered, code)
			}
			decl.Issues = filtered
			got[row.ID] = liveDefinitionProjection{Declaration: decl, FileName: row.FileName, ParseStatus: row.ParseStatus}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("round=%d verdict=definitions-differ-or-changed product=%d reference=%d", round, len(got), len(want))
		}

		parsed, emptyDictionary, unparsed := 0, 0, 0
		for _, row := range result.LaunchdDefinitions {
			switch row.ParseStatus {
			case "parsed":
				parsed++
			case "empty-dictionary":
				emptyDictionary++
			case "unparsed":
				unparsed++
			}
		}
		t.Logf("round=%d verdict=equal-with-shared-inspector macos=%s context=current-uid-account definitions=%d parsed=%d empty-dictionary=%d unparsed=%d complete=true product-wall=%s product-cpu=%s", round, version, len(got), parsed, emptyDictionary, unparsed, wall.Round(time.Microsecond), cpu)
	}
}

type liveDefinitionProjection struct {
	Declaration model.LaunchdDeclaration
	FileName    *string
	ParseStatus string
}

func definitionReferenceCPU() (time.Duration, bool) {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return 0, false
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano()), true
}

var errDefinitionReference = errors.New("reference definition unsupported")

type referenceDefinitionNode struct {
	kind, text string
	children   []*referenceDefinitionNode
}
type referenceDefinitionXML struct {
	decoder *xml.Decoder
	ctx     context.Context
	tokens  int
}

func (r *referenceDefinitionXML) token() (xml.Token, error) {
	if r.ctx.Err() != nil || r.tokens >= 16383 {
		return nil, errDefinitionReference
	}
	r.tokens++
	t, err := r.decoder.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := t.(xml.Directive); ok && bytes.ContainsAny(d, "[]") {
		return nil, errDefinitionReference
	}
	return t, nil
}
func (r *referenceDefinitionXML) node(start xml.StartElement, depth int) (*referenceDefinitionNode, error) {
	if depth >= 32 || start.Name.Space != "" {
		return nil, errDefinitionReference
	}
	if start.Name.Local != "plist" && len(start.Attr) > 0 {
		return nil, errDefinitionReference
	}
	if start.Name.Local == "plist" {
		if len(start.Attr) > 1 {
			return nil, errDefinitionReference
		}
		for _, a := range start.Attr {
			if a.Name.Space != "" || a.Name.Local != "version" || a.Value != "1.0" {
				return nil, errDefinitionReference
			}
		}
	}
	n := &referenceDefinitionNode{kind: start.Name.Local}
	var text strings.Builder
	for {
		t, err := r.token()
		if err != nil {
			return nil, err
		}
		switch v := t.(type) {
		case xml.CharData:
			text.Write(v)
		case xml.StartElement:
			child, err := r.node(v, depth+1)
			if err != nil {
				return nil, err
			}
			n.children = append(n.children, child)
		case xml.EndElement:
			if v.Name != start.Name {
				return nil, errDefinitionReference
			}
			n.text = text.String()
			return n, nil
		case xml.Comment:
		default:
			return nil, errDefinitionReference
		}
	}
}
func referenceDictionary(n *referenceDefinitionNode) (map[string]*referenceDefinitionNode, error) {
	if n.kind != "dict" || len(n.children)%2 != 0 || strings.TrimSpace(n.text) != "" {
		return nil, errDefinitionReference
	}
	out := map[string]*referenceDefinitionNode{}
	for i := 0; i < len(n.children); i += 2 {
		key := n.children[i]
		if key.kind != "key" || len(key.children) != 0 {
			return nil, errDefinitionReference
		}
		if _, duplicate := out[key.text]; duplicate {
			return nil, errDefinitionReference
		}
		out[key.text] = n.children[i+1]
	}
	return out, nil
}

func referenceDefinitionTreeValid(n *referenceDefinitionNode) bool {
	switch n.kind {
	case "dict":
		values, err := referenceDictionary(n)
		if err != nil {
			return false
		}
		for _, child := range values {
			if !referenceDefinitionTreeValid(child) {
				return false
			}
		}
		return true
	case "array":
		if strings.TrimSpace(n.text) != "" {
			return false
		}
		for _, child := range n.children {
			if !referenceDefinitionTreeValid(child) {
				return false
			}
		}
		return true
	case "string", "integer", "real", "date", "data":
		return len(n.children) == 0
	case "true", "false":
		return len(n.children) == 0 && strings.TrimSpace(n.text) == ""
	default:
		return false
	}
}
func referenceBoolean(n *referenceDefinitionNode) (*bool, error) {
	if n == nil {
		return nil, nil
	}
	if n.kind == "true" && strings.TrimSpace(n.text) == "" && len(n.children) == 0 {
		return model.Pointer(true), nil
	}
	if n.kind == "false" && strings.TrimSpace(n.text) == "" && len(n.children) == 0 {
		return model.Pointer(false), nil
	}
	return nil, errDefinitionReference
}
func referenceInteger(n *referenceDefinitionNode, min, max int64) (*int64, error) {
	if n == nil {
		return nil, nil
	}
	if n.kind != "integer" || len(n.children) != 0 {
		return nil, errDefinitionReference
	}
	value, err := strconv.ParseInt(strings.TrimSpace(n.text), 10, 64)
	if err != nil || value < min || value > max {
		return nil, errDefinitionReference
	}
	return &value, nil
}

func independentDefinitionXML(ctx context.Context, data []byte) (model.LaunchdDeclaration, error) {
	out := model.LaunchdDeclaration{Issues: []string{}}
	if len(data) >= 256<<10 {
		return out, errDefinitionReference
	}
	r := referenceDefinitionXML{decoder: xml.NewDecoder(bytes.NewReader(data)), ctx: ctx}
	var root *referenceDefinitionNode
	for {
		token, err := r.token()
		if err != nil {
			return out, err
		}
		if start, ok := token.(xml.StartElement); ok {
			root, err = r.node(start, 0)
			if err != nil {
				return out, err
			}
			break
		}
		switch value := token.(type) {
		case xml.CharData:
			if len(bytes.TrimSpace(value)) != 0 {
				return out, errDefinitionReference
			}
		case xml.ProcInst:
			if value.Target != "xml" {
				return out, errDefinitionReference
			}
		case xml.Directive:
			if !strings.HasPrefix(strings.TrimSpace(string(value)), "DOCTYPE plist ") {
				return out, errDefinitionReference
			}
		case xml.Comment:
		default:
			return out, errDefinitionReference
		}
	}
	if root.kind != "plist" || len(root.children) != 1 || strings.TrimSpace(root.text) != "" {
		return out, errDefinitionReference
	}
	if !referenceDefinitionTreeValid(root.children[0]) {
		return out, errDefinitionReference
	}
	for {
		token, err := r.token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, err
		}
		switch value := token.(type) {
		case xml.CharData:
			if len(bytes.TrimSpace(value)) != 0 {
				return out, errDefinitionReference
			}
		case xml.Comment:
		default:
			return out, errDefinitionReference
		}
	}
	fields, err := referenceDictionary(root.children[0])
	if err != nil {
		return out, err
	}
	if len(fields) == 0 {
		return out, nil
	}
	label := fields["Label"]
	if label == nil || label.kind != "string" || label.text == "" || len(label.text) > 256 || len(label.children) > 0 {
		return out, errDefinitionReference
	}
	out.Label = model.Pointer(label.text)
	if out.Disabled, err = referenceBoolean(fields["Disabled"]); err != nil {
		return out, err
	}
	if out.RunAtLoad, err = referenceBoolean(fields["RunAtLoad"]); err != nil {
		return out, err
	}
	if out.StartInterval, err = referenceInteger(fields["StartInterval"], 1, 2147483647); err != nil {
		return out, err
	}
	if calendar := fields["StartCalendarInterval"]; calendar != nil {
		entries := calendar.children
		if calendar.kind == "dict" {
			entries = []*referenceDefinitionNode{calendar}
		} else if calendar.kind != "array" {
			return out, errDefinitionReference
		}
		if len(entries) >= 64 {
			return out, errDefinitionReference
		}
		values := []model.LaunchdCalendar{}
		for _, entry := range entries {
			components, err := referenceDictionary(entry)
			if err != nil {
				return out, err
			}
			value := model.LaunchdCalendar{}
			for key, node := range components {
				var dest **int
				var low, high int64
				switch key {
				case "Minute":
					dest = &value.Minute
					high = 59
				case "Hour":
					dest = &value.Hour
					high = 23
				case "Day":
					dest = &value.Day
					low = 1
					high = 31
				case "Weekday":
					dest = &value.Weekday
					high = 7
				case "Month":
					dest = &value.Month
					low = 1
					high = 12
				default:
					return out, errDefinitionReference
				}
				number, err := referenceInteger(node, low, high)
				if err != nil {
					return out, err
				}
				*dest = model.Pointer(int(*number))
			}
			values = append(values, value)
		}
		out.StartCalendarInterval = &values
	}
	if keep := fields["KeepAlive"]; keep != nil {
		if keep.kind == "true" || keep.kind == "false" {
			value, err := referenceBoolean(keep)
			if err != nil {
				return out, err
			}
			out.KeepAlive = &model.LaunchdKeepAlive{Kind: "boolean", Value: value, Conditions: []string{}}
		} else {
			conditions, err := referenceDictionary(keep)
			if err != nil {
				return out, err
			}
			value := &model.LaunchdKeepAlive{Kind: "conditional", Conditions: []string{}}
			for key, node := range conditions {
				switch key {
				case "SuccessfulExit", "Crashed":
					if _, err := referenceBoolean(node); err != nil {
						return out, err
					}
				case "PathState", "OtherJobEnabled":
					nested, err := referenceDictionary(node)
					if err != nil {
						return out, err
					}
					for _, child := range nested {
						if _, err := referenceBoolean(child); err != nil {
							return out, err
						}
					}
				default:
					return out, errDefinitionReference
				}
				value.Conditions = append(value.Conditions, key)
			}
			sort.Strings(value.Conditions)
			out.KeepAlive = value
		}
	}
	return out, nil
}

func TestIndependentDefinitionXMLReferenceSynthetic(t *testing.T) {
	data := launchdDocument(launchdLabel() + `<key>Disabled</key><false/><key>StartInterval</key><integer>60</integer><key>StartCalendarInterval</key><array><dict><key>Weekday</key><integer>7</integer></dict></array><key>KeepAlive</key><dict><key>PathState</key><dict><key>/private-authored</key><true/></dict></dict>`)
	got, err := independentDefinitionXML(context.Background(), data)
	if err != nil || !reflect.DeepEqual(got, DecodeLaunchdPlist(context.Background(), data)) {
		t.Fatal("independent synthetic reference differs")
	}
	if _, err := independentDefinitionXML(context.Background(), []byte("bplist00authored")); err == nil {
		t.Fatal("unsupported reference invented declarations")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := independentDefinitionXML(ctx, data); err == nil {
		t.Fatal("reference ignored cancellation")
	}
}
