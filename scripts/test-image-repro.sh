#!/usr/bin/env bash
# Build image hai lần, không dùng cache, và so digest. Cần builder kiểu docker-container.
set -euo pipefail
cd "$(dirname "$0")/.."
SOURCE_DATE_EPOCH=$(git log -1 --format=%ct)
export SOURCE_DATE_EPOCH
digest() {
	docker buildx build --quiet --no-cache --provenance=false --build-arg VERSION=repro \
		--output type=oci,dest=/dev/null,rewrite-timestamp=true --metadata-file "$1" "${@:2}" . >/dev/null
	grep -o '"containerimage.digest": *"[^"]*"' "$1"
}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
a=$(digest "$tmp/a" "$@")
b=$(digest "$tmp/b" "$@")
echo "$a"
[ "$a" = "$b" ] || { echo "hai lần build ra hai kết quả: $b" >&2; exit 1; }
