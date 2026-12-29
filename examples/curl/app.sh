#!/bin/sh
# OpenFMR with curl only. In real use, read the JSON with a tool such as jq.
set -eu
fhir=${FHIR_URL:-http://127.0.0.1:8080/demo/fhir}
login=${TOKEN_URL:-http://127.0.0.1:8080/dev/token}

token=$(curl -sSf -X POST "$login" | sed 's/.*"access_token":"\([^"]*\)".*/\1/')

# Sends a request: call METHOD PATH [curl options]. Prints the headers, then the body.
call() {
	method=$1 path=$2
	shift 2
	curl -sSi -X "$method" "$fhir/$path" -H "Authorization: Bearer $token" -H "Content-Type: application/fhir+json" "$@"
}
version() { sed -n 's/^[Ee][Tt]ag: W\/"\([0-9]*\)".*/\1/p'; }

number=$(date +%s)-$$
patient='"resourceType":"Patient","identifier":[{"system":"https://example.org/ids","value":"'$number'"}],"name":[{"family":"Example","given":["Asha"]}]'

answer=$(call POST Patient -d "{$patient}")
id=$(echo "$answer" | sed -n 's/^Location: .*\/Patient\/\([^/]*\)\/.*/\1/p')
echo "Saved a patient: version $(echo "$answer" | version)"

answer=$(call GET "Patient?identifier=https://example.org/ids%7C$number")
echo "Searched by identifier: found $(echo "$answer" | grep -o '"fullUrl"' | wc -l | tr -d ' ')"

# If-Match says which version you read, so that you can't overwrite someone else's change.
answer=$(call PUT "Patient/$id" -H 'If-Match: W/"1"' -d "{\"id\":\"$id\",\"active\":true,$patient}")
echo "Updated the patient: version $(echo "$answer" | version)"

answer=$(call PUT "Patient/$id" -H 'If-Match: W/"1"' -d "{\"id\":\"$id\",\"active\":false,$patient}")
echo "Tried to overwrite with an old version: refused with $(echo "$answer" | sed -n '1s/^[^ ]* \([0-9]*\).*/\1/p')"

answer=$(call POST Patient -d '{"resourceType":"Patient","gender":"F"}')
echo "Sent a mistake: $(echo "$answer" | sed -n 's/.*"diagnostics":"\([^"]*\)".*/\1/p')"
