#!/bin/sh
# Runs every test against real PostgreSQL 16 and 18, using temporary containers.
# Usage: scripts/test.sh [extra "go test" options]
set -eu
cd "$(dirname "$0")/.."

for version in 16 18; do
	name="openfmr-test-$version-$$"
	# Nothing here has to survive a power cut, so PostgreSQL need not wait for the disk.
	docker run -d --rm --name "$name" -e POSTGRES_PASSWORD=test -p 127.0.0.1::5432 "postgres:$version-alpine" -c fsync=off >/dev/null
	trap 'docker rm -fv "$name" >/dev/null 2>&1' EXIT INT TERM
	# During first start PostgreSQL does not listen on TCP, so this waits for the real start.
	until docker exec "$name" pg_isready -q -U postgres -h 127.0.0.1; do sleep 1; done
	address=$(docker port "$name" 5432/tcp | head -n 1)
	echo "== PostgreSQL $version"
	OPENFMR_TEST_ADMIN_URL="postgres://postgres:test@$address/postgres" go test -count=1 "$@" ./...
	docker rm -fv "$name" >/dev/null
done
