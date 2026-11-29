package catalogue

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
)

var revisionRE = regexp.MustCompile(`\A[0-9a-f]{40,64}\z`)
var headRefRE = regexp.MustCompile(`\Arefs/[A-Za-z0-9_./-]+\z`)

func (e *Engine) identity(ctx context.Context, root string) Object {
	marker := filepath.Join(root, ".git")
	if !e.exists(marker) {
		return Object{"git": false, "canonical_path": root, "common_dir": nil, "branch": nil, "revision": nil}
	}
	gitdir := marker
	var attempt func() (Object, error)
	attempt = func() (Object, error) {
		if e.isFile(marker) {
			b, err := e.read(ctx, marker, 4096)
			if err != nil {
				return nil, err
			}
			s := trim(string(b))
			if !strings.HasPrefix(s, "gitdir: ") {
				return nil, errIdentity
			}
			gitdir, err = e.resolve(ctx, joinPath(root, s[8:]))
			if err != nil {
				return nil, err
			}
		}
		common := gitdir
		if e.isFile(filepath.Join(gitdir, "commondir")) {
			b, err := e.read(ctx, filepath.Join(gitdir, "commondir"), 4096)
			if err != nil {
				return nil, err
			}
			common, err = e.resolve(ctx, joinPath(gitdir, trim(string(b))))
			if err != nil {
				return nil, err
			}
		}
		common, err := e.resolve(ctx, common)
		if err != nil {
			return nil, err
		}
		canonical := root
		if filepath.Base(common) == ".git" {
			canonical = filepath.Dir(common)
		}
		b, err := e.read(ctx, filepath.Join(gitdir, "HEAD"), 4096)
		if err != nil {
			return nil, err
		}
		head := trim(string(b))
		var branch, revision any
		if strings.HasPrefix(head, "ref: ") {
			ref := head[5:]
			if !headRefRE.MatchString(ref) || strings.Contains("/"+ref+"/", "/../") {
				return nil, errIdentity
			}
			branch = strings.TrimPrefix(ref, "refs/heads/")
			for _, base := range []string{gitdir, common} {
				target := filepath.Join(base, ref)
				resolved, _ := e.resolve(ctx, target)
				rb, _ := e.resolve(ctx, base)
				if e.isFile(target) && within(rb, resolved) {
					b, err = e.read(ctx, target, 128)
					if err != nil {
						return nil, err
					}
					revision = trim(string(b))
					break
				}
			}
			if revision == nil && e.isFile(filepath.Join(common, "packed-refs")) {
				b, err = e.read(ctx, filepath.Join(common, "packed-refs"), 1024*1024)
				if err != nil {
					return nil, err
				}
				for _, line := range pythonSplitlines(string(b)) {
					if strings.HasSuffix(line, " "+ref) {
						revision = strings.Split(line, " ")[0]
						break
					}
				}
			}
		} else if revisionRE.MatchString(head) {
			revision = head
		} else {
			return nil, errIdentity
		}
		if revision != nil && !revisionRE.MatchString(str(revision)) {
			return nil, errIdentity
		}
		return Object{"git": true, "canonical_path": canonical, "common_dir": common, "branch": branch, "revision": revision, "errors": []any{}}, nil
	}
	id, err := attempt()
	if err == nil {
		return id
	}
	gd, _ := e.resolve(ctx, gitdir)
	return Object{"git": true, "canonical_path": root, "common_dir": gd, "branch": nil, "revision": nil, "errors": short([]string{err.Error()})}
}
