package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/jochenrieger/aid/internal/verify"
)

func main() { os.Exit(execute(os.Args[1:])) }
func execute(args []string) int {
	c := verify.Config{}
	flags := flagSet(&c)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(os.Stderr)
			flags.PrintDefaults()
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid-flags")
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected-arguments")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	go func() { <-ctx.Done(); stop() }()
	report, err := verify.Run(ctx, c, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, verify.SafeError(err))
		return 1
	}
	fmt.Fprintln(os.Stdout, report.Verdict)
	return verdictExitCode(report)
}
func flagSet(c *verify.Config) *flag.FlagSet {
	flags := flag.NewFlagSet("verify-live", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&c.Live, "live", false, "explicitly opt into read-only native, Tailscale and DDEV verification")
	flags.BoolVar(&c.Trial, "trial", false, "also measure 35s warmup, 600s idle and 60s with four API clients")
	flags.StringVar(&c.StateDirectory, "state-dir", "", "fresh absolute throwaway state directory in a private parent")
	flags.StringVar(&c.SummaryFile, "summary", "", "new absolute private summary JSON file outside throwaway state")
	flags.StringVar(&c.TailscalePath, "tailscale-path", "", "explicit local Tailscale executable")
	flags.StringVar(&c.DDEVReference, "ddev-reference", "", "absolute path of a file you produced with 'ddev list --json-output'; this helper never runs ddev")
	flags.StringVar(&c.Workload, "workload", "unspecified", "host workload label: idle, busy or unspecified")
	flags.BoolVar(&c.History, "history", false, "keep retained history in the throwaway state directory, for the paired cost trial; off unless set")
	return flags
}
func verdictExitCode(report verify.Report) int {
	// Success means all three sources verified, DDEV including the attended
	// comparison, and a met budget where a trial ran. Every other verdict,
	// including a consistent but unattended DDEV reading, exits 2.
	if report.Verdict != "native-tailscale-ddev-verified" || (report.Trial != nil && report.Trial.Verdict != "trial-measured-budget-met") {
		return 2
	}
	return 0
}
