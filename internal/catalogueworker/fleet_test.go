//go:build !windows

package catalogueworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
)

func TestFleetCaptureClassificationAndSameByteProvenance(t *testing.T) {
	for _, kind := range []string{"absent", "empty", "null", "mapping", "malformed", "oversized", "directory", "broken", "outside", "relative-link", "absolute-link", "unreadable"} {
		t.Run(kind, func(t *testing.T) {
			cfg, deps := fixture(t)
			p := filepath.Join(cfg.WorkspaceRoot, "fleet.yml")
			raw := "schema: cag-fleet/1\n"
			switch kind {
			case "absent":
			case "empty":
				raw = ""
				write(t, p, raw)
			case "null":
				raw = "null\n"
				write(t, p, raw)
			case "mapping":
				raw = "{}\n"
				write(t, p, raw)
			case "malformed":
				raw = "[unterminated"
				write(t, p, raw)
			case "oversized":
				raw = strings.Repeat(" ", catalogue.FileLimit+1)
				write(t, p, raw)
			case "directory":
				mkdir(t, p)
			case "broken":
				link(t, "missing", p)
			case "outside":
				outside := filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "fleet.yml")
				write(t, outside, raw)
				link(t, outside, p)
			case "relative-link", "absolute-link":
				target := filepath.Join(cfg.WorkspaceRoot, "source.yml")
				write(t, target, raw)
				if kind == "relative-link" {
					target = "source.yml"
				}
				link(t, target, p)
			case "unreadable":
				if os.Getuid() == 0 {
					t.Skip("root bypasses unreadable fixture")
				}
				write(t, p, raw)
				if err := os.Chmod(p, 0000); err != nil {
					t.Fatal(err)
				}
			}
			f := &confinedFS{ctx: context.Background(), cfg: cfg, reader: deps.Reader}
			fleet, source, code := CaptureFleet(context.Background(), f, cfg.WorkspaceRoot)
			switch kind {
			case "absent":
				if fleet != nil || source != nil || code != "" {
					t.Fatal("only absence maps to null/null")
				}
			case "malformed", "oversized":
				if code != "fleet-source-malformed" {
					t.Fatal(code)
				}
			case "directory", "broken", "outside", "unreadable":
				if code != "fleet-source-unavailable" {
					t.Fatal(code)
				}
			default:
				if code != "" || fleet == nil || source == nil {
					t.Fatal("present source misclassified", code)
				}
				hash := sha256.Sum256([]byte(raw))
				if source.Path != p || source.SHA256 != hex.EncodeToString(hash[:]) {
					t.Fatal("provenance did not hash lexical capture")
				}
				if kind == "empty" || kind == "null" || kind == "mapping" {
					e, err := catalogue.New(catalogue.Options{FileSystem: f})
					if err != nil {
						t.Fatal(err)
					}
					result, _ := e.Collect(context.Background(), catalogue.Request{Schema: catalogue.RequestSchema, WorkspaceRoot: cfg.WorkspaceRoot, Fleet: fleet, FleetSource: source})
					if result.Failure == nil || result.Failure.Code != "fleet-invalid" {
						t.Fatal("present empty fleet got absent fallback")
					}
				}
			}
			if kind == "malformed" {
				hash := sha256.Sum256([]byte(raw))
				if source == nil || source.SHA256 != hex.EncodeToString(hash[:]) {
					t.Fatal("malformed capture lost raw hash")
				}
			}
		})
	}
}
