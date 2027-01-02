#!/bin/sh
# Dừng nếu còn câu lệnh Go nào chưa bài thử nào chạy tới.
#   go test -coverpkg=./... -coverprofile=cover.out ./... && scripts/check-coverage.sh cover.out
# internal/testdb chỉ được bài thử dùng, không nằm trong phần mềm, nên không tính.
set -eu
t=$(mktemp)
trap 'rm -f "$t"' EXIT
grep -v '/internal/testdb/' "$1" >"$t"
[ "$(wc -l <"$t")" -gt 1 ] || { echo "file độ phủ trống: $1" >&2; exit 1; }
go tool cover -func="$t" | awk '
	$1 == "total:" { total = $NF; next }
	$NF != "100.0%" { print "chưa đủ:", $0; bad++ }
	END { print "độ phủ Go:", total; exit (bad > 0 || total != "100.0%") }'
