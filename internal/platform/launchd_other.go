//go:build !darwin || !cgo

package platform

import (
	"context"
	"github.com/jochenrieger/aid/internal/model"
)

type unsupportedDefinitionInspector struct{}

func NewDefinitionInspector() DefinitionInspector { return unsupportedDefinitionInspector{} }
func (unsupportedDefinitionInspector) InspectDefinitions(context.Context) DefinitionInspection {
	return DefinitionInspection{Availability: model.Unsupported, Entries: []RawDefinitionEntry{}, Issues: []string{"definition-platform-unsupported"}}
}
