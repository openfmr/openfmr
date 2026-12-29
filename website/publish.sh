#!/bin/sh
# Builds openfmr.org and uploads it. Publish only what is merged to main.
# It needs the key in .keys, unlocked with: ssh-add .keys/openfmr
# Usage: website/publish.sh
set -eu
cd "$(dirname "$0")/.."
git fetch -q origin main
[ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] && [ -z "$(git status --porcelain)" ] ||
	{ echo "switch to an up-to-date main without changes first" >&2; exit 1; }
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
(cd website/build && go run . "$out")
# The page that links to everything goes last. The host's own files are left alone.
mv "$out/index.html" "$out.index"
{
	echo "cd public_html"
	echo "put -r $out/* ."
	echo "put $out.index index.html"
	echo "chmod 644 index.html"
} | sftp -q -o BatchMode=yes -o IdentitiesOnly=yes -i .keys/openfmr -b - openfmro@openfmr.org >/dev/null
rm "$out.index"
echo "published https://openfmr.org"
