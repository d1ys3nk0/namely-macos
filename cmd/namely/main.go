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
	if len(args) > 0 {
		switch args[0] {
		case "start", "stop", "restart", "enable", "disable", "status":
			return daemonControl(ctx, args, out, errout)
		case "_install-package", "uninstall":
			return packageCommand(ctx, args, errout)
		case "_daemon":
			if os.Geteuid() != 0 {
				return 1
			}
			return daemonMain(ctx, controller{dir: daemonDir, boot: bootSession}, out, errout)
		}
	}
	return cli.Run(ctx, args, out, errout, version)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}
