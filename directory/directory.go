// Package directory builds Work projections in external catalogue producers.
package directory

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jochenrieger/aid/internal/work"
)

const Schema = work.DirectorySchema

// Provider reads the producer's project standard and returns Work entries and
// the observation time of that metadata. A nil slice denotes an empty catalogue.
type Provider func(context.Context) (projects []map[string]any, observed time.Time, err error)

// Collect calls the supplied provider once and returns a validated directory.json.
// The producer controls scheduling and atomic publication.
func Collect(ctx context.Context, provider Provider) ([]byte, error) {
	if provider == nil {
		return nil, errors.New("directory: missing provider")
	}
	projects, observed, err := provider(ctx)
	if err != nil {
		return nil, err
	}
	if observed.IsZero() {
		return nil, errors.New("directory: missing observation time")
	}
	if projects == nil {
		projects = []map[string]any{}
	}
	data, err := json.Marshal(map[string]any{
		"schema": Schema, "generated_at": time.Now().UTC(), "metadata_at": observed.UTC(), "projects": projects,
	})
	if err != nil {
		return nil, err
	}
	if !work.ValidDirectory(data) {
		return nil, errors.New("directory: projection exceeds Work limits or contains invalid entries")
	}
	return data, nil
}
