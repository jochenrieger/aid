//go:build unix

package main

import (
	"os"

	"github.com/jochenrieger/aid/supervisor"
)

func main() { os.Exit(supervisor.Run(os.Args[1:], os.Stdout, os.Stderr, nil)) }
