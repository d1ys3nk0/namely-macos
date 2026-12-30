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
if ! printf '%s\n' "$version" | LC_ALL=C grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$'; then
    echo 'invalid version' >&2; exit 1
fi
# Numeric prerelease identifiers cannot contain leading zeros.
prerelease=${version#*-}
if [ "$prerelease" != "$version" ]; then
    oldifs=$IFS; IFS=.; set -- $prerelease; IFS=$oldifs
    for part do
        case "$part" in 0[0-9]*) case "$part" in *[!0-9]*) ;; *) echo 'invalid prerelease' >&2; exit 1;; esac;; esac
    done
fi
if [ "$(uname -s)" != Darwin ]; then
    echo "building the universal package requires macOS and Xcode Command Line Tools" >&2
    exit 1
fi

src=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$src"
revision=$(git rev-parse --verify HEAD)
[ -z "$(git status --porcelain --untracked-files=normal)" ] || { echo "dirty checkout" >&2; exit 1; }
umask 022
stage=$(/usr/bin/mktemp -d "${TMPDIR:-/tmp}/namely-pkg.XXXXXXXX")
trap '/bin/rm -rf -- "$stage"' EXIT
trap 'exit 1' HUP INT TERM
mkdir "$stage/scripts" "$stage/source"
git archive "$revision" | tar -xf - -C "$stage/source"
cd "$stage/source"
export GOWORK=off
SDKROOT=$(/usr/bin/xcrun --sdk macosx --show-sdk-path)
export SDKROOT
for arch in arm64 amd64; do
    GOOS=darwin GOARCH=$arch CGO_ENABLED=1 CC=/usr/bin/clang \
        go build -trimpath -buildvcs=false -mod=readonly \
        -ldflags "-buildid= -X 'main.version=$version (revision $revision)'" \
        -o "$stage/namely-$arch" ./cmd/namely
done

core_dir=$(go list -m -f '{{.Dir}}' github.com/d1ys3nk0/namely-core)
cp "$core_dir/LICENSE" "$stage/scripts/CORE-LICENSE"
cp LICENSE "$stage/scripts/LICENSE"
printf '%s\n' "$revision" > "$stage/scripts/REVISION"
notices="$stage/scripts/DEPENDENCY-LICENSES"
printf '\n===== Public Suffix List (MPL 2.0) =====\n' > "$notices"
cat "$core_dir/LICENSES/public-suffix-list.txt" >> "$notices"
for module in codeberg.org/miekg/dns golang.org/x/crypto golang.org/x/net golang.org/x/sys gopkg.in/yaml.v3 \
    github.com/dustin/go-humanize github.com/google/uuid github.com/mattn/go-isatty github.com/ncruces/go-strftime \
    github.com/remyoudompheng/bigfft modernc.org/libc modernc.org/mathutil modernc.org/memory modernc.org/sqlite; do
    info=$(go list -m -f '{{.Path}} {{.Version}}' "$module")
    dir=$(go list -m -f '{{.Dir}}' "$module")
    printf '\n===== %s =====\n' "$info" >> "$notices"
    cat "$dir/LICENSE" >> "$notices"
    case "$module" in
        codeberg.org/miekg/dns) set -- COPYRIGHT ;;
        golang.org/x/*) set -- PATENTS ;;
        gopkg.in/yaml.v3) set -- NOTICE ;;
        modernc.org/libc) set -- LICENSE-3RD-PARTY.md ;;
        modernc.org/memory) set -- LICENSE-GO LICENSE-MMAP-GO ;;
        modernc.org/sqlite) set -- LICENSE-SQLITE LICENSE-3RD-PARTY.md ;;
        *) set -- ;;
    esac
    for notice do
        printf '\n--- %s ---\n' "$notice" >> "$notices"
        cat "$dir/$notice" >> "$notices"
    done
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
cd "$src"
[ "$(git rev-parse --verify HEAD)" = "$revision" ] && [ -z "$(git status --porcelain --untracked-files=normal)" ] || { echo "checkout changed during build" >&2; exit 1; }
mv -f -- "$stage/namely.pkg" "$output"

(cd "$(dirname "$output")" && /usr/bin/shasum -a 256 "$(basename "$output")") > "$output.sha256"
