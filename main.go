// Command mobilenext is the command line for the Mobile Next cloud.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/mobile-next/mobilenext-cli/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The first Ctrl-C lets the command clean up. The second one ends the process.
	context.AfterFunc(ctx, stop)

	return cli.Run(ctx, cli.SystemStreams(), version, os.Args[1:])
}
