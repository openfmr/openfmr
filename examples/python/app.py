"""OpenFMR from Python, with nothing to install."""
import json
import os
import urllib.error
import urllib.parse
import urllib.request
import uuid

FHIR = os.environ.get("FHIR_URL", "http://127.0.0.1:8080/demo/fhir")
LOGIN = os.environ.get("TOKEN_URL", "http://127.0.0.1:8080/dev/token")

with urllib.request.urlopen(urllib.request.Request(LOGIN, method="POST")) as answer:
    TOKEN = json.load(answer)["access_token"]


def call(method, path, record=None, version=None):
    """Sends one request. Returns the status and the record in the answer."""
    headers = {"Authorization": f"Bearer {TOKEN}", "Content-Type": "application/fhir+json"}
    if version:
        # Says which version you read, so that you can't overwrite someone else's change.
        headers["If-Match"] = f'W/"{version}"'
    body = json.dumps(record).encode() if record else None
    request = urllib.request.Request(f"{FHIR}/{path}", body, headers, method=method)
    try:
        with urllib.request.urlopen(request) as answer:
            return answer.status, json.load(answer)
    except urllib.error.HTTPError as error:
        return error.code, json.load(error)  # an OperationOutcome that says what is wrong


number = str(uuid.uuid4())
_, patient = call("POST", "Patient", {
    "resourceType": "Patient",
    "identifier": [{"system": "https://example.org/ids", "value": number}],
    "name": [{"family": "Example", "given": ["Asha"]}],
})
print("Saved a patient: version", patient["meta"]["versionId"])

query = urllib.parse.urlencode({"identifier": f"https://example.org/ids|{number}"})
_, found = call("GET", f"Patient?{query}")
print("Searched by identifier: found", len(found.get("entry", [])))

patient["active"] = True
_, updated = call("PUT", f"Patient/{patient['id']}", patient, version=1)
print("Updated the patient: version", updated["meta"]["versionId"])

status, _ = call("PUT", f"Patient/{patient['id']}", patient, version=1)
print("Tried to overwrite with an old version: refused with", status)

_, outcome = call("POST", "Patient", {"resourceType": "Patient", "gender": "F"})
print("Sent a mistake:", outcome["issue"][0]["diagnostics"])
