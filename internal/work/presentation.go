package work

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Optional saved evidence is bounded independently of the projection. It can
// only describe folders, never add launch declarations or control authority.
const SnapshotLimit = 32<<20 + 16384
const PresentationLimit = 512 << 10
const folderLimit = 4096

type Folder struct {
	Path      string  `json:"path"`
	Available bool    `json:"available"`
	Branch    *string `json:"branch"`
}
type ProjectFolders struct {
	ID        string   `json:"id"`
	RecordKey string   `json:"recordKey"`
	Path      string   `json:"path"`
	MainPath  *string  `json:"mainPath"`
	Folders   []Folder `json:"folders"`
}
type Presentation struct {
	SourceContext string           `json:"sourceContext"`
	Generation    string           `json:"generation"`
	Projects      []ProjectFolders `json:"projects"`
}
type savedIdentity struct {
	Git       *bool    `json:"git"`
	Canonical string   `json:"canonical_path"`
	Common    string   `json:"common_dir"`
	Errors    []string `json:"errors"`
}
type savedCache struct {
	Identity  savedIdentity `json:"identity"`
	Available bool          `json:"available"`
}
type savedRecord struct {
	ID         string `json:"id"`
	Key        string `json:"record_key"`
	Kind       string `json:"kind"`
	Provenance struct {
		Path string `json:"project_path"`
	} `json:"provenance"`
	Observed struct {
		Git       *bool    `json:"git"`
		Checkouts []Folder `json:"checkouts"`
	} `json:"observed"`
}
type savedSnapshot struct {
	Schema     string                `json:"schema"`
	Generation string                `json:"generation"`
	Cache      map[string]savedCache `json:"_cache"`
	Records    []savedRecord         `json:"records"`
}

func presentationPath(s string) bool {
	return len(s) > 0 && len(s) <= 1024 && utf8.ValidString(s) && !strings.ContainsAny(s, "\x00\r\n") && filepath.IsAbs(s) && filepath.Clean(s) == s
}
func decodeSaved(data []byte, v any) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	if d.Decode(v) != nil {
		return false
	}
	var rest any
	return d.Decode(&rest) == io.EOF
}
func copyPresentation(p *Presentation) *Presentation {
	if p == nil {
		return nil
	}
	out := &Presentation{SourceContext: p.SourceContext, Generation: p.Generation, Projects: make([]ProjectFolders, len(p.Projects))}
	for i, proj := range p.Projects {
		if proj.MainPath != nil {
			v := *proj.MainPath
			proj.MainPath = &v
		}
		folders := make([]Folder, len(proj.Folders))
		for j, f := range proj.Folders {
			if f.Branch != nil {
				b := *f.Branch
				f.Branch = &b
			}
			folders[j] = f
		}
		proj.Folders = folders
		out.Projects[i] = proj
	}
	return out
}

func (s *Service) presentation(context *string) *Presentation {
	if context == nil || s.status != "ok" || s.root == nil || s.registrationLost {
		s.pres = cachedPresentation{}
		return nil
	}
	name := "snapshot.json"
	if s.provider().Mode == "bundled" {
		name = "native-state.json"
	}
	info, err := inspectFile(s.root.Root, name, SnapshotLimit)
	if err != nil {
		s.pres = cachedPresentation{}
		return nil
	}
	if s.pres.valid && s.pres.name == name && sameFileIdentity(info, s.pres.file) && sameFileIdentity(s.identity, s.pres.dirIdentity) && s.pres.sourceContext == *context {
		if s.root.verify() != nil {
			s.pres = cachedPresentation{}
			s.loseRegistration()
			return nil
		}
		return copyPresentation(s.pres.value)
	}
	s.config.hook("presentation")
	data, err := readFile(s.root.Root, name, SnapshotLimit, info)
	s.config.hook("presentation-read")
	if s.root.verify() != nil {
		s.pres = cachedPresentation{}
		s.loseRegistration()
		return nil
	}
	if err != nil {
		s.pres = cachedPresentation{}
		return nil
	}
	var result *Presentation
	if name == "native-state.json" {
		var envelope struct {
			Schema   string          `json:"schema"`
			Snapshot json.RawMessage `json:"snapshot"`
		}
		if decodeSaved(data, &envelope) && envelope.Schema == "aid.catalogue-state/1" {
			result = projectPresentation(envelope.Snapshot, s.directory, *context)
		}
	} else {
		result = projectPresentation(data, s.directory, *context)
	}
	s.pres = cachedPresentation{valid: true, name: name, file: info, dirIdentity: s.identity, sourceContext: *context, value: result}
	return copyPresentation(result)
}
func projectPresentation(data, directory []byte, context string) *Presentation {
	var snap savedSnapshot
	var dir struct {
		Generation string `json:"generation"`
		Projects   []struct {
			ID   string `json:"id"`
			Key  string `json:"record_key"`
			Kind string `json:"kind"`
			Path string `json:"repository"`
		} `json:"projects"`
	}
	if !decodeSaved(data, &snap) || !decodeSaved(directory, &dir) || snap.Schema != "cag-catalogue/1" || snap.Generation == "" || len(snap.Generation) > 128 || snap.Generation != dir.Generation || len(snap.Cache) > folderLimit || len(snap.Records) > entryLimit {
		return nil
	}
	byKey := map[string]savedRecord{}
	for _, r := range snap.Records {
		if _, exists := byKey[r.Key]; exists {
			return nil
		}
		byKey[r.Key] = r
	}
	result := &Presentation{SourceContext: context, Generation: dir.Generation, Projects: []ProjectFolders{}}
	total := 0
entries:
	for _, entry := range dir.Projects {
		if entry.Kind != "project" {
			continue
		}
		r, ok := byKey[entry.Key]
		if !ok || r.Kind != "project" || r.ID != entry.ID || r.Provenance.Path != entry.Path || !presentationPath(entry.Path) {
			continue
		}
		row := ProjectFolders{ID: entry.ID, RecordKey: entry.Key, Path: entry.Path, Folders: []Folder{}}
		total += len(r.Observed.Checkouts)
		if total > folderLimit {
			return nil
		}
		seen := map[string]bool{}
		canonical, common := "", ""
		consistent := r.Observed.Git != nil && *r.Observed.Git && len(r.Observed.Checkouts) > 0
		containsRecord := false
		for _, f := range r.Observed.Checkouts {
			if !presentationPath(f.Path) || seen[f.Path] || f.Branch != nil && (len(*f.Branch) > 1024 || !utf8.ValidString(*f.Branch)) {
				continue entries
			}
			seen[f.Path] = true
			containsRecord = containsRecord || f.Path == entry.Path
			c, exists := snap.Cache[f.Path]
			id := c.Identity
			valid := exists && id.Git != nil && *id.Git && len(id.Errors) == 0 && presentationPath(id.Canonical) && id.Common == filepath.Join(id.Canonical, ".git") && c.Available == f.Available
			if canonical == "" {
				canonical, common = id.Canonical, id.Common
			} else if canonical != id.Canonical || common != id.Common {
				valid = false
			}
			consistent = consistent && valid
			row.Folders = append(row.Folders, f)
		}
		if consistent && containsRecord {
			row.MainPath = pointer(canonical)
		}
		// A saved non-Git root is explicit producer evidence too. Missing or
		// malformed identity fields cannot turn an unknown Git checkout into it.
		if r.Observed.Git != nil && !*r.Observed.Git && containsRecord && len(row.Folders) == 1 {
			c, exists := snap.Cache[entry.Path]
			id := c.Identity
			if exists && id.Git != nil && !*id.Git && id.Canonical == entry.Path && id.Common == "" && len(id.Errors) == 0 && c.Available == row.Folders[0].Available {
				row.MainPath = pointer(entry.Path)
			}
		}
		result.Projects = append(result.Projects, row)
	}
	b, err := json.Marshal(result)
	if err != nil || len(b) > PresentationLimit {
		return nil
	}
	return result
}
