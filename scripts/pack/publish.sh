#!/usr/bin/env bash
# Publishes the archives of the search model pack as the GitHub release pack-kure-sparse-nano-1. It
# builds nothing: the archives must be the very files whose SHA-256 internal/pack/catalog.json of the
# committed tree lists.
#
#   scripts/pack/publish.sh [--out dist/pack] [--dry-run]
#
# It stops when an archive differs from the catalog, when the working tree is not clean, when HEAD is
# not the tip of origin/main, or when the tag or the release exists. --dry-run makes the same checks,
# shows what would be published and publishes nothing. The release is not marked as the latest one.
set -euo pipefail

here="$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
root="$(CDPATH= cd -- "$here/../.." && pwd -P)"
TAG=pack-kure-sparse-nano-1
REPOSITORY=crispebble/orbit-mem

stop() {
	echo "publish.sh: $*" >&2
	exit 1
}
usage() {
	echo "usage: publish.sh [--out DIR] [--dry-run]" >&2
	exit 2
}
out="$root/dist/pack" dry=""
while [ $# -gt 0 ]; do
	case "$1" in
	--out)
		[ $# -ge 2 ] || usage
		out=$2
		shift
		;;
	--dry-run) dry=1 ;;
	*) usage ;;
	esac
	shift
done
out="$(CDPATH= cd -- "$out" && pwd -P)" || stop "there is no folder of archives"

list="$(python3 -I "$here/bundle.py" compare --catalog "$root/internal/pack/catalog.json" --out "$out")" || exit 1
files=()
while IFS= read -r file; do files+=("$file"); done <<<"$list"

cd "$root"
status="$(git status --porcelain)" || stop "cannot read the state of the working tree"
[ -z "$status" ] || stop "the working tree is not clean"
git fetch -q origin main || stop "cannot fetch origin/main"
head="$(git rev-parse HEAD)"
[ "$head" = "$(git rev-parse FETCH_HEAD)" ] || stop "HEAD is not the tip of origin/main"

! git rev-parse -q --verify "refs/tags/$TAG" >/dev/null || stop "the tag $TAG already exists here"
remote=0
git ls-remote --exit-code --tags origin "refs/tags/$TAG" >/dev/null || remote=$?
case "$remote" in
0) stop "the tag $TAG already exists on origin" ;;
2) ;; # no such tag
*) stop "cannot read the tags of origin" ;;
esac
# A draft release has no tag yet. Only "release not found" means that there is none: any other failure
# leaves it unknown.
if answer="$(gh release view "$TAG" --repo "$REPOSITORY" 2>&1 >/dev/null)"; then
	stop "the release $TAG already exists. If it is a draft left by an interrupted run, delete it yourself" \
		"and run again: gh release delete $TAG --repo $REPOSITORY"
fi
case "$answer" in
*"release not found"*) ;;
*) stop "cannot tell whether the release $TAG exists: $answer" ;;
esac

notes="The default search model pack of orbit-mem (kure-sparse-nano, version 1), for macOS (Apple silicon),
Linux (arm64, x86-64) and Windows (x86-64). The Windows archive is built but has not been run.
The model is a modified form of nlpai-lab/KURE-Sparse-nano-inference-free (Apache-2.0); each archive
holds the notices and license texts."
command=(gh release create "$TAG" --repo "$REPOSITORY" --target "$head" --latest=false
	--title "orbit-mem search model pack kure-sparse-nano 1" --notes "$notes" "${files[@]}")

if [ -n "$dry" ]; then
	echo "publish.sh: dry run, nothing is published. It would run:"
	printf '%q ' "${command[@]}"
	echo
	exit 0
fi
"${command[@]}"
