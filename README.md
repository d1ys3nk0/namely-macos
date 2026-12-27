# Namely macOS

Namely macOS embeds the experimental [Namely Core](https://github.com/d1ys3nk0/namely-core) portable runtime in one executable. It does not yet install a package. Its experimental daemon controls default DNS on macOS. Core's A and AAAA support, API, CLI and version 1 YAML are experimental; see Core's README for its limitations. No GUI or separate Core executable is needed.

Build with Go 1.27.5 and run `go build -o namely ./cmd/namely`. `namely version` reports the package and embedded Core versions. Set the package version at build time with `-ldflags '-X main.version=VERSION'`; otherwise it is `development`. Portable commands include `validate -config profile.yml`, `lookup -config profile.yml example.test`, and `serve -config profile.yml -listen 127.0.0.1:5353`. `serve` runs in the foreground until SIGINT or SIGTERM; the LaunchDaemon invokes the same executable. Neither startup nor the executable downloads another program.

## Unpublished Core dependency

Core is pinned to commit `1303a34378237d9f83c9df75ddfdd01b06154ee9` as `v0.0.0-20261227172638-1303a3437823`. Until that commit is published, prepare a local Go proxy from the exact Git object, independent of the Core checkout's working tree:

```sh
python3 scripts/core-proxy.py /path/to/namely-core /tmp/namely-core-proxy
GOPROXY="file:///tmp/namely-core-proxy,file://$(go env GOPATH)/pkg/mod/cache/download" GOSUMDB=off go build -o namely ./cmd/namely
```

The second proxy is the local Go download cache; it must already contain the pinned transitive dependencies. This offline setup does not authenticate the unpublished archive through the public checksum database. The committed `go.sum` checks the module content; compare the Core Git object with a trusted source before building. Once Core is published, standard Go module resolution can be used. Run `go test -race ./...` with the same proxy settings. No installation or system configuration is performed by these commands.

## LaunchDaemon control (experimental)

The supplied LaunchDaemon definition is an integration input for a future installer; this repository does not install or register it. It expects the same executable at `/usr/local/libexec/namely` and a profile at `/Library/Application Support/Namely/config.yml`. The service listens on `127.0.0.1:53`. A future installer must provision the root-owned state directory, register the plist and preserve the profile and state during upgrades. The daemon control commands manage DNS for eligible physical network services; scoped resolvers remain independent.

Once provisioned, run `namely start`, `stop`, `restart`, `enable`, `disable` or `status` as root. Start and stop set current intent; enable and disable set the next-boot policy without starting or stopping the current service. State begins disabled and stopped. At each new boot, current intent is latched from the previous boot policy before any operation changes that policy. The LaunchDaemon enters the same executable before login, exits successfully when stopped, and asks launchd to retry unexpected failures. It logs to `/var/log/namely.log`.

Status reports desired and observed process states separately. Readiness means Core successfully bound both local listeners; it does not establish end-to-end DNS. A failed or interrupted command can leave intent and process state different: inspect status and the log, correct configuration or port conflicts, and retry the operation. Changes to intent are persisted before asking launchd to act. A running daemon also checks the saved stop intent locally once per second, so an interrupted stop does not leave it serving indefinitely. If a state update reports uncertain durability, the new intent is visible but may not survive a crash; retry the command to sync it. Launchd must already have the job registered; permission and registration errors are reported. After readiness, start records the prior DNS configuration durably and switches eligible services to loopback. Stop durably disables DNS reconciliation before restoring those settings and keeps the listener running until restoration completes. DHCP settings are restored by removing the persistent server list; manual server order is retained. If a service disappears or another owner changes its DNS, restoration reports an incomplete result and preserves the changed value. Successfully restored services are recorded so you can retry across multiple network locations. Disabled boot also attempts restoration. Crashes and restarts retain loopback DNS so failures do not fall back to another default resolver. If start fails while switching DNS or saving reconciliation intent, it attempts to restore any newly acquired settings and reports an incomplete rollback. A failed restart preserves existing DNS ownership.

The plist, launchctl behavior, pre-login startup, reboot combinations, crash recovery, privileges, port conflicts and readiness still require acceptance on an authorized disposable Mac. Offline simulations do not establish those platform behaviors.
