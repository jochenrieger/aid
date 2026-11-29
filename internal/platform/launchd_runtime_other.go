//go:build !darwin || !cgo

package platform

import (
	"context"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

type unsupportedLaunchdRuntimeInspector struct{}

func NewSystemLaunchdRuntimeInspector(collect.CommandRunner) LaunchdRuntimeInspector {
	return unsupportedLaunchdRuntimeInspector{}
}
func (unsupportedLaunchdRuntimeInspector) VerifiedUID(context.Context) LaunchdUID {
	return LaunchdUID{Availability: model.Unsupported, Code: "launchd-runtime-platform-unsupported"}
}
func (unsupportedLaunchdRuntimeInspector) Read(context.Context, LaunchdRead, int64) LaunchdRuntimeInspection {
	return LaunchdRuntimeInspection{Availability: model.Unsupported, Code: "launchd-runtime-platform-unsupported"}
}
