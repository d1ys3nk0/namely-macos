#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/git" <<'GIT'
#!/bin/sh
case "$*" in
  'status --porcelain --untracked-files=normal') [ "${DIRTY:-}" = yes ] && printf '?? stray\n' || : ;;
  'describe --exact-match --tags HEAD') [ "${ON_TAG:-}" = yes ] && printf '%s\n' v0.1.0-rc.1 ;;
  'ls-remote --exit-code --tags origin refs/tags/v0.1.0-rc.1') [ "${REMOTE_TAG:-}" = yes ] && printf 'abc\trefs/tags/v0.1.0-rc.1\n' || exit 2 ;;
  *) exit 1 ;;
esac
GIT
chmod +x "$tmp/git"
if PATH="$tmp:$PATH" "$root/scripts/release.sh" check v0.1.0-rc.1 >/dev/null 2>&1; then echo 'branch accepted' >&2; exit 1; fi
PATH="$tmp:$PATH" ON_TAG=yes "$root/scripts/release.sh" check v0.1.0-rc.1
if PATH="$tmp:$PATH" ON_TAG=yes REMOTE_TAG=yes "$root/scripts/release.sh" check v0.1.0-rc.1 >/dev/null 2>&1; then echo 'published tag accepted' >&2; exit 1; fi
if [ "$#" -eq 1 ]; then
    pkgutil --expand "$1" "$tmp/pkg"
    for file in LICENSE CORE-LICENSE DEPENDENCY-LICENSES REVISION; do
        [ -s "$tmp/pkg/Scripts/$file" ] || { echo "missing $file" >&2; exit 1; }
    done
fi

if PATH="$tmp:$PATH" ON_TAG=yes DIRTY=yes "$root/scripts/release.sh" check v0.1.0-rc.1 >/dev/null 2>&1; then echo "dirty checkout accepted" >&2; exit 1; fi
