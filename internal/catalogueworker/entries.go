package catalogueworker

import (
	"context"
	"encoding/hex"
	"io/fs"
	"os"
	"strings"

	"github.com/jochenrieger/aid/internal/platform"
)

const ownerName = "producer.json"
const stateName = "native-state.json"
const directoryName = "directory.json"

func publicationEntries(ctx context.Context, dir platform.CatalogueDirectory) (map[string]bool, []string, bool) {
	// Normal publication creates one temporary entry at a time. Keep the read
	// bounded even if the directory has accumulated old interrupted writes.
	entries, outcome := dir.Entries(ctx, 32)
	if outcome != platform.Found {
		return nil, nil, false
	}
	parent, outcome := dir.Identity()
	if outcome != platform.Found {
		return nil, nil, false
	}
	canonical := make(map[string]bool, 3)
	var temporary []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return nil, nil, false
		}
		name := entry.Name()
		switch name {
		case ownerName, stateName, directoryName:
			canonical[name] = true
		default:
			digest := strings.TrimSuffix(strings.TrimPrefix(name, ".native-"), ".tmp")
			if len(digest) != 32 || name != ".native-"+digest+".tmp" {
				return nil, nil, false
			}
			decoded, err := hex.DecodeString(digest)
			if err != nil || hex.EncodeToString(decoded) != digest {
				return nil, nil, false
			}
			info, err := entry.Info()
			if err != nil || info.Mode()&(fs.ModeType|fs.ModePerm) != 0600 || info.Size() < 0 || info.Size() > int64(resultLimit) {
				return nil, nil, false
			}
			if counted, ok := info.(platform.LinkCountInfo); !ok || counted.Links() != 1 {
				return nil, nil, false
			}
			id, ok := info.Sys().(platform.DirectoryIdentity)
			if !ok || id.UID != uint32(os.Getuid()) || id.Device != parent.Device || id.Perm != 0600 {
				return nil, nil, false
			}
			temporary = append(temporary, name)
		}
	}
	return canonical, temporary, true
}

// HasPublication checks the closed layout of a bundled catalogue. Temporary
// entries are never interpreted as publications, even while a writer is active.
func HasPublication(ctx context.Context, dir platform.CatalogueDirectory) (present, valid bool) {
	canonical, _, valid := publicationEntries(ctx, dir)
	return len(canonical) != 0, valid
}
