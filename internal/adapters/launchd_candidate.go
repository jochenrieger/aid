package adapters

import (
	"context"
	"github.com/jochenrieger/aid/internal/model"
	"strings"
	"unicode/utf8"
)

// LaunchdCandidate is an unwired classification of a verified file's bytes.
// Presence and basename evidence are supplied separately by the file inspector.
type LaunchdCandidate struct {
	ParseStatus string
	Declaration model.LaunchdDeclaration
}

func DecodeLaunchdCandidate(ctx context.Context, data []byte) LaunchdCandidate {
	candidate, _ := decodeLaunchdCandidateWithTargets(ctx, data)
	return candidate
}

func decodeLaunchdCandidateWithTargets(ctx context.Context, data []byte) (LaunchdCandidate, launchdTargets) {
	value, issue := decodeLaunchdRoot(ctx, data)
	if issue != "" {
		return LaunchdCandidate{ParseStatus: "unparsed", Declaration: model.LaunchdDeclaration{Issues: []string{issue}}}, launchdTargets{}
	}
	if len(value.dict) == 0 {
		return LaunchdCandidate{ParseStatus: "empty-dictionary", Declaration: model.LaunchdDeclaration{Issues: []string{}}}, launchdTargets{}
	}
	return LaunchdCandidate{ParseStatus: "parsed", Declaration: projectLaunchd(value)}, extractLaunchdTargets(value)
}

// LaunchdFileName returns exact bounded evidence, never a truncated path.
func LaunchdFileName(name string) (*string, bool) {
	if name == "" || len(name) > 255 || !utf8.ValidString(name) || strings.ContainsAny(name, "/\\\x00") || !strings.HasSuffix(name, ".plist") {
		return nil, false
	}
	return model.Pointer(name), true
}
