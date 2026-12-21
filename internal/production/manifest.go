package production

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// MinimumMacOS is the minimum supported macOS version compiled into releases
// and enforced by both bundle verification and `aid doctor`.
const MinimumMacOS = "15.0"

var dottedVersionPattern = regexp.MustCompile(`^\d{1,3}(?:\.\d{1,3}){0,2}$`)

// VersionAtLeast reports whether dotted numeric version have is >= want.
func VersionAtLeast(have, want string) bool {
	parse := func(v string) ([]int, bool) {
		if !dottedVersionPattern.MatchString(v) {
			return nil, false
		}
		parts := strings.Split(v, ".")
		nums := make([]int, len(parts))
		for i, part := range parts {
			n, err := strconv.Atoi(part)
			if err != nil {
				return nil, false
			}
			nums[i] = n
		}
		return nums, true
	}
	a, okA := parse(have)
	b, okB := parse(want)
	if !okA || !okB {
		return false
	}
	for i := 0; i < max(len(a), len(b)); i++ {
		av, bv := 0, 0
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			return av > bv
		}
	}
	return true
}

// TailscaleApplication is the standard Mac App Store Tailscale CLI path shared
// by `aid doctor` and `aid service install`.
const TailscaleApplication = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"

const manifestLimit = 1024 * 1024
const binaryLimit = 128 * 1024 * 1024

const sourceCatalogueProvenance = "unavailable-before-T2"
const sourceSchemaProvenance = "unavailable-before-U3"
const validatorModule = "github.com/santhosh-tekuri/jsonschema/v6"
const validatorVersion = "v6.0.3"
const validatorPin = validatorModule + "@" + validatorVersion

var collectorFiles = []string{"agent-artifacts", "agent_artifacts.py", "report.html"}
var coreBinaries = []string{"aid", "dashboard", "aid-control"}
var nativeBinaries = []string{"aid", "dashboard", "aid-control", "agent-artifacts"}

// licenseFiles travel with an exported bundle. The manifest does not list them
// and installation does not copy them.
var licenseFiles = []string{"LICENSE", "THIRD_PARTY_LICENSES"}

func (m Manifest) nativeArtifacts() bool {
	for _, file := range m.Files {
		if file.Path == "bin/agent-artifacts" {
			return true
		}
	}
	return false
}
func (m Manifest) binaries() []string {
	if m.nativeArtifacts() {
		return nativeBinaries
	}
	return coreBinaries
}

type Manifest struct {
	Schema   string `json:"schema"`
	Version  string `json:"version"`
	Revision string `json:"revision"`
	Modified bool   `json:"modified"`
	BuiltAt  string `json:"builtAt"`
	Go       string `json:"go"`
	Platform struct {
		OS           string `json:"os"`
		Arch         string `json:"arch"`
		MinimumMacOS string `json:"minimumMacOS"`
	} `json:"platform"`
	Capabilities struct {
		DefinitionVersions []int    `json:"definitionVersions"`
		CatalogueModes     []string `json:"catalogueModes"`
	} `json:"capabilities"`
	Files      []ManifestFile `json:"files"`
	Provenance struct {
		CatalogueEngine string `json:"catalogueEngine"`
		SchemaValidator string `json:"schemaValidator"`
	} `json:"provenance"`
}
type ManifestFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   string `json:"mode"`
}

// strictJSON also rejects duplicate object members, including nested members.
func strictJSON(data []byte, dest any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var value func(int) error
	value = func(depth int) error {
		if depth > 32 {
			return errors.New("JSON depth")
		}
		token, e := d.Token()
		if e != nil {
			return e
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				keys := map[string]bool{}
				for d.More() {
					t, e := d.Token()
					k, ok := t.(string)
					if e != nil || !ok || keys[k] {
						return errors.New("JSON duplicate key")
					}
					keys[k] = true
					if e = value(depth + 1); e != nil {
						return e
					}
				}
				t, e := d.Token()
				if e != nil || t != json.Delim('}') {
					return errors.New("JSON object")
				}
			case '[':
				for d.More() {
					if e = value(depth + 1); e != nil {
						return e
					}
				}
				t, e := d.Token()
				if e != nil || t != json.Delim(']') {
					return errors.New("JSON array")
				}
			default:
				return errors.New("JSON delimiter")
			}
		}
		return nil
	}
	if e := value(0); e != nil {
		return e
	}
	if _, e := d.Token(); e != io.EOF {
		return errors.New("JSON trailing value")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dest)
}

const legacyControlUsage = `usage: aid-control <command> [--state-dir DIR] [arguments]

  enroll FILE      validate a reviewed enrollment file and install it (starts nothing)
  unenroll ID      remove an enrollment that has no open run
  serve            run the supervisor in the foreground; --work-catalogue DIR
                   derives command servers from the project declarations of
                   the saved catalogue in that directory
  status           print the current control status as JSON
  reconcile ID     clear an unresolved run after proving that nothing of it remains
  shutdown         end the supervisor; --stop-runs stops owned runs first
  hold             take the supervisor lock without creating it; prints held
                   and keeps it until standard input ends, else busy (exit 1)
                   or missing (exit 3)
  version          print the build label
`
