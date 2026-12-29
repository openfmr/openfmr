# Several changes in one request

A visit is many records. If the connection breaks in the middle, half a visit is saved. A **transaction** prevents that: everything in it is saved, or nothing.

## Save a visit at once

Put the records into a `Bundle`, and send it to the FHIR address itself, without a type:

```sh
TOKEN=$(curl -s -X POST http://127.0.0.1:8080/dev/token \
  | sed 's/.*"access_token":"\([^"]*\)".*/\1/')

curl -s http://127.0.0.1:8080/demo/fhir \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" -d '{
  "resourceType": "Bundle",
  "type": "transaction",
  "entry": [
    {
      "fullUrl": "urn:uuid:0b5f3a52-6d0e-4a3b-9a39-1f6f0c2f7a01",
      "request": { "method": "POST", "url": "Patient" },
      "resource": { "resourceType": "Patient", "name": [{ "family": "Example", "given": ["Chandra"] }] }
    },
    {
      "fullUrl": "urn:uuid:0b5f3a52-6d0e-4a3b-9a39-1f6f0c2f7a02",
      "request": { "method": "POST", "url": "Encounter" },
      "resource": {
        "resourceType": "Encounter",
        "status": "finished",
        "class": { "system": "http://terminology.hl7.org/CodeSystem/v3-ActCode", "code": "AMB" },
        "subject": { "reference": "urn:uuid:0b5f3a52-6d0e-4a3b-9a39-1f6f0c2f7a01" }
      }
    },
    {
      "request": { "method": "POST", "url": "Observation" },
      "resource": {
        "resourceType": "Observation",
        "status": "final",
        "code": { "coding": [{ "system": "http://loinc.org", "code": "8310-5" }], "text": "Body temperature" },
        "subject": { "reference": "urn:uuid:0b5f3a52-6d0e-4a3b-9a39-1f6f0c2f7a01" },
        "encounter": { "reference": "urn:uuid:0b5f3a52-6d0e-4a3b-9a39-1f6f0c2f7a02" },
        "valueQuantity": { "value": 37.2, "unit": "°C", "system": "http://unitsofmeasure.org", "code": "Cel" }
      }
    }
  ]
}'
```

**How new records refer to each other.** The patient has no id yet. So give each new record a temporary address in `fullUrl`: `urn:uuid:` and a random UUID that your app makes. Use the same address in the `reference` of the others. The server chooses the real ids and puts them in all these places.

The answer has one entry for each of yours, in the same order, with its `status`, its `location` and the saved record.

## What each entry can do

`request` holds what you would send alone:

| `method` and `url` | Does |
|---|---|
| `POST` `Observation` | Creates a record |
| `PUT` `Patient/asha` | Changes it. Add `"ifMatch": "W/\"3\""` so that you don't [overwrite somebody else's change](changes.md) |
| `DELETE` `Observation/hb` | Deletes it. `ifMatch` works here too |
| `GET` `Patient/asha` or `Observation?patient=asha` | Reads or searches |

The order of your entries does not matter. The server deletes first, then saves, and reads last, so a `GET` shows what the same transaction saved.

## When something is wrong

One wrong entry stops everything. You get an [error](changes.md#when-something-is-refused) with the status that this entry alone would have had, and nothing is saved. `expression` says where, such as `Bundle.entry[2].resource.gender`. Entries are counted from 0.

After `503`, or when the connection breaks:

- `503`: nothing was saved. Send it again.
- **No answer:** you can't know. If your app chose the ids and used `PUT`, send it again. Otherwise search first.

## Independent requests: batch

With `"type": "batch"`, each entry stands alone. Some can fail while the others are saved, and the answer is `200` with a `status` for each. Use it to load a screen with one request:

```sh
curl -s http://127.0.0.1:8080/demo/fhir \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" -d '{
  "resourceType": "Bundle",
  "type": "batch",
  "entry": [
    { "request": { "method": "GET", "url": "Patient?name=chandra" } },
    { "request": { "method": "GET", "url": "Encounter?_sort=-date&_count=5" } }
  ]
}'
```

Entries of a batch can't refer to each other by `urn:uuid:`.

## If the patient may exist already

An entry can [find its record by a search](changes.md#find-the-record-by-a-search), with `ifNoneExist` or an address such as `Patient?identifier=1001`. If the patient exists, nothing is created, and all other entries refer to the existing one:

```json
{
  "fullUrl": "urn:uuid:11111111-1111-4111-8111-111111111111",
  "request": { "method": "POST", "url": "Patient", "ifNoneExist": "identifier=http://example.org/mrn|1001" },
  "resource": { "resourceType": "Patient", "identifier": [{ "system": "http://example.org/mrn", "value": "1001" }] }
}
```

A reference can be a search too, such as `"subject": {"reference": "Patient?identifier=http://example.org/mrn|1001"}`. It must find exactly one record.

- The searches see what was saved before the transaction, not what its other entries save. Two entries can't have the same conditions.
- If another request saves a matching record at the same moment, the answer is `503`, and nothing is saved. Send it again.
- Searches in references work only in a `transaction`, not in a `batch`.

## Limits and permissions

- At most 500 entries and 2 MB in one Bundle. For more, [import a file](bulk.md).
- A transaction can change each record only once.
- Every entry needs its own [permission](login.md), and reaches only the [patients that the caller may see](access.md). There is no way around either with a Bundle.
- The audit has a record for the Bundle and one for each entry, with the same request id.
- Not supported yet: `PATCH` inside a Bundle.
