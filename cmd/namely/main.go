package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/d1ys3nk0/namely-core/cli"
)

var version = "development"

func run(ctx context.Context, args []string, out, errout io.Writer) int {
	return cli.Run(ctx, args, out, errout, version)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}
