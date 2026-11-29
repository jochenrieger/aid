//go:build darwin

package adapters

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// TestLiveTailscaleLocalAPI reads the real Serve configuration through the
// Tailscale application's local API and through the tailscale command and
// compares the two. It runs only with AID_LIVE_TAILSCALE=1 and prints counts
// and timings, never a route, a name or the token.
func TestLiveTailscaleLocalAPI(t *testing.T) {
	if os.Getenv("AID_LIVE_TAILSCALE") != "1" {
		t.Skip("set AID_LIVE_TAILSCALE=1 to read the real Tailscale Serve configuration")
	}
	services, reason := platform.SystemServiceInspector()
	if services == nil {
		t.Fatal(reason)
	}
	identity := model.NewIdentity("live-check", [32]byte{7})
	build := func(local *LocalServeConfig) (collect.Source, *collect.Runner) {
		runner := collect.NewRunner()
		return Sources(Config{Runner: runner, Identity: identity, TailscaleLocal: local})[0], runner
	}
	local, localRunner := build(&LocalServeConfig{UID: os.Getuid(), Services: services})
	command, commandRunner := build(nil)
	read := func(source collect.Source) (collect.Result, time.Duration, time.Duration) {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		started, cpu := time.Now(), processCPU()
		out := source.Collect(ctx)
		return out, time.Since(started), processCPU() - cpu
	}
	// The first read of each source also asks the command for its version.
	read(local)
	read(command)
	for round := 1; round <= 3; round++ {
		spawnsBefore := localRunner.Metrics().SpawnCount
		viaAPI, wallAPI, cpuAPI := read(local)
		spawned := localRunner.Metrics().SpawnCount - spawnsBefore
		childBefore := commandRunner.Metrics()
		viaCommand, wallCommand, _ := read(command)
		childAfter := commandRunner.Metrics()
		childCPU := (childAfter.UserCPU + childAfter.SystemCPU) - (childBefore.UserCPU + childBefore.SystemCPU)
		t.Logf("round %d: local API %s complete=%v routes=%d [%s] wall=%s cpu=%s commands=%d | command %s routes=%d wall=%s child cpu=%s", round,
			viaAPI.Availability, viaAPI.Complete, len(viaAPI.Exposures), codes(viaAPI), wallAPI.Round(10*time.Microsecond), cpuAPI.Round(10*time.Microsecond), spawned,
			viaCommand.Availability, len(viaCommand.Exposures), wallCommand.Round(time.Millisecond), childCPU.Round(time.Millisecond))
		if codes(viaAPI) != "serve-read-local-api" || spawned != 0 {
			t.Fatal("the local API was not used")
		}
		// Same records from both reads, apart from the observation time.
		strip := func(rows []model.Exposure) string {
			for i := range rows {
				rows[i].ObservedAt = time.Time{}
			}
			encoded, _ := json.Marshal(rows)
			return string(encoded)
		}
		if viaAPI.Availability != viaCommand.Availability || viaAPI.Complete != viaCommand.Complete || !reflect.DeepEqual(strip(viaAPI.Exposures), strip(viaCommand.Exposures)) {
			t.Fatal("the two reads differ")
		}
	}
}
