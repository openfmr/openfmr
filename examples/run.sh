#!/bin/sh
# Runs the examples in containers and checks that every language gets the same answers.
# Start the server first, with "docker compose up -d". Usage: examples/run.sh [python java ...]
set -eu
cd "$(dirname "$0")"
server=$(docker compose -f ../compose.yaml ps -q openfmr)
[ -n "$server" ] || { echo "start the server first: docker compose up -d" >&2; exit 1; }
port=${OPENFMR_PORT:-8080}
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT

run() { # folder, image, command
	folder=$1 image=$2
	shift 2
	# The example shares the server's network, so 127.0.0.1 is the server, as on your own computer.
	docker run --rm --network "container:$server" -v "$PWD/$folder:/app:ro" -w /app \
		-e "FHIR_URL=http://127.0.0.1:$port/demo/fhir" -e "TOKEN_URL=http://127.0.0.1:$port/dev/token" \
		--entrypoint "$1" "$image" $2 $3 >"$out/$folder" 2>"$out/$folder.errors" || true
}
start() {
	case $1 in
	curl) run curl alpine/curl:latest sh app.sh "" ;;
	python) run python python:3.13-alpine python app.py "" ;;
	javascript) run javascript node:24-alpine node app.mjs "" ;;
	java) run java eclipse-temurin:21-jdk-alpine java App.java "" ;;
	csharp) run csharp mcr.microsoft.com/dotnet/sdk:10.0-alpine dotnet run app.cs ;;
	php) run php php:8.4-cli-alpine php app.php "" ;;
	go) run go golang:1.27.5-alpine go run main.go ;;
	*) echo "there is no example for $1" >"$out/$1.errors" ;;
	esac
}

[ $# -gt 0 ] || set -- curl python javascript java csharp php go
for language; do start "$language" & done
wait
failed=0
for language; do
	if cmp -s "$out/$language" expected.txt; then
		echo "ok      $language"
	else
		echo "FAILED  $language"
		cat "$out/$language" "$out/$language.errors" 2>/dev/null || true
		failed=1
	fi
done
exit $failed
