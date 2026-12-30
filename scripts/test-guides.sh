#!/bin/sh
# Runs the commands in the guides, so that nobody follows one that does not work.
# Start an empty server first, with "docker compose up -d". Blocks marked "sh skip" are left out.
set -eu
cd "$(dirname "$0")/.."
port=${OPENFMR_PORT:-8080}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
block() { awk -v start="^\`\`\`$1\$" '$0 ~ start {on=1; next} /^```/ {on=0} on' "docs/guide/$2.md" | sed "s/127\.0\.0\.1:8080/127.0.0.1:$port/g"; }

failed=0
for guide in start visit changes transactions login backup bulk manage notify xml; do
	block sh $guide >"$work/$guide.sh"
	block python $guide >"$work/$guide.py"
	[ -s "$work/$guide.sh" ] || { echo "FAILED  $guide has no commands"; failed=1; continue; }
	if bash -eu "$work/$guide.sh" >"$work/out" 2>&1 &&
		{ [ ! -s "$work/$guide.py" ] || python3 "$work/$guide.py" >>"$work/out" 2>&1; } &&
		! grep -q '"severity":"error"\|<severity value="error"\|^curl:' "$work/out"; then
		echo "ok      $guide"
	else
		echo "FAILED  $guide"
		cat "$work/out"
		failed=1
	fi
	[ -z "${SHOW:-}" ] || cat "$work/out"
done
exit $failed
