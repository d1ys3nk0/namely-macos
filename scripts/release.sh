#!/bin/sh
# Read-only publication gate. Creating tags and publishing require separate authority.
set -eu
if [ "$#" -ne 2 ] || [ "$1" != check ]; then
    echo 'usage: scripts/release.sh check vMAJOR.MINOR.PATCH[-PRERELEASE]' >&2
    exit 2
fi
version=$2
[ -z "$(git status --porcelain --untracked-files=normal)" ] || { echo "dirty checkout" >&2; exit 1; }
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
[ "$(git describe --exact-match --tags HEAD 2>/dev/null || :)" = "$version" ] || { echo 'HEAD is not the requested release tag' >&2; exit 1; }
status=0
git ls-remote --exit-code --tags origin "refs/tags/$version" >/dev/null || status=$?
case "$status" in
    2) echo "publication gate passed for $version" ;;
    0) echo 'tag already exists on origin' >&2; exit 1 ;;
    *) echo 'cannot verify origin tags' >&2; exit 1 ;;
esac
