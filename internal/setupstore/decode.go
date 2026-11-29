package setupstore

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/pathmatch"
)

// The decoders below read setup.json with exactly its members at every level
// and the JSON type of each. An unknown, missing or repeated member, a
// duplicate ID or a broken invariant makes the whole document malformed.

func object(raw json.RawMessage, members ...string) (map[string]json.RawMessage, bool) {
	fields, err := names.StrictObject(raw)
	return fields, err == nil && names.HasMembers(fields, members...)
}

func isNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

// nullableString reads a string or null.
func nullableString(raw json.RawMessage) (*string, bool) {
	if isNull(raw) {
		return nil, true
	}
	value, ok := names.StrictString(raw)
	return &value, ok
}

func cleanAbsolute(path string) bool {
	return path != "" && len(path) <= MaxPathInputBytes && filepath.IsAbs(path) && filepath.Clean(path) == path
}

func stamp(raw json.RawMessage) (string, bool) {
	value, ok := names.StrictString(raw)
	if !ok {
		return "", false
	}
	_, err := time.Parse(time.RFC3339Nano, value)
	return value, err == nil
}

// DecodeEvidence reads {device, inode, birth}.
func DecodeEvidence(raw json.RawMessage) (Evidence, bool) {
	fields, ok := object(raw, "device", "inode", "birth")
	if !ok {
		return Evidence{}, false
	}
	device, deviceOK := names.StrictRevision(fields["device"])
	inode, inodeOK := names.StrictRevision(fields["inode"])
	birth, birthOK := stamp(fields["birth"])
	return Evidence{Device: device, Inode: inode, Birth: birth}, deviceOK && inodeOK && birthOK
}

func nullableEvidence(raw json.RawMessage) (*Evidence, bool) {
	if isNull(raw) {
		return nil, true
	}
	evidence, ok := DecodeEvidence(raw)
	return &evidence, ok
}

func nullableID(prefix string, raw json.RawMessage) (*string, bool) {
	value, ok := nullableString(raw)
	return value, ok && (value == nil || ValidID(prefix, *value))
}

func decodeRoot(raw json.RawMessage) (*Root, bool) {
	if isNull(raw) {
		return nil, true
	}
	fields, ok := object(raw, "rootId", "path", "evidence", "registeredAt")
	if !ok {
		return nil, false
	}
	id, idOK := names.StrictString(fields["rootId"])
	path, pathOK := names.StrictString(fields["path"])
	evidence, evidenceOK := DecodeEvidence(fields["evidence"])
	at, atOK := stamp(fields["registeredAt"])
	root := &Root{RootID: id, Path: path, Evidence: evidence, RegisteredAt: at}
	return root, idOK && pathOK && evidenceOK && atOK && ValidID(PrefixRoot, id) && cleanAbsolute(path)
}

// modeShape checks which members a mode carries.
func modeShape(mode string, producer, directory *string, evidence *Evidence, root *string) bool {
	switch mode {
	case ModeNone:
		return producer == nil && directory == nil && evidence == nil && root == nil
	case ModeExternal:
		return producer != nil && directory != nil && cleanAbsolute(*directory) && evidence != nil && root == nil
	case ModeBundled:
		return producer != nil && directory == nil && evidence == nil && root != nil
	}
	return false
}

func decodeProvider(raw json.RawMessage) (*Provider, bool) {
	if isNull(raw) {
		return nil, true
	}
	fields, ok := object(raw, "producerId", "mode", "catalogueDirectory", "catalogueEvidence", "rootId", "stagedAt")
	if !ok {
		return nil, false
	}
	producer, producerOK := nullableID(PrefixProducer, fields["producerId"])
	mode, modeOK := names.StrictString(fields["mode"])
	directory, directoryOK := nullableString(fields["catalogueDirectory"])
	evidence, evidenceOK := nullableEvidence(fields["catalogueEvidence"])
	root, rootOK := nullableID(PrefixRoot, fields["rootId"])
	at, atOK := stamp(fields["stagedAt"])
	p := &Provider{ProducerID: producer, Mode: mode, CatalogueDirectory: directory, CatalogueEvidence: evidence, RootID: root, StagedAt: at}
	return p, producerOK && modeOK && directoryOK && evidenceOK && rootOK && atOK && modeShape(mode, producer, directory, evidence, root)
}

func decodeApplied(raw json.RawMessage) (*AppliedProvider, bool) {
	if isNull(raw) {
		return nil, true
	}
	fields, ok := object(raw, "producerId", "mode", "catalogueDirectory", "catalogueEvidence", "rootId", "workspaceRoot", "rootEvidence", "appliedAt")
	if !ok {
		return nil, false
	}
	producer, producerOK := nullableID(PrefixProducer, fields["producerId"])
	mode, modeOK := names.StrictString(fields["mode"])
	directory, directoryOK := nullableString(fields["catalogueDirectory"])
	evidence, evidenceOK := nullableEvidence(fields["catalogueEvidence"])
	root, rootOK := nullableID(PrefixRoot, fields["rootId"])
	workspace, workspaceOK := nullableString(fields["workspaceRoot"])
	rootEvidence, rootEvidenceOK := nullableEvidence(fields["rootEvidence"])
	at, atOK := stamp(fields["appliedAt"])
	a := &AppliedProvider{ProducerID: producer, Mode: mode, CatalogueDirectory: directory, CatalogueEvidence: evidence, RootID: root, WorkspaceRoot: workspace, RootEvidence: rootEvidence, AppliedAt: at}
	shaped := producerOK && modeOK && directoryOK && evidenceOK && rootOK && workspaceOK && rootEvidenceOK && atOK
	// Applied bundled carries its catalogue under the state directory and its
	// root; the other modes carry no root.
	switch mode {
	case ModeBundled:
		shaped = shaped && producer != nil && directory != nil && cleanAbsolute(*directory) && strings.HasSuffix(*directory, "/catalogue-providers/"+*producer+"/catalogue") && evidence != nil && root != nil && workspace != nil && cleanAbsolute(*workspace) && rootEvidence != nil
	default:
		shaped = shaped && modeShape(mode, producer, directory, evidence, root) && workspace == nil && rootEvidence == nil
	}
	return a, shaped
}

func decodeBinding(raw json.RawMessage) (Binding, bool) {
	fields, err := names.StrictObject(raw)
	main := false
	mainOK := true
	if value, present := fields["main"]; present {
		main, mainOK = names.StrictBool(value)
		delete(fields, "main")
	}
	ok := err == nil && mainOK && names.HasMembers(fields, "bindingId", "producerId", "recordKey", "projectId", "path", "evidence", "registeredAt", "retired")
	if !ok {
		return Binding{}, false
	}
	id, idOK := names.StrictString(fields["bindingId"])
	producer, producerOK := names.StrictString(fields["producerId"])
	key, keyOK := names.StrictString(fields["recordKey"])
	project, projectOK := nullableString(fields["projectId"])
	path, pathOK := names.StrictString(fields["path"])
	evidence, evidenceOK := DecodeEvidence(fields["evidence"])
	at, atOK := stamp(fields["registeredAt"])
	retired, retiredOK := names.StrictBool(fields["retired"])
	b := Binding{BindingID: id, ProducerID: producer, RecordKey: key, ProjectID: project, Path: path, Evidence: evidence, RegisteredAt: at, Retired: retired, Main: main}
	return b, idOK && producerOK && keyOK && projectOK && pathOK && evidenceOK && atOK && retiredOK &&
		ValidID(PrefixBinding, id) && ValidID(PrefixProducer, producer) && validRecordText(key) && (project == nil || validRecordText(*project)) && cleanAbsolute(path)
}

// validRecordText bounds a record key or project ID copied from the
// catalogue projection.
func validRecordText(text string) bool { return text != "" && len(text) <= 200 && ValidText(text, 200) }

func decodeExplicitFolder(raw json.RawMessage) (ExplicitFolder, bool) {
	fields, ok := object(raw, "rootId", "relativePath", "path", "evidence", "addedAt")
	if !ok {
		return ExplicitFolder{}, false
	}
	rootID, rootOK := names.StrictString(fields["rootId"])
	rel, relOK := names.StrictString(fields["relativePath"])
	path, pathOK := names.StrictString(fields["path"])
	evidence, evidenceOK := DecodeEvidence(fields["evidence"])
	at, atOK := stamp(fields["addedAt"])
	parts, validRel := RelativePath(rel)
	f := ExplicitFolder{RootID: rootID, RelativePath: rel, Path: path, Evidence: evidence, AddedAt: at}
	return f, rootOK && relOK && pathOK && evidenceOK && atOK && ValidID(PrefixRoot, rootID) && validRel && strings.Join(parts, "/") == rel && cleanAbsolute(path)
}

// decodeSetup reads the payload and checks the invariants across it.
func decodeSetup(raw json.RawMessage) (Setup, bool) {
	fields, err := names.StrictObject(raw)
	if err != nil {
		return Setup{}, false
	}
	explicitRaw, hasExplicit := fields["explicitFolders"]
	if hasExplicit {
		delete(fields, "explicitFolders")
	}
	if !names.HasMembers(fields, "workspace", "provider", "appliedProvider", "bindings", "progress") {
		return Setup{}, false
	}
	workspace, err := names.StrictObject(fields["workspace"])
	if err != nil {
		return Setup{}, false
	}
	rootsRaw, hasRoots := workspace["roots"]
	if hasRoots {
		delete(workspace, "roots")
	}
	if !names.HasMembers(workspace, "title", "root") {
		return Setup{}, false
	}
	title, titleOK := nullableString(workspace["title"])
	root, rootOK := decodeRoot(workspace["root"])
	var roots []Root
	if hasRoots && !isNull(rootsRaw) {
		var rawRoots []json.RawMessage
		trimmed := bytes.TrimSpace(rootsRaw)
		if len(trimmed) == 0 || trimmed[0] != '[' || json.Unmarshal(trimmed, &rawRoots) != nil || len(rawRoots) > MaxRoots {
			return Setup{}, false
		}
		if len(rawRoots) > 0 {
			roots = make([]Root, 0, len(rawRoots))
			seenRootID := map[string]bool{}
			for _, item := range rawRoots {
				r, ok := decodeRoot(item)
				if !ok || r == nil || seenRootID[r.RootID] {
					return Setup{}, false
				}
				for _, prev := range roots {
					if pathmatch.Overlaps(prev.Path, r.Path) {
						return Setup{}, false
					}
				}
				seenRootID[r.RootID] = true
				roots = append(roots, *r)
			}
			if root == nil || *root != roots[0] {
				return Setup{}, false
			}
		}
	}
	provider, providerOK := decodeProvider(fields["provider"])
	applied, appliedOK := decodeApplied(fields["appliedProvider"])
	progress, progressOK := object(fields["progress"], "lastStep")
	step, stepOK := names.StrictString(progress["lastStep"])
	var rows []json.RawMessage
	list := bytes.TrimSpace(fields["bindings"])
	if !titleOK || !rootOK || !providerOK || !appliedOK || !progressOK || !stepOK || !slices.Contains(Steps, step) ||
		(title != nil && !ValidText(*title, MaxTitleBytes)) || len(list) == 0 || list[0] != '[' || json.Unmarshal(list, &rows) != nil || len(rows) > MaxBindings {
		return Setup{}, false
	}
	setup := Setup{Workspace: Workspace{Title: title, Root: root, Roots: roots}, Provider: provider, AppliedProvider: applied, Bindings: make([]Binding, 0, len(rows)), Progress: Progress{LastStep: step}}
	if hasExplicit && !isNull(explicitRaw) {
		var rawFolders []json.RawMessage
		trimmed := bytes.TrimSpace(explicitRaw)
		if len(trimmed) == 0 || trimmed[0] != '[' || json.Unmarshal(trimmed, &rawFolders) != nil || len(rawFolders) > MaxExplicitFolders {
			return Setup{}, false
		}
		rootsByID := map[string]Root{}
		for _, rt := range setup.Workspace.AllRoots() {
			rootsByID[rt.RootID] = rt
		}
		seenPath := map[string]bool{}
		for _, item := range rawFolders {
			folder, ok := decodeExplicitFolder(item)
			if !ok || seenPath[folder.Path] {
				return Setup{}, false
			}
			rt, exists := rootsByID[folder.RootID]
			if !exists || folder.Path != strings.TrimSuffix(rt.Path, "/")+"/"+folder.RelativePath {
				return Setup{}, false
			}
			seenPath[folder.Path] = true
			setup.ExplicitFolders = append(setup.ExplicitFolders, folder)
		}
	}
	ids, pairs := map[string]bool{}, map[[2]string]bool{}
	mains := map[[2]string]bool{}
	for _, row := range rows {
		binding, ok := decodeBinding(row)
		pair := [2]string{binding.ProducerID, binding.RecordKey}
		if !ok || ids[binding.BindingID] || pairs[pair] {
			return Setup{}, false
		}
		ids[binding.BindingID], pairs[pair] = true, true
		if binding.Main {
			if binding.ProjectID == nil || mains[[2]string{binding.ProducerID, *binding.ProjectID}] {
				return Setup{}, false
			}
			mains[[2]string{binding.ProducerID, *binding.ProjectID}] = true
		}
		setup.Bindings = append(setup.Bindings, binding)
	}
	// A staged bundled provider names the registered root.
	if provider != nil && provider.Mode == ModeBundled && (root == nil || *provider.RootID != root.RootID) {
		return Setup{}, false
	}
	return setup, true
}

// document is setup.json. It exists only after the first accepted write.
type document struct {
	Version  int    `json:"version"`
	HostID   string `json:"hostId"`
	Revision uint64 `json:"revision"`
	Setup    Setup  `json:"setup"`
}

// parseDocument validates setup.json strictly. The version is read first, so
// a later format is reported as such whatever else it holds.
func parseDocument(data []byte, hostID string) (document, names.Reason) {
	members, err := names.StrictObject(data)
	if err != nil {
		return document{}, names.ReasonMalformed
	}
	version, ok := names.StrictRevision(members["version"])
	if !ok || version < 1 {
		return document{}, names.ReasonMalformed
	}
	if version > fileVersion {
		return document{}, names.ReasonNewerVersion
	}
	host, hostOK := names.StrictString(members["hostId"])
	revision, revisionOK := names.StrictRevision(members["revision"])
	if !names.HasMembers(members, "version", "hostId", "revision", "setup") || !hostOK || !revisionOK || revision == 0 {
		return document{}, names.ReasonMalformed
	}
	if host != hostID {
		return document{}, names.ReasonForeignHost
	}
	setup, shaped := decodeSetup(members["setup"])
	if !shaped {
		return document{}, names.ReasonMalformed
	}
	return document{Version: fileVersion, HostID: host, Revision: revision, Setup: setup}, ""
}

// encodeDocument writes the file content with markup characters literal.
func encodeDocument(hostID string, revision uint64, setup Setup) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	version := 1
	for _, binding := range setup.Bindings {
		if binding.Main {
			version = 2
			break
		}
	}
	if len(setup.Workspace.Roots) > 0 || len(setup.ExplicitFolders) > 0 {
		version = fileVersion
	}
	if err := encoder.Encode(document{Version: version, HostID: hostID, Revision: revision, Setup: setup}); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}
