# Build a patient visit

A patient comes to a clinic with a fever. You will register them, record the visit, and read everything back, as a clinic app does. It takes about 15 minutes. [Start the server](start.md) first.

| Step | What happens in the clinic | Record |
|---|---|---|
| 1 | The receptionist registers the patient | `Patient` |
| 2 | The doctor starts the visit | `Practitioner`, `Encounter` |
| 3 | The nurse asks about allergies and measures | `AllergyIntolerance`, `Observation` |
| 4 | The doctor makes a diagnosis and prescribes | `Condition`, `MedicationRequest` |
| 5 | The visit ends | `Encounter`, changed |
| 6 | Next time, somebody opens the file | Search |

## Prepare the terminal

This makes a short command, `fhir`, so that the steps show only what matters:

```sh
TOKEN=$(curl -s -X POST http://127.0.0.1:8080/dev/token \
  | sed 's/.*"access_token":"\([^"]*\)".*/\1/')

fhir() { # method, address, then more curl options
  curl -sS -X "$1" "http://127.0.0.1:8080/demo/fhir/$2" \
    -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" "${@:3}"
  echo
}
```

The steps use `PUT` with ids that are easy to read, such as `asha`. A real app usually uses `POST` and lets the server choose.

## 1. Register the patient

First look whether they are already there, by the number on their card:

```sh
fhir GET "Patient?identifier=https://clinic.example.org/card|1001"
```

The answer has no `entry`, so nobody was found. Save them:

```sh
fhir PUT Patient/asha -d '{
  "resourceType": "Patient",
  "id": "asha",
  "identifier": [{ "system": "https://clinic.example.org/card", "value": "1001" }],
  "name": [{ "family": "Example", "given": ["Asha"] }],
  "gender": "female",
  "birthDate": "1984-05-06",
  "telecom": [{ "system": "phone", "value": "+000 555 0100" }]
}'
```

`identifier` is for numbers from the real world, such as a card or a national id. `system` says whose number it is. The `id` is only for the server.

## 2. Start the visit

The doctor is saved once, and used in many visits:

```sh
fhir PUT Practitioner/dr-rai -d '{
  "resourceType": "Practitioner",
  "id": "dr-rai",
  "name": [{ "family": "Rai", "given": ["Maya"] }]
}'

fhir PUT Encounter/visit-1 -d '{
  "resourceType": "Encounter",
  "id": "visit-1",
  "status": "in-progress",
  "class": { "system": "http://terminology.hl7.org/CodeSystem/v3-ActCode", "code": "AMB", "display": "ambulatory" },
  "subject": { "reference": "Patient/asha" },
  "participant": [{ "individual": { "reference": "Practitioner/dr-rai" } }],
  "period": { "start": "2026-03-02T10:00:00Z" }
}'
```

`in-progress` means that the visit is going on. `AMB` means that the patient does not stay overnight.

## 3. Allergies and measurements

```sh
fhir PUT AllergyIntolerance/asha-penicillin -d '{
  "resourceType": "AllergyIntolerance",
  "id": "asha-penicillin",
  "clinicalStatus": { "coding": [{ "system": "http://terminology.hl7.org/CodeSystem/allergyintolerance-clinical", "code": "active" }] },
  "criticality": "high",
  "code": { "text": "Penicillin" },
  "patient": { "reference": "Patient/asha" }
}'

fhir PUT Observation/visit-1-temperature -d '{
  "resourceType": "Observation",
  "id": "visit-1-temperature",
  "status": "final",
  "code": { "coding": [{ "system": "http://loinc.org", "code": "8310-5" }], "text": "Body temperature" },
  "subject": { "reference": "Patient/asha" },
  "encounter": { "reference": "Encounter/visit-1" },
  "effectiveDateTime": "2026-03-02T10:05:00Z",
  "valueQuantity": { "value": 38.4, "unit": "°C", "system": "http://unitsofmeasure.org", "code": "Cel" }
}'
```

Blood pressure is one measurement with two numbers, so they go into one Observation, as its `component`:

```sh
fhir PUT Observation/visit-1-pressure -d '{
  "resourceType": "Observation",
  "id": "visit-1-pressure",
  "status": "final",
  "code": { "coding": [{ "system": "http://loinc.org", "code": "85354-9" }], "text": "Blood pressure" },
  "subject": { "reference": "Patient/asha" },
  "encounter": { "reference": "Encounter/visit-1" },
  "effectiveDateTime": "2026-03-02T10:06:00Z",
  "component": [
    { "code": { "coding": [{ "system": "http://loinc.org", "code": "8480-6" }], "text": "Systolic" },
      "valueQuantity": { "value": 124, "unit": "mmHg", "system": "http://unitsofmeasure.org", "code": "mm[Hg]" } },
    { "code": { "coding": [{ "system": "http://loinc.org", "code": "8462-4" }], "text": "Diastolic" },
      "valueQuantity": { "value": 82, "unit": "mmHg", "system": "http://unitsofmeasure.org", "code": "mm[Hg]" } }
  ]
}'
```

## 4. Diagnosis and prescription

Before prescribing, an app should show the allergies:

```sh
fhir GET "AllergyIntolerance?patient=asha"
```

OpenFMR stores allergies and prescriptions. **It does not warn when they don't fit together.** That is the task of your app.

```sh
fhir PUT Condition/visit-1-throat -d '{
  "resourceType": "Condition",
  "id": "visit-1-throat",
  "clinicalStatus": { "coding": [{ "system": "http://terminology.hl7.org/CodeSystem/condition-clinical", "code": "active" }] },
  "code": { "coding": [{ "system": "http://hl7.org/fhir/sid/icd-10", "code": "J02.9" }], "text": "Sore throat" },
  "subject": { "reference": "Patient/asha" },
  "encounter": { "reference": "Encounter/visit-1" }
}'

fhir PUT MedicationRequest/visit-1-paracetamol -d '{
  "resourceType": "MedicationRequest",
  "id": "visit-1-paracetamol",
  "status": "active",
  "intent": "order",
  "medicationCodeableConcept": { "text": "Paracetamol 500 mg tablet" },
  "subject": { "reference": "Patient/asha" },
  "encounter": { "reference": "Encounter/visit-1" },
  "authoredOn": "2026-03-02T10:15:00Z",
  "requester": { "reference": "Practitioner/dr-rai" },
  "dosageInstruction": [{ "text": "1 tablet, 3 times a day, for 3 days" }]
}'
```

## 5. End the visit

A change sends the **whole** record again. `If-Match` says which version you read, so that you can't overwrite what somebody else changed meanwhile:

```sh
fhir PUT Encounter/visit-1 -H 'If-Match: W/"1"' -d '{
  "resourceType": "Encounter",
  "id": "visit-1",
  "status": "finished",
  "class": { "system": "http://terminology.hl7.org/CodeSystem/v3-ActCode", "code": "AMB", "display": "ambulatory" },
  "subject": { "reference": "Patient/asha" },
  "participant": [{ "individual": { "reference": "Practitioner/dr-rai" } }],
  "period": { "start": "2026-03-02T10:00:00Z", "end": "2026-03-02T10:20:00Z" }
}'
```

The answer has `"versionId":"2"`. Send it once more, and you get the error `412`, because version 1 is no longer the current one. [More about safe changes](changes.md).

## 6. Open the file again

The whole visit, with the patient, in **one** request:

```sh
fhir GET "Encounter?_id=visit-1&_include=Encounter:subject&_revinclude=Observation:encounter&_revinclude=Condition:encounter&_revinclude=MedicationRequest:encounter"
```

- `_include` adds records that the visit points to: the patient.
- `_revinclude` adds records that point to the visit: measurements, diagnosis and prescription.
- In the answer, `search.mode` is `match` for the visit and `include` for the others.

More questions that a clinic asks:

```sh
# All visits of this patient, newest first
fhir GET "Encounter?patient=asha&_sort=-date"

# Every patient with a temperature above 38 °C in March 2026
fhir GET "Observation?code-value-quantity=http://loinc.org|8310-5\$gt38&date=2026-03&_include=Observation:subject"

# Everybody whom Dr Rai saw
fhir GET "Encounter?participant:Practitioner.name=rai&_include=Encounter:subject"
```

**Or get the whole file at once**, with everything that belongs to the patient and the practitioners, organisations and places it refers to:

```sh
fhir GET "Patient/asha/\$everything"
```

- Follow the `next` link until there is none. A page has 20 records, or up to 100 with `_count`, and also those that they refer to. One of these can be on several pages.
- `_type=Condition,Observation` gives only these types. `start=2026-01-01` and `end=2026-03-31` choose by the date of care, and also give records without a date. `_since` gives what changed since a time.
- It holds only what the token allows and what [the caller may see](access.md). If the token doesn't allow some types, a warning in the answer says so.

## The same in Python

This saves a visit and reads it back. It needs only Python 3, with nothing to install:

```python
import json, urllib.request

BASE = "http://127.0.0.1:8080"
login = urllib.request.Request(BASE + "/dev/token", method="POST")
TOKEN = json.load(urllib.request.urlopen(login))["access_token"]

def fhir(method, path, record=None):
    request = urllib.request.Request(
        f"{BASE}/demo/fhir/{path}",
        data=json.dumps(record).encode() if record else None,
        headers={"Authorization": f"Bearer {TOKEN}", "Content-Type": "application/fhir+json"},
        method=method)
    return json.load(urllib.request.urlopen(request))

patient = fhir("POST", "Patient", {"resourceType": "Patient", "name": [{"family": "Example", "given": ["Bao"]}]})
who = {"reference": "Patient/" + patient["id"]}

visit = fhir("POST", "Encounter", {
    "resourceType": "Encounter", "status": "in-progress", "subject": who,
    "class": {"system": "http://terminology.hl7.org/CodeSystem/v3-ActCode", "code": "AMB"}})

fhir("POST", "Observation", {
    "resourceType": "Observation", "status": "final", "subject": who,
    "encounter": {"reference": "Encounter/" + visit["id"]},
    "code": {"coding": [{"system": "http://loinc.org", "code": "8310-5"}], "text": "Body temperature"},
    "valueQuantity": {"value": 37.1, "unit": "°C", "system": "http://unitsofmeasure.org", "code": "Cel"}})

found = fhir("GET", f"Encounter?_id={visit['id']}&_revinclude=Observation:encounter")
for entry in found["entry"]:
    print(entry["search"]["mode"], entry["resource"]["resourceType"])
```

It prints `match Encounter` and `include Observation`.

## What to know before you build an app on this

- **Keep the token on your server**, never in a browser or phone app that others can read. The engine also does not answer browsers on other websites directly.
- **A visit is several saves.** If the third one fails, the first two are already stored. Save what belongs together [in one request](transactions.md) instead: then all of it is saved, or nothing.
- **Give each person only what they need.** Next: [Login and permissions](login.md)
