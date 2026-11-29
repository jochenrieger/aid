//go:build !unix

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "aid-control is not supported on this system.")
	os.Exit(1)
}
