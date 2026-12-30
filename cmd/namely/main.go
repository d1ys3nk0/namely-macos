package main

import (
	"context"
	"fmt"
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
		case "stats":
			if len(args) > 1 && args[1] != "enable" && args[1] != "disable" && portableStatsArgs(args[1:]) {
				break
			}
			if os.Geteuid() != 0 {
				fmt.Fprintln(errout, "installed analytics requires root; retry with sudo or use --stats-dir for a portable store")
				return 1
			}
			return installedStats(ctx, controller{dir: daemonDir}, systemLaunch{dir: daemonDir}, args[1:], out, errout)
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
	return cli.RunProcess(ctx, args, out, errout, version)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}
