#!/bin/sh
# Measures the engine on a small server: 1 CPU and 1 GB for OpenFMR, 2 CPUs and 2 GB for PostgreSQL.
# Takes about a minute and needs Docker and Go. It uses its own database, and deletes it afterwards.
# Usage: bench/run.sh [file for the results]
# Set BENCH_IMAGE to measure an image that is already built.
set -eu
cd "$(dirname "$0")/.."
result=${1:-}
export OPENFMR_PORT=${BENCH_PORT:-18080}
compose() { docker compose -p openfmr-bench -f compose.yaml -f bench/compose.yaml "$@"; }
cleanup() { compose down -v -t 1 >/dev/null 2>&1; }
trap cleanup EXIT INT TERM
cleanup
[ -n "${BENCH_IMAGE:-}" ] || compose build -q
compose up -d 2>/dev/null
go run ./bench -url "http://127.0.0.1:$OPENFMR_PORT" \
	-server "$(compose ps -q openfmr)" -database "$(compose ps -q postgres)" -out "$result"
