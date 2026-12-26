//go:build unix

package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/work"
	"go.yaml.in/yaml/v3"
)

// Command servers are derived from project declarations (plan 025). The
// configured saved catalogue names record keys and canonical checkout roots;
// the PROJECT.yml at each root declares the surfaces. Nothing here scans for
// projects, writes anything or keeps a copy of a declaration on disk.
const (
	manifestName   = "PROJECT.yml"
	manifestSchema = "cag-project/2"
	// ownManifestName is the declared name of this application. Its own
	// checkouts are never offered as servers to control.
	ownManifestName = "ai-dashboard"

	maxSourceProjects   = 512
	maxManifestBytes    = 256 << 10
	maxProjectSurfaces  = 32
	maxSurfaceHealth    = 4
	maxSurfaceNever     = 64
	maxProjectEndpoints = 16
	maxCommandBytes     = 2048

	// A declared command may build before it serves.
	sourceStartSeconds = 600
	sourceStopSeconds  = 30

	sourcePhaseLabel = "Local server"
)

var (
	surfaceSlug   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	catalogueSlug = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	// surfaceHostText is what a never entry holds: a DNS name whose last
	// label starts with a letter, or a dotted IPv4 address.
	surfaceHostText = regexp.MustCompile(`^(?:(?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?\.)*[A-Za-z](?:[A-Za-z0-9-]*[A-Za-z0-9])?|(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])(?:\.(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])){3})$`)
)

// sourceSpec is what a declared surface adds to its in-memory record.
type sourceSpec struct {
	// command is the declared shell text, executed unchanged when argv is empty.
	command string
	// argv is the declared direct argument vector for command servers (no shell).
	argv []string
	// env holds validated per-server environment variables declared in .aid.yml.
	env map[string]string
	// openURL is the surface's address, offered as "Open local" once the
	// declared health addresses answer from the owned session; never
	// without declared health. It is navigation and occupancy evidence,
	// never requested.
	openURL string
	// own are the surface's address and health addresses; project every
	// declared local address of the same project. Both are only ever
	// checked for occupancy.
	own, project []Endpoint
	// ddev is set on a surface of a DDEV-backed root: its record has the
	// typed manager and never runs the command text.
	ddev *ddevSource
	// unsupported is why Start is unavailable for this declaration, and notes
	// are its fixed explanations.
	unsupported string
	notes       []string
	// boundaries are the canonical catalogue roots strictly below this root:
	// the roots of other owners an explicit Stop never reaches into.
	boundaries []string
}

// sourceResolver returns the records of every currently declared, eligible
// surface, sorted by ID. An error means that the source as a whole could not
// be established: nothing may then be started from it.
type sourceResolver interface {
	Resolve() ([]Installed, error)
}

type catalogueProject struct {
	id, recordKey, root string
	// nested are the catalogue roots strictly below root, sorted.
	nested []string
}

// catalogueIdentity is the catalogue ID a manifest at a root stands for: its
// explicit catalogue.id, or without one the catalogue's provisional identity
// of the checkout path. The declared name identifies nothing.
func catalogueIdentity(root, declared string) string {
	if declared != "" {
		return "project:" + declared
	}
	digest := sha256.Sum256([]byte(root))
	return "project:path-" + hex.EncodeToString(digest[:])[:16]
}

// describes reports whether the manifest read at a catalogue row's root is
// that row's project: the row carries the manifest's identity, and its record
// key is that identity at a checkout.
func (p catalogueProject) describes(manifest declaredManifest) bool {
	identity := catalogueIdentity(p.root, manifest.catalogueID)
	return p.id == identity && strings.HasPrefix(p.recordKey, identity+"@")
}

type declaredSurface struct {
	id, url, up string
	health      []string
}

// declaredManifest is what this package reads of one manifest.
type declaredManifest struct {
	name string
	// catalogueID is the declared catalogue.id, "" without a catalogue block.
	catalogueID string
	surfaces    []declaredSurface
	usable      bool
}

// catalogueSource resolves declarations through the saved catalogue
// projection. The projection is read by the Work reader, with its ownership,
// link and size rules. Every manifest is read in full at every resolution:
// a declaration is current only as far as its content was just read.
type catalogueSource struct {
	view    func() (status string, directory []byte)
	context func() (string, bool)
	close   func()
	// ddev starts one evidence pass and reports whether a root is backed by
	// DDEV. known is false when that cannot be decided.
	ddev func() func(root string) (backed, known bool)
	// exclude lists canonical paths inside this application.
	exclude  []string
	ddevPass func() *adapters.DDEVSourcePass
	// facts reads the DDEV source facts of a root. Without it a DDEV-backed
	// root offers nothing.
	facts func(root string) adapters.DDEVSourceFacts
	// nestedFacts reads the DDEV source facts of a nested project directory
	// relative to the directory proven to have the given identity, and
	// directories proves that directory. Without either a nested declaration
	// offers nothing to start or stop.
	nestedFacts func(root string, directory fileIdentity) adapters.DDEVSourceFacts
	directories platform.DirectoryReader
	// path is the captured search path the manager is resolved in and its
	// children get.
	path      string
	hasher    *fileHasher
	providers []SurfaceProvider
	// declaredOnly turns automatic DDEV controls off: only project files
	// declare servers.
	declaredOnly bool

	mu        sync.Mutex
	directory []byte
	projects  []catalogueProject
	// roots is the root of every valid project row, also one that two rows
	// claim: each is an ownership boundary below another root.
	roots     []string
	failure   error
	manifests map[string]cachedManifest
	// manifestBuffer is a bounded scratch read buffer, never retained as a cache key.
	manifestBuffer []byte
}

func catalogueReader(service *work.Service, ddev func() func(string) (bool, bool), exclude []string) *catalogueSource {
	return &catalogueSource{view: func() (string, []byte) {
		envelope := service.View()
		if envelope.SourceContext == nil {
			return "unsafe", nil
		}
		return envelope.Status, envelope.Directory
	}, context: service.SourceContext, close: service.Close, ddev: ddev, exclude: exclude, path: defaultPath, hasher: newFileHasher(), directories: systemDirectories}
}

// UseCatalogue makes the saved catalogue below directory the source of
// command servers. The directory is explicit local configuration; nothing is
// discovered. An external producer decides which folders it lists, so a listed
// folder grants no control: a project declares its servers, DDEV included. The
// bundled catalogue of Work setup has one fixed place in the state directory,
// where setup refuses an external one.
func (c *Config) UseCatalogue(directory string) error {
	if !cleanAbsolute(directory) || directory == "/" {
		return errors.New("control-catalogue-invalid: need a clean absolute directory path")
	}
	bundled, err := catalogueprovider.CatalogueDirectory(c.StateDir, filepath.Base(filepath.Dir(directory)))
	c.Source = c.sourceForReader(work.New(work.Config{Directory: directory}), err != nil || directory != bundled)
	return nil
}

func (c *Config) sourceForReader(reader *work.Service, declaredOnly bool) *catalogueSource {
	exclude := []string{}
	if executable, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(executable); err == nil {
			exclude = append(exclude, resolved)
		}
	}
	source := catalogueReader(reader, nil, exclude)
	source.declaredOnly = declaredOnly
	if c.extension != nil {
		source.providers = DefaultSurfaceProviders(source, *c.extension)
	}
	home := c.Home
	source.ddevPass = func() *adapters.DDEVSourcePass { return adapters.NewDDEVSourcePass(home) }
	if c.Path != "" {
		source.path = c.Path
	}
	return source
}

// catalogueProjects reads the project rows of a validated projection. A
// record key or a root that two rows claim identifies nothing. The roots
// are those of every valid project row once, sorted, also one that two rows
// claim.
func catalogueProjects(data []byte) ([]catalogueProject, []string, error) {
	var projection struct {
		Projects []struct {
			ID         any `json:"id"`
			RecordKey  any `json:"record_key"`
			Kind       any `json:"kind"`
			Repository any `json:"repository"`
		} `json:"projects"`
	}
	if json.Unmarshal(data, &projection) != nil {
		return nil, nil, errors.New("source-catalogue-invalid")
	}
	keys, roots := map[string]int{}, map[string]int{}
	candidates := []catalogueProject{}
	for _, row := range projection.Projects {
		if kind, _ := row.Kind.(string); kind != "project" {
			continue
		}
		id, _ := row.ID.(string)
		key, _ := row.RecordKey.(string)
		root, _ := row.Repository.(string)
		keys[key]++
		roots[root]++
		if plainText(id, 200) && plainText(key, 200) && cleanAbsolute(root) && root != "/" {
			candidates = append(candidates, catalogueProject{id: id, recordKey: key, root: root})
		}
	}
	if len(candidates) > maxSourceProjects {
		return nil, nil, errors.New("source-catalogue-limit")
	}
	out := []catalogueProject{}
	for _, candidate := range candidates {
		if keys[candidate.recordKey] == 1 && roots[candidate.root] == 1 {
			out = append(out, candidate)
		}
	}
	all, seen := []string{}, map[string]bool{}
	for _, candidate := range candidates {
		if !seen[candidate.root] {
			seen[candidate.root] = true
			all = append(all, candidate.root)
		}
	}
	sort.Strings(all)
	return out, all, nil
}

// readManifestBytes opens the manifest directly below a root: a bounded regular
// file of this user that is not a symbolic link and that others cannot
// write. The open cannot block.
func readManifestBytes(root string, scratch []byte) ([]byte, error) {
	fd, err := syscall.Open(filepath.Join(root, manifestName), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, errMissing
		}
		return nil, errUnsafe
	}
	file := os.NewFile(uintptr(fd), manifestName)
	defer file.Close()
	return readCommandManifest(file, maxManifestBytes, scratch)
}

type cachedManifest struct {
	data   []byte
	parsed declaredManifest
}

// The caller holds c.mu. Even a cache hit requires a fresh bounded, safe read.
// Only usable parses are retained, at most one bounded byte slice per root.
func (c *catalogueSource) readManifest(root string) (declaredManifest, error) {
	data, err := readManifestBytes(root, c.manifestBuffer)
	if err == nil {
		c.manifestBuffer = data[:0]
	}
	if err != nil {
		delete(c.manifests, root)
		return declaredManifest{}, err
	}
	if cached, ok := c.manifests[root]; ok && bytes.Equal(data, cached.data) {
		return cached.parsed, nil
	}
	delete(c.manifests, root)
	parsed := parseManifest(data)
	if parsed.usable {
		if c.manifests == nil {
			c.manifests = map[string]cachedManifest{}
		}
		c.manifests[root] = cachedManifest{data: bytes.Clone(data), parsed: parsed}
	}
	return parsed, nil
}

func yamlText(node *yaml.Node) (string, bool) {
	if node == nil || node.Kind != yaml.ScalarNode || node.ShortTag() != "!!str" {
		return "", false
	}
	return node.Value, true
}

// yamlMap reads a mapping with plain text keys. A repeated key, an alias or
// a merge key makes it unusable.
func yamlMap(node *yaml.Node) (map[string]*yaml.Node, bool) {
	if node == nil || node.Kind != yaml.MappingNode || len(node.Content)%2 != 0 {
		return nil, false
	}
	out := map[string]*yaml.Node{}
	for i := 0; i < len(node.Content); i += 2 {
		key, ok := yamlText(node.Content[i])
		if _, repeated := out[key]; !ok || repeated {
			return nil, false
		}
		out[key] = node.Content[i+1]
	}
	return out, true
}

// parseManifest reads the declared name, the catalogue ID and the surfaces of
// a cag-project/2 manifest. It reads the members this package uses and holds
// each to its type; a catalogue or surfaces block that breaks its shape, or a
// surface address on a host its own never list forbids, makes the whole
// manifest unusable, so that no half-read declaration is ever executed.
func parseManifest(data []byte) declaredManifest {
	var document yaml.Node
	if !utf8.Valid(data) || yaml.Unmarshal(data, &document) != nil || document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
		return declaredManifest{}
	}
	top, ok := yamlMap(document.Content[0])
	if !ok {
		return declaredManifest{}
	}
	if schema, ok := yamlText(top["schema"]); !ok || schema != manifestSchema {
		return declaredManifest{}
	}
	manifest := declaredManifest{}
	if manifest.name, ok = yamlText(top["name"]); !ok {
		return declaredManifest{}
	}
	// A catalogue block always carries its explicit ID.
	if node := top["catalogue"]; node != nil {
		descriptor, ok := yamlMap(node)
		if !ok {
			return declaredManifest{}
		}
		if manifest.catalogueID, ok = yamlText(descriptor["id"]); !ok || len(manifest.catalogueID) > 80 || !catalogueSlug.MatchString(manifest.catalogueID) {
			return declaredManifest{}
		}
	}
	manifest.usable = true
	list := top["surfaces"]
	if list == nil {
		return manifest
	}
	if list.Kind != yaml.SequenceNode || len(list.Content) > maxProjectSurfaces {
		return declaredManifest{}
	}
	seen := map[string]bool{}
	for _, item := range list.Content {
		members, ok := yamlMap(item)
		if !ok {
			return declaredManifest{}
		}
		surface := declaredSurface{}
		var idOK, urlOK bool
		surface.id, idOK = yamlText(members["id"])
		surface.url, urlOK = yamlText(members["url"])
		if !idOK || !urlOK || len(surface.id) > 64 || !surfaceSlug.MatchString(surface.id) || seen[surface.id] {
			return declaredManifest{}
		}
		seen[surface.id] = true
		if node := members["up"]; node != nil {
			if surface.up, ok = yamlText(node); !ok || strings.TrimSpace(surface.up) == "" {
				return declaredManifest{}
			}
		}
		// An absent health stays absent: the standard's verification
		// default "/" grants AID no polling authority, and an empty list is
		// refused rather than read as vacuously ready.
		switch node := members["health"]; {
		case node == nil:
		case node.Kind == yaml.SequenceNode:
			for _, entry := range node.Content {
				text, ok := yamlText(entry)
				if !ok {
					return declaredManifest{}
				}
				surface.health = append(surface.health, text)
			}
			if len(surface.health) == 0 {
				return declaredManifest{}
			}
		default:
			text, ok := yamlText(node)
			if !ok {
				return declaredManifest{}
			}
			surface.health = []string{text}
		}
		if node := members["never"]; node != nil && !neverAllows(node, surface) {
			return declaredManifest{}
		}
		manifest.surfaces = append(manifest.surfaces, surface)
	}
	return manifest
}

// neverAllows holds a surface's never list to its shape, host names or IPv4
// addresses, and reports whether every address of the surface is off the
// hosts it forbids. An entry forbids its host and every host below it. A
// health path is on the address's own host.
func neverAllows(node *yaml.Node, surface declaredSurface) bool {
	if node.Kind != yaml.SequenceNode || len(node.Content) > maxSurfaceNever {
		return false
	}
	forbidden := []string{}
	for _, entry := range node.Content {
		host, ok := yamlText(entry)
		if !ok || len(host) > 253 || !surfaceHostText.MatchString(host) {
			return false
		}
		forbidden = append(forbidden, strings.ToLower(host))
	}
	if len(forbidden) == 0 {
		return true
	}
	for _, address := range append([]string{surface.url}, surface.health...) {
		if strings.HasPrefix(address, "/") {
			continue
		}
		host := surfaceHost(address)
		if host == "" {
			return false
		}
		for _, entry := range forbidden {
			if host == entry || strings.HasSuffix(host, "."+entry) {
				return false
			}
		}
	}
	return true
}

// surfaceHost is an address's host in the spelling never is compared in: a
// name in lowercase, and an IPv4-mapped IPv6 address as the IPv4 address it
// reaches. "" means that the address names no host.
func surfaceHost(address string) string {
	target, err := url.Parse(address)
	if err != nil {
		return ""
	}
	host := strings.ToLower(target.Hostname())
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

// localAddress accepts an http or https address in its one spelling whose
// host is a literal loopback address or exactly "localhost".
func localAddress(raw string) bool {
	target, _, err := Endpoint{URL: raw}.target()
	if err != nil {
		return false
	}
	if target.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(target.Hostname())
	return ip != nil && ip.IsLoopback()
}

// surfaceAddresses returns the surface's address and its health addresses
// when all of them are local. A health entry is a path on the address's
// origin or an absolute address.
func surfaceAddresses(surface declaredSurface) (health []string, ok bool) {
	if !localAddress(surface.url) || len(surface.health) > maxSurfaceHealth {
		return nil, false
	}
	base, _, _ := Endpoint{URL: surface.url}.target()
	for _, entry := range surface.health {
		address := entry
		if strings.HasPrefix(entry, "/") {
			if strings.HasPrefix(entry, "//") {
				return nil, false
			}
			address = base.Scheme + "://" + base.Host + entry
		}
		if !localAddress(address) {
			return nil, false
		}
		health = append(health, address)
	}
	return health, true
}

func commandText(value string) bool {
	return value != "" && len(value) <= maxCommandBytes && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

// noteNoHealth explains a command surface without a declared health check.
const noteNoHealth = "No health check declared: readiness stays unchecked"

// projectRecords builds the records of one project's eligible surfaces. Every
// declared local address of the project is collected for the admission
// check, also of a surface that cannot be started here.
func projectRecords(project catalogueProject, manifest declaredManifest) []Installed {
	surfaces := manifest.surfaces
	all := []Endpoint{}
	add := func(list []Endpoint, address string) []Endpoint {
		for _, known := range list {
			if known.URL == address {
				return list
			}
		}
		return append(list, Endpoint{ID: "address", URL: address, Phase: PhaseCommand})
	}
	type eligible struct {
		surface declaredSurface
		health  []string
	}
	candidates := []eligible{}
	for _, surface := range surfaces {
		health, local := surfaceAddresses(surface)
		if local {
			for _, address := range append([]string{surface.url}, health...) {
				all = add(all, address)
			}
			// Text that names DDEV never reaches a shell: it is the
			// typed manager's declaration or nothing.
			if surface.up != "" && commandText(surface.up) && !ddevIntent(surface.up) {
				candidates = append(candidates, eligible{surface, health})
			}
			continue
		}
		// A surface that is not wholly local is not started here, but its
		// local addresses still belong to the project.
		for _, address := range append([]string{surface.url}, surface.health...) {
			if strings.HasPrefix(address, "/") {
				continue
			}
			if localAddress(address) {
				all = add(all, address)
			}
		}
	}
	if len(all) > maxProjectEndpoints {
		return nil
	}
	addresses := []string{}
	for _, endpoint := range all {
		addresses = append(addresses, endpoint.URL)
	}
	sort.Strings(addresses)
	out := []Installed{}
	for _, candidate := range candidates {
		surface := candidate.surface
		spec := &sourceSpec{command: surface.up, openURL: surface.url, project: all}
		readiness := []Endpoint{}
		for _, address := range candidate.health {
			readiness = add(readiness, address)
		}
		spec.own = add(append([]Endpoint{}, readiness...), surface.url)
		if len(readiness) == 0 {
			// Without declared health an owned run's readiness stays
			// unchecked; say so instead of letting the start time out.
			spec.notes = []string{noteNoHealth}
		}
		spec.boundaries = append([]string{}, project.nested...)
		binding, _ := json.Marshal(struct {
			RecordKey, Project, Root, Name, Catalogue, Surface, Up, URL string
			Health, Addresses, Boundaries                               []string
		}{project.recordKey, project.id, project.root, manifest.name, manifest.catalogueID, surface.id, surface.up, surface.url, candidate.health, addresses, spec.boundaries})
		digest := sha256.Sum256(binding)
		out = append(out, Installed{
			ID: EnrollmentID(project.recordKey, surface.id),
			Enrollment: Enrollment{Schema: EnrollmentSchema, RecordKey: project.recordKey, SurfaceID: surface.id, Label: surface.id, Manager: ManagerCommand,
				Root: project.root, Cwd: project.root, Readiness: readiness, StartSeconds: sourceStartSeconds, StopSeconds: sourceStopSeconds},
			Snapshot: hex.EncodeToString(digest[:]), source: spec,
		})
	}
	return out
}

func canonicalDirectory(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	info, statErr := os.Stat(path)
	return err == nil && resolved == path && statErr == nil && info.IsDir()
}

// SourceContext proves the same held Work reader used to resolve declarations.
func (c *catalogueSource) SourceContext() (string, bool) {
	if c.context == nil {
		return "", false
	}
	return c.context()
}
func (c *catalogueSource) Close() {
	if c.close != nil {
		c.close()
	}
}

// Resolve reads the catalogue and each current manifest. An unproved read or
// a source exceeding the bounds fails the whole resolution. A project that
// cannot be established exactly is left out.
func (c *catalogueSource) Resolve() ([]Installed, error) {
	return c.ResolveContext(context.Background())
}

func (c *catalogueSource) ResolveContext(ctx context.Context) ([]Installed, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.context != nil {
		if _, ok := c.SourceContext(); !ok {
			clear(c.manifests)
			return nil, errors.New("source-catalogue-unproved")
		}
	}
	status, directory := c.view()
	if status != "ok" {
		clear(c.manifests)
		return nil, errors.New("source-catalogue-" + status)
	}
	c.load(directory)
	if c.failure != nil {
		return nil, c.failure
	}
	var evidence func(string) (bool, bool)
	facts, nestedFacts := c.facts, c.nestedFacts
	if c.ddevPass != nil {
		pass := c.ddevPass()
		evidence = func(root string) (bool, bool) {
			switch _, err := os.Lstat(filepath.Join(root, ".ddev")); {
			case err == nil:
				return true, true
			case !errors.Is(err, os.ErrNotExist):
				return false, false
			default:
				return pass.RegistryBacks(root)
			}
		}
		facts = pass.Read
		nestedFacts = func(root string, directory fileIdentity) adapters.DDEVSourceFacts {
			return pass.ReadContained(root, directory.Device, directory.Inode)
		}
	} else {
		evidence = c.ddev()
	}
	// The manager is resolved once per pass, and only when needed.
	var found ddevManager
	resolved, verified := false, false
	manager := func() (ddevManager, bool) {
		if !resolved {
			resolved = true
			found, verified = c.manager()
		}
		return found, verified
	}
	providers := c.providers
	if len(providers) == 0 {
		providers = DefaultSurfaceProviders(c)
	}
	surfaceEnv := &SurfaceContext{
		Path:        c.path,
		AllRoots:    c.roots,
		Directories: c.directories,
		evidence:    evidence,
		facts:       facts,
		nestedFacts: nestedFacts,
		manager:     manager,
	}
	out := []Installed{}
	servers := 0
	for _, project := range c.projects {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !canonicalDirectory(project.root) || c.own(project.root) {
			continue
		}
		root := ProjectRoot{
			ID:          project.id,
			RecordKey:   project.recordKey,
			Root:        project.root,
			NestedRoots: nestedRoots(project.root, c.roots),
		}
		for _, provider := range providers {
			records, handled, err := provider.Surfaces(ctx, root, surfaceEnv)
			if err != nil {
				return nil, err
			}
			if handled {
				out = append(out, records...)
				for _, record := range records {
					if record.problem == "" {
						servers++
					}
				}
				break
			}
		}
	}
	if servers > MaxEnrollments {
		return nil, errors.New("source-surface-limit")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if c.context != nil {
		if _, ok := c.SourceContext(); !ok {
			return nil, errors.New("source-catalogue-unproved")
		}
	}
	return out, nil
}

// load parses a projection that differs from the one read before. The
// caller holds c.mu.
func (c *catalogueSource) load(directory []byte) {
	if c.directory == nil || !bytes.Equal(directory, c.directory) {
		c.directory = directory
		c.projects, c.roots, c.failure = catalogueProjects(directory)
		current := map[string]bool{}
		if c.failure == nil {
			for _, project := range c.projects {
				current[project.root] = true
			}
		}
		for root := range c.manifests {
			if !current[root] {
				delete(c.manifests, root)
			}
		}
	}
}

// catalogueBoundaries reads the current catalogue and returns its roots
// strictly below root. It reads the projection only, no manifest and no
// directory; known is false when the catalogue cannot be read.
func (c *catalogueSource) catalogueBoundaries(root string) (roots []string, known bool) {
	return c.boundariesFor(root, false)
}

func (c *catalogueSource) boundariesFor(root string, requireProject bool) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	status, directory := c.view()
	if status != "ok" {
		return nil, false
	}
	c.load(directory)
	if c.failure != nil || requireProject && !slices.Contains(c.roots, root) {
		return nil, false
	}
	if c.context != nil {
		if _, ok := c.SourceContext(); !ok {
			return nil, false
		}
	}
	return nestedRoots(root, c.roots), true
}

// own reports a root that holds this application.
func (c *catalogueSource) own(root string) bool {
	for _, path := range c.exclude {
		if within(root, path) {
			return true
		}
	}
	return false
}
