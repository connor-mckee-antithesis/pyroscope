// Command driver is the Antithesis workload for Pyroscope. One binary holds
// two drivers, chosen by DRIVER_MODE: "write" tests the write path (push), and
// "read" tests the read path (queries over seeded data). Each runs as the main
// process of its own fault-excluded container.
package main

import (
	"log"
	"math"
	"os"

	"hegel.dev/go/hegel"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	mode := os.Getenv("DRIVER_MODE")
	log.SetPrefix(mode + ": ")
	switch mode {
	case "write":
		runWrite()
	case "read":
		runRead()
	default:
		log.Fatalf("DRIVER_MODE must be write or read, got %q", mode)
	}
}

func workloadOptions() []hegel.Option {
	return []hegel.Option{
		hegel.WithPhases(hegel.PhaseGenerate),
		hegel.WithDatabase(""),
		// Network I/O dominates generation time.
		hegel.SuppressHealthCheck(hegel.AllHealthChecks()...),
	}
}

func statefulOptions(pauseFaultsInvariants ...string) []hegel.StateMachineOption {
	opts := []hegel.StateMachineOption{
		hegel.WithConcurrency(),
		hegel.WithStatefulStepCount(math.MaxInt),
	}
	if len(pauseFaultsInvariants) > 0 {
		opts = append(opts, hegel.WithPauseFaultsInvariants(pauseFaultsInvariants...))
	}
	return opts
}
