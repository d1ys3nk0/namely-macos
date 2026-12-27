#!/bin/sh
set -eu

if [ "$#" -ne 2 ]; then
    echo "usage: scripts/build-pkg.sh vMAJOR.MINOR.PATCH[-PRERELEASE] output.pkg" >&2
    exit 2
fi
version=$1
case "$2" in
    /*.pkg) output=$2 ;;
    *.pkg) output=$PWD/$2 ;;
    *) echo "output must end in .pkg" >&2; exit 2 ;;
esac
if ! printf '%s\n' "$version" | LC_ALL=C /usr/bin/grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$'; then
    echo "invalid Namely package version: $version" >&2
    exit 2
fi
if [ "$(uname -s)" != Darwin ]; then
    echo "building the universal package requires macOS and Xcode Command Line Tools" >&2
    exit 1
fi

src=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$src"
umask 022
stage=$(/usr/bin/mktemp -d "${TMPDIR:-/tmp}/namely-pkg.XXXXXXXX")
trap '/bin/rm -rf -- "$stage"' EXIT
trap 'exit 1' HUP INT TERM
mkdir "$stage/scripts"
SDKROOT=$(/usr/bin/xcrun --sdk macosx --show-sdk-path)
export SDKROOT
for arch in arm64 amd64; do
    GOOS=darwin GOARCH=$arch CGO_ENABLED=1 CC=/usr/bin/clang \
        go build -trimpath -buildvcs=false -mod=readonly \
        -ldflags "-buildid= -X main.version=$version" \
        -o "$stage/namely-$arch" ./cmd/namely
done
/usr/bin/lipo -create -output "$stage/scripts/namely" "$stage/namely-arm64" "$stage/namely-amd64"
/usr/bin/lipo "$stage/scripts/namely" -verify_arch arm64 x86_64
/usr/bin/install -m 0755 scripts/postinstall "$stage/scripts/postinstall"
/usr/bin/install -m 0644 launchd/org.namely.daemon.plist "$stage/scripts/org.namely.daemon.plist"
/usr/bin/plutil -lint "$stage/scripts/org.namely.daemon.plist"

# Let postinstall own the file transaction so Installer cannot replace the
# known-good executable or plist before Namely has saved a rollback copy.
/usr/bin/pkgbuild --nopayload --scripts "$stage/scripts" \
    --identifier org.namely.macos --version "${version#v}" "$stage/namely.pkg"
mv -f -- "$stage/namely.pkg" "$output"
