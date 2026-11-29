// Command agent-artifacts inventories metadata and saves explicit private review
// records. Its report is embedded; neither Python nor adjacent files are needed.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/jochenrieger/aid/internal/artifactscan"
)

func main() { os.Exit(run()) }
func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return artifactscan.Run(ctx, os.Args[1:], os.Stdout, os.Stderr, artifactscan.Options{})
}
