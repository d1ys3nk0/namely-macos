# Namely macOS

Namely macOS embeds the experimental [Namely Core](https://github.com/d1ys3nk0/namely-core) portable runtime in one executable. It does not yet install a package, manage launchd, or change system DNS. Core's A and AAAA support, API, CLI and version 1 YAML are experimental; see Core's README for its limitations. No GUI or separate Core executable is needed.

Build with Go 1.27.5 and run `go build -o namely ./cmd/namely`. `namely version` reports the package and embedded Core versions. Set the package version at build time with `-ldflags '-X main.version=VERSION'`; otherwise it is `development`. Portable commands include `validate -config profile.yml`, `lookup -config profile.yml example.test`, and `serve -config profile.yml -listen 127.0.0.1:5353`. `serve` runs in the foreground until SIGINT or SIGTERM; a future daemon can invoke the same command and executable. Neither startup nor the executable downloads another program.

## Unpublished Core dependency

Core is pinned to commit `1303a34378237d9f83c9df75ddfdd01b06154ee9` as `v0.0.0-20261227172638-1303a3437823`. Until that commit is published, prepare a local Go proxy from the exact Git object, independent of the Core checkout's working tree:

```sh
python3 scripts/core-proxy.py /path/to/namely-core /tmp/namely-core-proxy
GOPROXY="file:///tmp/namely-core-proxy,file://$(go env GOPATH)/pkg/mod/cache/download" GOSUMDB=off go build -o namely ./cmd/namely
```

The second proxy is the local Go download cache; it must already contain the pinned transitive dependencies. This offline setup does not authenticate the unpublished archive through the public checksum database. The committed `go.sum` checks the module content; compare the Core Git object with a trusted source before building. Once Core is published, standard Go module resolution can be used. Run `go test -race ./...` with the same proxy settings. No installation or system configuration is performed by these commands.
