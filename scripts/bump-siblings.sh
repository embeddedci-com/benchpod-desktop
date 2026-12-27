#!/bin/sh
# Pins benchpod-ui in ci/siblings.txt, the commit CI and the release build against.
#
#   scripts/bump-siblings.sh            pin the head of benchpod-ui's main
#   scripts/bump-siblings.sh <commit>   pin this commit (all 40 characters)
#   scripts/bump-siblings.sh --check    compare the local ../benchpod-ui with the pin
#   scripts/bump-siblings.sh --behind   say whether benchpod-ui's main is at another commit than the pin
#
# Look at the changes it links to, run `make test`, then commit ci/siblings.txt.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
pins=${SIBLINGS_FILE:-$root/ci/siblings.txt}
line=$(grep '^benchpod-ui ' "$pins")
repo=$(echo "$line" | cut -d' ' -f2)
pinned=$(echo "$line" | cut -d' ' -f3)
url=${BENCHPOD_UI_URL:-https://github.com/$repo}

main_head() {
	head=$(git ls-remote "$url" refs/heads/main | cut -f1)
	[ -n "$head" ] || { echo "cannot read main of $url" >&2; exit 1; }
	echo "$head"
}

case "${1:-}" in
--check)
	have=$(git -C "$root/../benchpod-ui" rev-parse HEAD 2>/dev/null || echo missing)
	if [ "$have" = "$pinned" ]; then echo "benchpod-ui: at the pin $pinned"; exit 0; fi
	echo "benchpod-ui: local $have, pinned $pinned"
	exit 1
	;;
--behind)
	new=$(main_head)
	if [ "$new" = "$pinned" ]; then echo "benchpod-ui: the pin is the head of main"; exit 0; fi
	echo "benchpod-ui: main is at another commit than the pin: https://github.com/$repo/compare/$pinned...$new"
	exit 0
	;;
"") new=$(main_head) ;;
*) new=$1 ;;
esac

echo "$new" | grep -Eq '^[0-9a-f]{40}$' || { echo "$new is not a full commit" >&2; exit 1; }
if [ "$new" = "$pinned" ]; then echo "benchpod-ui: unchanged at $pinned"; exit 0; fi
tmp=$(mktemp)
sed "s|^benchpod-ui .*|benchpod-ui $repo $new|" "$pins" > "$tmp"
cat "$tmp" > "$pins"
rm -f "$tmp"
echo "benchpod-ui: https://github.com/$repo/compare/$pinned...$new"
echo "updated $pins; run make test, then commit it"
