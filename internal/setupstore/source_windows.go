//go:build windows

package setupstore

import (
	"context"
	"time"
)

// The pinned owner parser has Unix filesystem dependencies. Retain the public
// source shapes on Windows, without importing that owner or substituting a
// parser. No plan can be issued and no filesystem/dependency method is called.
type sourcePlan struct {
	expires time.Time
	bytes   int
}

func (s *Store) previewSource(context.Context, SourceRequest) (SourcePreview, error) {
	return SourcePreview{}, ErrSourceUnavailable
}

func (s *Store) applySource(context.Context, string) (SourceApply, error) {
	return SourceApply{Results: []SourceResult{}, Refreshed: false}, ErrSourceUnavailable
}
