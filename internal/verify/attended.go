package verify

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/model"
)

// DDEVCheck reports the DDEV part of a run: which states were observed live,
// whether the registry stayed unchanged while the comparison ran, and the
// attended comparison with a ddev list file the user produced.
type DDEVCheck struct {
	Scheduled bool `json:"scheduled"`
	// States counts the product's records by state in the compared snapshot. A
	// state with count zero was not observed live and is covered by synthetic
	// tests only.
	States                            map[string]int `json:"states"`
	RegistryUnchangedDuringComparison *bool          `json:"registryUnchangedDuringComparison"`
	RegistryUnchangedDuringRun        *bool          `json:"registryUnchangedDuringRun"`
	Attended                          AttendedCheck  `json:"attended"`
}

// AttendedCheck compares the product with the output of ddev list
// --json-output that the user ran. The helper never runs that command.
type AttendedCheck struct {
	Provided          bool   `json:"provided"`
	FailureCode       string `json:"failureCode,omitempty"`
	FileAgeMillis     *int64 `json:"fileAgeMillis"`
	ReferenceComplete bool   `json:"referenceComplete"`
	ReferenceProjects int    `json:"referenceProjects"`
	ProductProjects   int    `json:"productProjects"`
	Matched           int    `json:"matched"`
	// Mismatches counts real differences by category.
	Mismatches map[string]int `json:"mismatches"`
	// StatedDifferences counts the differences the plan names; they are not
	// mismatches.
	StatedDifferences map[string]int `json:"statedDifferences"`
	Passed            bool           `json:"passed"`
}

const (
	maxAttendedFile = 8 << 20
	maxAttendedAge  = 2 * time.Minute
)

// undecided lists the reasons under which the observer did not decide a state.
var undecided = map[string]bool{"container-state-unmapped": true, "container-duplicate": true, "health-unavailable": true, "db-omission-undetermined": true, "identity-conflict": true}

// attendedComparison reads the user's file and compares it, in memory, with
// the product's DDEV records. Projects are matched by directory; the name and
// DDEV's status are compared with the product's name and derived status.
func attendedComparison(file string, snapshot model.Snapshot) AttendedCheck {
	check := AttendedCheck{Provided: true, Mismatches: map[string]int{}, StatedDifferences: map[string]int{}}
	source, known := sourceState(snapshot, "ddev")
	if !known || source.ObservationTime == nil {
		check.FailureCode = "product-observation-missing"
		return check
	}
	// Only a complete, fresh observation is compared with the file.
	if source.Availability != model.OK || source.Freshness != model.Fresh || !source.Complete {
		check.FailureCode = "product-observation-unverified"
		return check
	}
	info, err := os.Stat(file)
	if err != nil {
		check.FailureCode = "reference-file-missing"
		return check
	}
	age := source.ObservationTime.Sub(info.ModTime())
	millis := age.Milliseconds()
	check.FileAgeMillis = &millis
	if age > maxAttendedAge || age < -maxAttendedAge {
		check.FailureCode = "reference-file-stale"
		return check
	}
	data, problem := adapters.ReadBounded(file, maxAttendedFile)
	if problem != "" {
		check.FailureCode = "reference-file-" + problem
		return check
	}
	parsed, notices, complete, valid := parseListOutput(data)
	if !valid {
		check.FailureCode = "reference-file-invalid"
		return check
	}
	// An incomplete file means ddev list warned or left a row out.
	check.ReferenceComplete = complete
	check.ReferenceProjects = len(parsed)
	product := map[string][]model.Project{}
	for _, project := range snapshot.Projects {
		if project.SourceID == "ddev" {
			product[project.Root] = append(product[project.Root], project)
			check.ProductProjects++
		}
	}
	stated := func(project model.Project) bool {
		if project.StateReason != nil && undecided[*project.StateReason] {
			check.StatedDifferences[*project.StateReason]++
			return true
		}
		return false
	}
	listed := map[string]bool{}
	for _, reference := range parsed {
		listed[reference.root] = true
		rows := product[reference.root]
		switch {
		case len(rows) == 0:
			check.Mismatches["reference-only"]++
		case len(rows) > 1:
			// One directory under two registered names: identity-conflict.
			for _, row := range rows {
				if !stated(row) {
					check.Mismatches["duplicate-directory"]++
				}
			}
		case stated(rows[0]):
		case rows[0].Name != reference.name:
			check.Mismatches["name-mismatch"]++
		case rows[0].ReportedState != reference.status:
			check.Mismatches["status-mismatch"]++
		default:
			check.Matched++
		}
	}
	for root, rows := range product {
		if listed[root] {
			continue
		}
		for _, row := range rows {
			switch {
			case stated(row):
			case row.StateReason != nil && *row.StateReason == "project-directory-missing":
				// ddev list removes such an entry from the registry and does
				// not list it.
				check.StatedDifferences["pruned-directory-missing"]++
			case skipped(notices, row):
				// ddev list said it could not load or describe this project.
				check.StatedDifferences["skipped-by-ddev"]++
			default:
				check.Mismatches["product-only"]++
			}
		}
	}
	check.Passed = len(check.Mismatches) == 0
	return check
}

type listRow struct{ name, root, status string }

// skipped reports whether ddev list said that it left this project out. The
// four messages of DDEV 1.25.4 that do so are matched with the project's
// directory or name between their fixed words, so a message about another
// project whose path merely starts the same way does not count.
func skipped(notices []string, project model.Project) bool {
	forms := []string{
		"Something went wrong with " + project.Root + ": ",
		"The project '" + project.Root + "' no longer exists in the filesystem",
		" was found in configured directory " + project.Root + " and it is already used by project ",
		"Failed to describe project " + project.Name + ": ",
	}
	for _, notice := range notices {
		for _, form := range forms {
			if strings.Contains(notice, form) {
				return true
			}
		}
	}
	return false
}

// parseListOutput reads the output of ddev list --json-output: one JSON object
// per line, exactly one of which carries the project list under "raw". It
// keeps the name, the directory and the status of each project, and the text
// of every warning or error line. complete is false when the command warned or
// a row is unusable.
func parseListOutput(data []byte) (rows []listRow, notices []string, complete, valid bool) {
	complete = true
	lists := 0
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var envelope struct {
			Level   string             `json:"level"`
			Message string             `json:"msg"`
			Raw     *[]json.RawMessage `json:"raw"`
		}
		if json.Unmarshal(line, &envelope) != nil {
			return nil, nil, false, false
		}
		if envelope.Level != "info" && envelope.Level != "debug" {
			complete = false
			if len(notices) < 1024 {
				notices = append(notices, envelope.Message)
			}
		}
		if envelope.Raw == nil {
			continue
		}
		lists++
		for _, raw := range *envelope.Raw {
			var row struct {
				Name   *string `json:"name"`
				Root   *string `json:"approot"`
				Status *string `json:"status"`
			}
			if json.Unmarshal(raw, &row) != nil || row.Name == nil || row.Root == nil || row.Status == nil || *row.Name == "" || *row.Root == "" {
				complete = false
				continue
			}
			rows = append(rows, listRow{name: *row.Name, root: *row.Root, status: *row.Status})
		}
	}
	return rows, notices, complete, lists == 1
}

// registryDigest hashes the registry file in memory, or returns false.
func registryDigest(home string) ([32]byte, bool) {
	data, problem := adapters.ReadBounded(filepath.Join(adapters.DDEVGlobalDirectory(home, os.Getenv), "project_list.yaml"), adapters.MaxRegistryBytes)
	if problem != "" {
		return [32]byte{}, false
	}
	return sha256.Sum256(data), true
}

func projectStates(snapshot model.Snapshot) map[string]int {
	states := map[string]int{"running": 0, "paused": 0, "stopped": 0, "unknown": 0}
	for _, project := range snapshot.Projects {
		if project.SourceID != "ddev" {
			continue
		}
		if _, named := states[project.State]; named {
			states[project.State]++
		} else {
			states["unknown"]++
		}
	}
	return states
}
