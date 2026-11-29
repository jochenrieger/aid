package main

import (
	"github.com/jochenrieger/aid/internal/verify"
	"strings"
	"testing"
)

func TestDefaultRequiresOptIn(t *testing.T) {
	if execute(nil) != 1 {
		t.Fatal("default did not reject live")
	}
}
func TestHistoryFlagDefaultsOff(t *testing.T) {
	// Only the flag decides; the environment switch of the first cut is gone.
	t.Setenv("AID_VERIFY_HISTORY", "on")
	for _, c := range []struct {
		args []string
		want bool
	}{{nil, false}, {[]string{"--live", "--trial"}, false}, {[]string{"--history"}, true}, {[]string{"--history=true"}, true}, {[]string{"--history=false"}, false}} {
		config := verify.Config{}
		if err := flagSet(&config).Parse(c.args); err != nil || config.History != c.want {
			t.Fatal("history setting", c.args, config.History, err)
		}
	}
	var help strings.Builder
	flags := flagSet(&verify.Config{})
	flags.SetOutput(&help)
	flags.PrintDefaults()
	if !strings.Contains(help.String(), "-history") {
		t.Fatal("help does not name the history flag")
	}
	// The flag takes no on or off: the product's spelling is refused before
	// anything runs, instead of measuring another configuration.
	for _, args := range [][]string{{"--history", "on"}, {"--history", "off"}, {"--history=on"}, {"--history=off"}} {
		if execute(args) != 2 {
			t.Fatal("accepted", args)
		}
	}
	// History alone is no opt-in.
	if execute([]string{"--history"}) != 1 {
		t.Fatal("history opted into live verification")
	}
}
func TestResearchVerdictExitCodes(t *testing.T) {
	if verdictExitCode(verify.Report{}) != 2 {
		t.Fatal("unverified exit")
	}
	// Only the verdict for all three sources, DDEV with its attended
	// comparison, is success.
	for _, verdict := range []string{"native-tailscale-verified-ddev-unmet", "native-tailscale-verified-ddev-unverified", "native-tailscale-verified-ddev-inconclusive-registry-changed", "native-tailscale-verified-ddev-consistent-unattended", "native-tailscale-verified-ddev-attended-mismatch", "live-coverage-unverified", "verification-incomplete"} {
		if verdictExitCode(verify.Report{Verdict: verdict}) != 2 {
			t.Fatal("accepted", verdict)
		}
	}
	good := verify.Report{Verdict: "native-tailscale-ddev-verified"}
	if verdictExitCode(good) != 0 {
		t.Fatal("verified exit")
	}
	for _, verdict := range []string{"trial-measured-budget-missed", "trial-measured-instrumentation-unavailable", "trial-measured-collection-not-representative"} {
		good.Trial = &verify.Trial{Verdict: verdict}
		if verdictExitCode(good) != 2 {
			t.Fatal("research verdict accepted")
		}
	}
	good.Trial = &verify.Trial{Verdict: "trial-measured-budget-met"}
	if verdictExitCode(good) != 0 {
		t.Fatal("successful trial exit")
	}
}
