# External catalogues and project surfaces

## Feed Work from an external catalogue

Write a UTF-8 JSON file named `directory.json`. The bundled collector emits
`aid-directory/1`. Work also reads existing `cag-directory/1` files. Here is a
complete projection for one project.

```json
{
  "schema": "aid-directory/1",
  "generated_at": "2026-11-27T12:00:00Z",
  "metadata_at": "2026-11-27T11:59:00Z",
  "projects": [
    {"id": "demo", "record_key": "demo-main", "name": "Demo", "kind": "project"}
  ]
}
```

Use a stable record key per checkout. Supply the time of the last successful
observation as `metadata_at`. Work marks metadata over 15 minutes old as
offline. The projection may contain up to 8,192 entries and 4 MiB of JSON.
Validate new publications with the [aid-directory/1 publisher schema](../api/aid-directory.schema.json).
It references the shared `WorkDirectory` definition, which accepts both schema
names and specifies optional fields and their bounds. Keep the two files
together for offline validation. [OpenAPI schema](../api/openapi.yaml)

Publish a mode-0600 regular file by renaming a completed temporary file in the
same directory. Use an existing canonical directory owned by the dashboard
user without group or other write permission. For a foreground dashboard,
select it with `--catalogue-mode external --work-catalogue /absolute/catalogue`.
The external producer owns its collection schedule. Work reloads the saved file.

In a Go producer, pass your catalogue reader to
`directory.Collect(ctx, reader)` from `github.com/jochenrieger/aid/directory`.
The reader returns `([]map[string]any, time.Time, error)`: one map per entry and
the observation time. Collect adds the schema and timestamps, checks the result
with the Work validator, and returns bytes ready to publish. Keep the previous
file when collection fails. Producers in any language can emit the JSON directly.

## Register a custom surface manifest

For the built-in supervisor, add `repository` with the canonical absolute
checkout path to each applicable project row, then put an `aid/v1` declaration
in `.aid.yml` or `aid.yml` at that root. Work's `run_commands` and `endpoints`
fields are display metadata. A supervisor configured to read the same catalogue
independently resolves the root and reads the local declaration.

Work accepts up to 8,192 directory entries. For server discovery the supervisor
accepts up to 512 candidate project rows with a usable ID, record key and
absolute repository path, and up to 128 resolved surfaces across those projects.
Exceeding either supervisor limit prevents server discovery for the entire
catalogue. Work can still display a projection that meets its own limits.

To translate a different project standard, compile a small supervisor in a
separate Go 1.26+ module. Pin the AID module revision. During development a
`replace github.com/jochenrieger/aid => /absolute/aid-checkout` directive selects
a local checkout. This example accepts one explicitly enabled project profile.

```go
package main

import (
    "bytes"
    "errors"
    "os"

    "github.com/jochenrieger/aid/supervisor"
)

func decode(data []byte) ([]byte, error) {
    if !bytes.Equal(bytes.TrimSpace(data), []byte("profile: preview")) {
        return nil, errors.New("unknown preview profile")
    }
    return []byte("servers:\n  - id: preview\n    url: http://127.0.0.1:3000/\n    command: [npm, run, preview]\n"), nil
}

func main() {
    manifest := &supervisor.Manifest{Filename: "team.aid.yml", Decode: decode}
    os.Exit(supervisor.Run(os.Args[1:], os.Stdout, os.Stderr, manifest))
}
```

Build this command and run it on supported macOS. Choose how it finds projects.

- For a fixed external catalogue, run `serve --state-dir /absolute/state --work-catalogue /absolute/catalogue`.
- To follow the confirmed bundled workspace, run `serve --state-dir /absolute/state`.
  Use the dashboard's state directory. An applied workspace change switches the
  catalogue and keeps the registered decoder. A staged selection alone does
  not enable discovery.

Use the same binary and state directory for `status` and `shutdown`. The decoder
runs inside the trusted supervisor. Keep it deterministic and limited to translating its input.
A nil decoder uses AID's native manifest grammar. A build can register one
root-level filename matching `^[a-z0-9][a-z0-9_-]{0,62}\.aid\.yml$`.

The supervisor checks declarations in order: `.aid.yml`, `aid.yml`, the
registered filename, legacy `PROJECT.yml`, then zero-config DDEV. The last step
applies only to folders chosen in Work setup: with an external catalogue,
projects declare their DDEV server in `.aid.yml`. A present
but unsafe, invalid, disabled or untranslatable custom declaration ends discovery
for that root. AID verifies ownership and write permissions before invoking the
decoder. Both input and output are limited to 256 KiB. Output goes through the
same manifest validation, working-directory confinement and action checks as
native declarations. Discovery alone starts no process.

The stock installer ships the stock supervisor. Downstream maintainers build,
review and deploy their own binary, including its private child-process role.
Changing a decoder requires rebuilding it. The installed dashboard has no
runtime plugin loader.
