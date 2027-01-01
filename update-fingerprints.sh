#!/bin/sh
# Brings pkg/maxclient/fingerprints.json up to date with PyMax's file: its eight newest builds of the
# Android app. Needs curl and jq. Prints the newest version before and after.
set -eu
URL=${1:-https://raw.githubusercontent.com/MaxApiTeam/PyMax/main/src/pymax/_data/apk_fingerprints.json}
FILE=$(dirname "$0")/pkg/maxclient/fingerprints.json
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
new=$tmp/new.json

curl -fsSL --max-time 60 --retry 3 -o "$tmp/pymax.json" "$URL"
# Everything is checked, as it comes from another project: versions are numbers, hashes are SHA-256
jq '
  def hash: if type == "string" and test("\\A[0-9a-f]{64}\\z") then . else error("invalid hash") end;
  [to_entries[] | {
    app_version: (.key | if test("\\A[0-9]{1,5}(\\.[0-9]{1,5}){1,3}\\z") then . else error("invalid version") end),
    build_number: (.value.build_number | if type == "number" and . > 0 and . == floor then . else error("invalid build number") end),
    certificate_meta_sha256: (.value.certificate_meta_sha256 | hash),
    dex_meta_sha256: (.value.dex_meta_sha256 | hash),
    so_meta_sha256: (.value.so_meta_sha256 | {"arm64-v8a", "armeabi-v7a", "x86", "x86_64"} | map_values(hash))
  }] | sort_by(-.build_number) | .[:8] | if length == 8 then . else error("too few versions") end
' "$tmp/pymax.json" > "$new"

echo "before: $(jq -r '.[0] | "\(.app_version) (build \(.build_number))"' "$FILE")"
echo "after: $(jq -r '.[0] | "\(.app_version) (build \(.build_number))"' "$new")"
cat "$new" > "$FILE"
