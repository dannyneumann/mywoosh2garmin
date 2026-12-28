#!/usr/bin/env bash
# Runs all tests with the race detector and fails if the combined statement
# coverage is below the threshold (default 90). The Fyne desktop GUI (root
# package), the FIT inspect tool and the test fakes are not counted.
set -euo pipefail
cd "$(dirname "$0")/.."

threshold="${1:-90}"
profile="${COVERPROFILE:-coverage.out}"
pkgs=(. ./internal/syncer ./internal/fitfix ./garmin ./mywhoosh)

go test -race -covermode=atomic -coverprofile="$profile" "${pkgs[@]}"

total="$(go tool cover -func="$profile" | awk '/^total:/ { sub("%", "", $3); print $3 }')"
echo "Gesamtabdeckung: ${total}% (Schwelle ${threshold}%)"
awk -v t="$total" -v min="$threshold" 'BEGIN { exit !(t + 0 >= min + 0) }' || {
  echo "FEHLER: Abdeckung ${total}% liegt unter ${threshold}%" >&2
  exit 1
}
