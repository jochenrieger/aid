package adapters

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/jochenrieger/aid/internal/platform"
)

// This file reads the DDEV source facts of a nested project (plan 027): a
// child directory of a catalogue project whose declaration starts DDEV
// there. The caller has proven the child directory's identity; every
// project file is then read relative to a directory opened at exactly that
// identity, through the native no-follow directory handles. Every open
// itself refuses a symbolic link and never blocks: a link at .ddev, a
// command directory or a source file, also one put in place between two
// reads or naming the same file, or a FIFO or another kind of file where a
// directory or a regular file was expected, makes the facts undecided. The
// parser, the bounds and the digest are those of a direct root, and the
// global configuration and the registry are read under their existing
// contract. A build without the native handles decides nothing.

// containedDirectories is the native reader of contained reads; nil where
// this build has none.
var containedDirectories, _ = platform.SystemDirectoryReader()

// ReadContainedDDEVSource reads the source facts of the project at root, a
// directory the caller proved to have exactly this device and inode.
// Without that directory, or with any link or replaced entry among the
// project's source files, nothing is decided.
func ReadContainedDDEVSource(home, root string, device int64, inode uint64) DDEVSourceFacts {
	return NewDDEVSourcePass(home).ReadContained(root, device, inode)
}

func (p *DDEVSourcePass) ReadContained(root string, device int64, inode uint64) DDEVSourceFacts {
	return p.readContained(containedDirectories, root, device, inode)
}

func readContainedDDEVSource(reader platform.DirectoryReader, home, root string, device int64, inode uint64) DDEVSourceFacts {
	return NewDDEVSourcePass(home).readContained(reader, root, device, inode)
}

func (p *DDEVSourcePass) readContained(reader platform.DirectoryReader, root string, device int64, inode uint64) DDEVSourceFacts {
	undecided := DDEVSourceFacts{TLD: "ddev.site", HTTPPort: "80", HTTPSPort: "443", AdditionalHostnames: []string{}}
	if reader == nil || !projectRoot(root) || filepath.Clean(root) != root || inode == 0 {
		return undecided
	}
	opened, outcome := reader.OpenRoot(context.Background(), root)
	if outcome != platform.Found || opened == nil {
		return undecided
	}
	defer opened.Close()
	project, ok := opened.(platform.SourceDirectory)
	if !ok {
		return undecided
	}
	if entry, outcome := project.Stat(); outcome != platform.Found || !entry.Directory || entry.Device != device || entry.Inode != inode {
		return undecided
	}
	files := &containedSource{project: project}
	defer files.close()
	facts := p.read(root, files)
	if files.refused || !files.current() {
		return undecided
	}
	return facts
}

// containedSource reads below one open project directory. refused records
// a link, a replaced entry, another kind of file where a directory or a
// regular file was expected, or a failed open.
type containedSource struct {
	project platform.SourceDirectory
	ddev    platform.SourceDirectory
	opened  []platform.Directory
	refused bool
}

func (c *containedSource) close() {
	for _, directory := range c.opened {
		directory.Close()
	}
}

// directory opens the directory below the project named by the components,
// each relative to the one before and never through a link.
func (c *containedSource) directory(names []string) (platform.SourceDirectory, string) {
	current := c.project
	start := 0
	if len(names) > 0 && names[0] == ".ddev" && c.ddev != nil {
		current, start = c.ddev, 1
	}
	for i := start; i < len(names); i++ {
		name := names[i]
		next, outcome := current.OpenChild(name)
		if outcome == platform.Gone {
			return nil, "missing"
		}
		if outcome != platform.Found || next == nil {
			c.refused = true
			return nil, "invalid"
		}
		c.opened = append(c.opened, next)
		source, ok := next.(platform.SourceDirectory)
		if !ok {
			c.refused = true
			return nil, "invalid"
		}
		if i == 0 && name == ".ddev" {
			c.ddev = source
		}
		current = source
	}
	return current, ""
}

// current brackets the cached handle with a fresh no-follow lookup.
func (c *containedSource) current() bool {
	if c.ddev == nil {
		return true
	}
	opened, outcome := c.project.OpenChild(".ddev")
	if outcome != platform.Found || opened == nil {
		return false
	}
	defer opened.Close()
	before, a := c.ddev.Stat()
	after, b := opened.Stat()
	return a == platform.Found && b == platform.Found && before.Device == after.Device && before.Inode == after.Inode
}

func (c *containedSource) read(name string) ([]byte, string) {
	parts := strings.Split(name, "/")
	if len(parts) < 2 || parts[0] != ".ddev" {
		return nil, "invalid"
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, "invalid"
		}
	}
	directory, problem := c.directory(parts[:len(parts)-1])
	if problem != "" {
		return nil, problem
	}
	data, outcome := directory.ReadFile(parts[len(parts)-1], MaxConfigBytes)
	switch outcome {
	case platform.Found:
		return data, ""
	case platform.Gone:
		return nil, "missing"
	case platform.Denied:
		return nil, "denied"
	case platform.Limited:
		return nil, "limit"
	}
	c.refused = true
	return nil, "invalid"
}

// list reads the names in .ddev, within the existing entry bound.
func (c *containedSource) list() ([]string, bool) {
	directory, problem := c.directory([]string{".ddev"})
	if problem != "" {
		return nil, false
	}
	names, outcome := directory.Names(maxConfigEntries)
	return names, outcome == platform.Found
}

func (c *containedSource) matching(pattern string, limit int) ([]string, bool) {
	names, ok := c.list()
	return sourceNames(names, ok, pattern, limit)
}

func (c *containedSource) overrides() ([]string, bool) {
	return c.matching("config.*.y*ml", MaxOverrideFiles)
}

func (c *containedSource) overlays() ([]string, bool) {
	return c.matching("docker-compose.*.y*ml", MaxComposeOverlays)
}

func (c *containedSource) webCommands() ([]string, bool) {
	directory, problem := c.directory([]string{".ddev", "commands", "web"})
	if problem == "missing" {
		return nil, true
	}
	if problem != "" {
		return nil, false
	}
	names, outcome := directory.Names(maxConfigEntries)
	if outcome != platform.Found {
		return nil, false
	}
	return filterWebCommandNames(names)
}

func (c *containedSource) readWebCommand(name string) ([]byte, string) {
	if !webCommandNamePattern.MatchString(name) {
		return nil, "invalid"
	}
	directory, problem := c.directory([]string{".ddev", "commands", "web"})
	if problem != "" {
		return nil, problem
	}
	return readExecutableWebCommandFromDir(directory, name)
}
