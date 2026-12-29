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

Rules for the file:

- Keep `record_key` unique and stable per checkout. Server discovery also needs a
  unique `repository` path. It skips projects that share either value.
- Set `metadata_at` to the time of the last successful observation. Work marks
  metadata over 15 minutes old as offline.
- Stay within 8,192 entries and 4 MiB of JSON.
- Validate it with the [aid-directory/1 publisher schema](../api/aid-directory.schema.json).
  That schema references the `WorkDirectory` definition in
  [openapi.yaml](../api/openapi.yaml), which lists the optional fields and their
  bounds. Keep both files together for offline validation.

To publish, write a temporary file with mode `0600` and rename it to
`directory.json` in the same directory. The directory must be a canonical path,
owned by the dashboard user and not writable by group or others. Your producer
decides when to collect. Work reloads the saved file.

To select the directory:

- **Installed dashboard:** open **Work settings**, then **Source**. Choose **Use a
  project list from another program**, enter the **Folder of the project list**
  and choose **Save this choice**. Then run `aid setup --apply` in a terminal.
- **Foreground dashboard:** pass
  `--catalogue-mode external --work-catalogue /absolute/catalogue`.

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

For server discovery, the supervisor accepts up to 512 projects with a usable ID,
record key and absolute repository path, and up to 128 servers across them.
Exceeding either limit turns off server discovery for the entire catalogue. Work
still shows the projects.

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

Use the same binary and state directory for `status` and `shutdown`.

The decoder:

- It runs inside the trusted supervisor. Keep it deterministic and limited to
  translating its input.
- A build can register one root-level filename matching
  `^[a-z0-9][a-z0-9_-]{0,62}\.aid\.yml$`. A nil decoder uses AID's native
  manifest grammar.
- AID checks ownership and write permissions of the file first. Input and output
  are limited to 256 KiB each.
- Its output goes through the same manifest, working-directory and action checks
  as native declarations. Discovery alone starts no process.

The supervisor uses the first declaration it finds in a project:

1. `.aid.yml`
2. `aid.yml`
3. The registered filename
4. `PROJECT.yml`
5. DDEV without a declaration, only for folders chosen in Work setup. With an
   external catalogue, declare the DDEV server in `.aid.yml`.

If the registered file is unsafe, invalid, disabled or cannot be translated,
discovery stops for that project.

The installer ships only the stock supervisor, and the installed dashboard loads
no plugins. Build, review and deploy your own binary, including its private
child-process role, and rebuild it when a decoder changes.
