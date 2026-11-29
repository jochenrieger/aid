// This synthetic compile fixture uses only the production-facing worker API.
// Its empty registration cannot collect on any platform. On Windows the API
// reports unavailable before inspecting registration or using dependencies.
package main

import (
	"context"
	"errors"

	"github.com/jochenrieger/aid/internal/catalogueworker"
)

func main() {
	ctx := context.Background()
	worker, err := catalogueworker.Open(ctx, catalogueworker.Config{}, catalogueworker.Dependencies{})
	if errors.Is(err, catalogueworker.ErrUnsupported) {
		return
	}
	if err != nil {
		return
	}
	defer worker.Close()
	_ = worker.LastError()
	_ = worker.Refresh()
	_ = worker.Run(ctx)
}
