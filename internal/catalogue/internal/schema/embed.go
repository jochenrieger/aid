// Package schema embeds AID's open-source optional metadata schemas.
package schema

import (
	"embed"
	"fmt"
)

//go:embed *.json
var files embed.FS

var names = map[string]string{
	"project": "project.schema.json",
	"fleet":   "fleet.schema.json",
	"tools":   "tools.schema.json",
}

// Read returns an independent copy; callers cannot alter the embedded source.
func Read(name string) ([]byte, error) {
	file, ok := names[name]
	if !ok {
		return nil, fmt.Errorf("unknown schema")
	}
	return files.ReadFile(file)
}
