# Namely macOS

Namely macOS embeds the experimental [Namely Core](https://github.com/d1ys3nk0/namely-core) portable runtime in one executable. Its experimental daemon controls default DNS on macOS. Core's A and AAAA support, API, CLI and version 1 YAML are experimental; see Core's README for its limitations. No GUI or separate Core executable is needed.

Build with Go 1.27.5 and run `go build -o namely ./cmd/namely`. `namely version` reports the package and embedded Core versions. Set the package version at build time with `-ldflags '-X main.version=VERSION'`; otherwise it is `development`. Portable commands include `validate -config profile.yml`, `lookup -config profile.yml example.test`, and `serve -config profile.yml -listen 127.0.0.1:5353`. `serve` runs in the foreground until SIGINT or SIGTERM; the LaunchDaemon invokes the same executable. Neither startup nor the executable downloads another program.

## Unpublished Core dependency

Core is pinned to commit `1303a34378237d9f83c9df75ddfdd01b06154ee9` as `v0.0.0-20261227172638-1303a3437823`. Until that commit is published, prepare a local Go proxy from the exact Git object, independent of the Core checkout's working tree:

```sh
python3 scripts/core-proxy.py /path/to/namely-core /tmp/namely-core-proxy
GOPROXY="file:///tmp/namely-core-proxy,file://$(go env GOPATH)/pkg/mod/cache/download" GOSUMDB=off go build -o namely ./cmd/namely
```

The second proxy is the local Go download cache; it must already contain the pinned transitive dependencies. This offline setup does not authenticate the unpublished archive through the public checksum database. The committed `go.sum` checks the module content; compare the Core Git object with a trusted source before building. Once Core is published, standard Go module resolution can be used. Run `go test -race ./...` with the same proxy settings. No installation or system configuration is performed by these commands.

## Build, upgrade and remove the macOS package

On macOS with Xcode Command Line Tools, build an unsigned, unnotarized universal package from the pinned dependency:

```sh
NAMELY_CORE_REPO=/path/to/namely-core \
  GOPROXY="file:///tmp/namely-core-proxy,file://$(go env GOPATH)/pkg/mod/cache/download" \
  GOSUMDB=off scripts/build-pkg.sh v0.1.0-rc.1 /tmp/namely-v0.1.0-rc.1.pkg
```

The version and Git revision are embedded in both architecture slices, and the version is recorded in package metadata without its leading `v`. The builder writes a `.sha256` companion and bundles source and dependency licenses in the package scripts. Verify the checksum with `shasum -a 256 -c` from the artifact directory. The Core license is taken from its verified public MIT root commit for the current unpublished pin; revisit this source when updating Core. Expand a built package with `pkgutil --expand` to inspect its scripts, licenses and revision.

This is an unsigned and unnotarized release candidate. Installation, launchd behavior, reboot recovery and coexistence with VPNs have not been accepted on a disposable Mac. Gatekeeper may prevent installation; do not treat this candidate as a stable release. Publication requires separate authorization. Before publication, a local release tag must name the exact candidate and `scripts/release.sh check v0.1.0-rc.1` must confirm that the tag does not already exist on origin; branch builds fail the gate. The check itself does not create a tag or publish artifacts.

Keep a verified previous package and its checksum before upgrading. If automatic rollback fails or installation is interrupted, inspect the Installer and Namely logs, retain the `.namely-backup-*` directories, and use the previously verified package to recover after resolving the reported failure. Actual installation, upgrade and rollback remain unverified on macOS; approve those operations independently on an authorized disposable machine.

Install on the startup volume. The unified executable is `/Library/Namely/namely` and the job definition is `/Library/LaunchDaemons/org.namely.daemon.plist`. Installer uses root-owned program and job files with modes `0755` and `0644`. The private state directory is `/Library/Application Support/Namely` with mode `0700`. Existing configuration must be root-owned and writable only by root. Fresh installation leaves runtime and boot intent off and leaves DNS untouched, with or without a profile at `/Library/Application Support/Namely/config.yml`. To use the CLI from any directory, invoke its full path or add `/Library/Namely` to your PATH.

Upgrades preserve configuration, current runtime intent, boot intent and the DNS ownership journal. An upgrade with active runtime intent checks the replacement's listener readiness. If installation or readiness fails after the prior job is unloaded, the installer restores the prior executable, job definition and registration, then checks the prior job's readiness when it is wanted. If launchd cannot confirm that a failed replacement is unloaded, the replacement files stay paired with its registration and the prior files remain in `.namely-backup-*` directories beside the installed files. Keep the previous package for manual recovery after an interrupted Installer process or incomplete rollback. Inspect the Installer log and `/var/log/namely.log` before retrying.

Run `sudo /Library/Namely/namely uninstall` to restore owned DNS before unloading the job and removing its executable, plist and runtime state. If restoration is incomplete, resolve the reported network-service conflict and retry while the recovery files remain available. If a package file cannot be removed, correct the reported failure and rerun the same uninstall command. The configuration, logs, lock files and removal record stay available for later installation or troubleshooting. The uninstall never removes scoped resolver files or VPN rules.

The package lifecycle tests use synthetic filesystem roots, a fake job manager and a fake DNS preferences store. Run `go test ./cmd/namely -run TestPackage` with the same dependency settings to exercise these cases without installing a package.

## LaunchDaemon control (experimental)

The daemon listens on `127.0.0.1:53`. Its control commands manage DNS for eligible physical network services while scoped resolvers remain independent.

Run `namely start`, `stop`, `restart`, `enable`, `disable` or `status` as root. Start and stop set current intent; enable and disable set the next-boot policy without starting or stopping the current service. State begins disabled and stopped. At each new boot, current intent is latched from the previous boot policy before any operation changes that policy. The LaunchDaemon enters the same executable before login, exits successfully when stopped, and asks launchd to retry unexpected failures. It logs to `/var/log/namely.log`.

Status reports desired and observed process states separately. Readiness means Core successfully bound both local listeners; it does not establish end-to-end DNS. A failed or interrupted command can leave intent and process state different: inspect status and the log, correct configuration or port conflicts, and retry the operation. Changes to intent are persisted before asking launchd to act. A running daemon also checks the saved stop intent locally once per second, so an interrupted stop does not leave it serving indefinitely. If a state update reports uncertain durability, the new intent is visible but may not survive a crash; retry the command to sync it. Launchd must already have the job registered; permission and registration errors are reported. After readiness, start records the prior DNS configuration durably and switches eligible services to loopback. Stop durably disables DNS reconciliation before restoring those settings and keeps the listener running until restoration completes. DHCP settings are restored by removing the persistent server list; manual server order is retained. If a service disappears or another owner changes its DNS, restoration reports an incomplete result and preserves the changed value. Successfully restored services are recorded so you can retry across multiple network locations. Disabled boot also attempts restoration. Crashes and restarts retain loopback DNS so failures do not fall back to another default resolver. If start fails while switching DNS or saving reconciliation intent, it attempts to restore any newly acquired settings and reports an incomplete rollback. A failed restart preserves existing DNS ownership.

The plist, launchctl behavior, pre-login startup, reboot combinations, crash recovery, privileges, port conflicts and readiness still require acceptance on an authorized disposable Mac. Offline simulations do not establish those platform behaviors.
