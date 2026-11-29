//go:build darwin

package adapters

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// TestLiveContainerObservation compares two independent reads of the approved
// list, using separate decoders. It does not inspect containers or run commands.
// Raw inventory remains in memory; logs contain only counts, timings and fixed
// verdicts. The engine transport is shared, so this is not independent evidence
// of its locality checks. Inventory churn can make the comparison inconclusive.
func TestLiveContainerObservation(t *testing.T) {
	if os.Getenv("AID_LIVE_CONTAINERS") != "1" {
		t.Skip("set AID_LIVE_CONTAINERS=1 to compare the real local container inventory")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal("home unavailable")
	}
	peers, reason := platform.SystemPeerInspector()
	identity := model.NewIdentity("live-container-check", [32]byte{7})
	source := ContainersSource(ContainerConfig{Identity: identity, Home: home, UID: os.Getuid(), Peers: peers, PeersReason: reason})
	if source.Spec().Disabled != "" {
		t.Fatal("container source disabled")
	}
	reference := NewEngine(EngineConfig{Home: home, UID: os.Getuid(), Peers: peers})
	type port struct {
		PrivatePort int
		PublicPort  *int
		IP          *string
		Type        string
	}
	type row struct {
		ID     string `json:"Id"`
		Names  []string
		State  *string
		Health *struct{ Status *string }
		Ports  []port
	}
	type observed struct {
		Names  []string
		State  *string
		Health *string
		Ports  []string
	}
	portKey := func(private int, public *int, address *string, protocol string) string {
		if address != nil && *address == "" {
			address = nil
		}
		value, _ := json.Marshal(struct {
			Private  int
			Public   *int
			Address  *string
			Protocol string
		}{private, public, address, protocol})
		return string(value)
	}
	for round := 1; round <= 2; round++ {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		started, beforeCPU := time.Now(), processCPU()
		out := source.Collect(ctx)
		cpu, wall := processCPU()-beforeCPU, time.Since(started)
		cancel()
		if out.Availability != model.OK || !out.Complete {
			t.Fatalf("round %d: complete inventory unavailable (availability=%s)", round, out.Availability)
		}
		if out.ObservationScopeID == nil || !containerHexID(*out.ObservationScopeID) {
			t.Fatal("product observation namespace invalid, including empty inventory")
		}
		ctx, cancel = context.WithTimeout(context.Background(), 4*time.Second)
		answer := reference.FetchContainers(ctx, reference.Plan())
		cancel()
		if answer.Scope != EngineLocal || answer.Code != "" {
			t.Fatal("reference inventory unavailable")
		}
		var rows []row
		if json.Unmarshal(answer.Containers, &rows) != nil || rows == nil || len(rows) > MaxEngineContainers {
			t.Fatal("reference inventory shape invalid")
		}
		want := map[string]observed{}
		for _, value := range rows {
			if len(value.ID) != 64 || value.Names == nil || value.State == nil || value.Ports == nil {
				t.Fatal("reference inventory lacks required fields")
			}
			if _, duplicate := want[value.ID]; duplicate {
				t.Fatal("reference inventory has duplicate identity")
			}
			entry := observed{Names: append([]string{}, value.Names...), State: value.State, Ports: []string{}}
			if value.Health != nil {
				entry.Health = value.Health.Status
			}
			for _, mapping := range value.Ports {
				entry.Ports = append(entry.Ports, portKey(mapping.PrivatePort, mapping.PublicPort, mapping.IP, mapping.Type))
			}
			sort.Strings(entry.Names)
			sort.Strings(entry.Ports)
			want[value.ID] = entry
		}
		got := map[string]observed{}
		published, containerOnly, unknownBind := 0, 0, 0
		for _, value := range out.Containers {
			if value.SourceID != "containers" || len(value.ID) != 64 || len(value.EngineID) != 64 || out.ObservationScopeID == nil || *out.ObservationScopeID != value.EngineID {
				t.Fatal("product identity shape invalid")
			}
			if _, duplicate := got[value.ContainerID]; duplicate {
				t.Fatal("product inventory has duplicate identity")
			}
			entry := observed{Names: append([]string{}, value.Names...), State: value.State, Health: value.ReportedHealth, Ports: []string{}}
			for _, mapping := range value.Ports {
				entry.Ports = append(entry.Ports, portKey(mapping.PrivatePort, mapping.PublicPort, mapping.BindAddress, mapping.Protocol))
				if mapping.PublicPort == nil {
					containerOnly++
				} else {
					published++
					if mapping.BindAddress == nil {
						unknownBind++
					}
				}
			}
			sort.Strings(entry.Names)
			sort.Strings(entry.Ports)
			got[value.ContainerID] = entry
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("round %d: inventory differs or changed between reads (product=%d reference=%d)", round, len(got), len(want))
		}
		t.Logf("round %d: complete=true equal=%d published=%d container-only=%d unknown-bind=%d product-wall=%s product-cpu=%s", round, len(got), published, containerOnly, unknownBind, wall.Round(time.Microsecond), cpu.Round(time.Microsecond))
	}
}
