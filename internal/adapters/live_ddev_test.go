//go:build darwin

package adapters

import (
	"context"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// TestLiveDDEVObservation reads the real registry and the real local engine.
// It runs only with AID_LIVE_DDEV=1 and prints counts and categories, never a
// name, a path or an identifier.
func TestLiveDDEVObservation(t *testing.T) {
	if os.Getenv("AID_LIVE_DDEV") != "1" {
		t.Skip("set AID_LIVE_DDEV=1 to read the real DDEV registry and local engine")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	peers, reason := platform.SystemPeerInspector()
	source := DDEVSource(DDEVConfig{Identity: model.NewIdentity("live-check", [32]byte{7}), Home: home, UID: os.Getuid(), Peers: peers, PeersReason: reason})
	if source.Spec().Disabled != "" {
		t.Fatal(source.Spec().Disabled, source.Spec().Reason)
	}
	for round := 1; round <= 2; round++ {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		started := time.Now()
		usageBefore := processCPU()
		out := source.Collect(ctx)
		cpu := processCPU() - usageBefore
		cancel()
		counts := map[string]int{}
		for _, p := range out.Projects {
			key := "state=" + p.State + " coverage=" + p.Coverage + " locality=" + p.Locality
			if p.StateReason != nil {
				key += " reason=" + *p.StateReason
			}
			counts[key]++
		}
		keys := []string{}
		for key := range counts {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		t.Logf("round %d: availability=%s complete=%v projects=%d diagnostics=%s wall=%s cpu=%s", round, out.Availability, out.Complete, len(out.Projects), codes(out), time.Since(started).Round(time.Microsecond), cpu.Round(time.Microsecond))
		for _, key := range keys {
			t.Logf("  %3d %s", counts[key], key)
		}
		if out.Availability == model.Unavailable || out.Availability == model.OutOfScope {
			t.Fatal("no observation")
		}
	}
}
