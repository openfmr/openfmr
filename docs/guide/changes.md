# Change records safely, and handle errors

## Don't overwrite somebody else's change

Two people open the same patient. Both change something and save. Without protection, the second one silently undoes the first.

1. **Read** the record. The answer has the header `ETag: W/"3"`, which is its version. It is also in `meta.versionId`.
2. **Change** it in your app. Keep everything that you don't know, because a `PUT` replaces the whole record.
3. **Save** it with the header `If-Match: W/"3"`.

| Answer | Meaning | What your app should do |
|---|---|---|
| `200` | Saved, as version 4 | Go on with the record in the answer |
| `412` | Somebody changed it after you read it | Read it again, show what is new, and let the user decide |

`If-Match` is not required today, but **always send it**. It works for `DELETE` too.

## Change only a part

`PATCH` changes some fields and leaves the rest, so your app doesn't have to send the whole record. The body is a [JSON Patch](https://jsonpatch.com), a list of steps:

```sh
TOKEN=$(curl -s -X POST http://127.0.0.1:8080/dev/token \
  | sed 's/.*"access_token":"\([^"]*\)".*/\1/')
FHIR=http://127.0.0.1:8080/demo/fhir

curl -s -X PUT $FHIR/Patient/chandra \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" \
  -d '{"resourceType":"Patient","id":"chandra","name":[{"family":"Example"}]}'
curl -s -X PATCH $FHIR/Patient/chandra \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json-patch+json" \
  -d '[{"op":"test","path":"/name/0/family","value":"Example"},{"op":"add","path":"/active","value":true}]'
```

- The steps are `add`, `remove`, `replace`, `move`, `copy` and `test`. All of them are done, or none.
- `test` stops with `422` if the value is not what you expect. Use it before you change item 0 of a list, because somebody may have changed the order.
- The result is checked like any other record. FHIR allows no empty lists, so to remove the last name, remove `/name` and not `/name/0`.
- Without `If-Match`, a change by somebody else at the same moment is kept, and your steps are applied to it.
- It needs the permissions to read and to update.

## Find the record by a search

Often your app knows a patient's number, but not the id on this server. Then give a search instead of the id:

```sh
curl -s -X POST $FHIR/Patient -H "If-None-Exist: identifier=http://example.org/mrn|1001" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" \
  -d '{"resourceType":"Patient","identifier":[{"system":"http://example.org/mrn","value":"1001"}]}'
```

| Request | No match | One match |
|---|---|---|
| `POST Patient` with `If-None-Exist: identifier=...` | Creates it: `201` | Saves nothing, and answers with the one that exists: `200` |
| `PUT Patient?identifier=...` | Creates it: `201` | Changes it: `200` |
| `PATCH Patient?identifier=...` | `404` | Changes it: `200` |
| `DELETE Patient?identifier=...` | `204` | Deletes it: `204` |

- **If several records match, nothing is changed** and the answer is `412`. A misspelled or missing condition is refused with `400`.
- Requests with the same conditions wait for each other, so sending the first one twice at the same moment creates one patient. **Always write the conditions in the same way**, with the `system`. A plain `POST` does not look at all.
- It needs the permission to search too. It only finds [records that you may see](access.md), so a caller with a list of patients gets no hint that somebody else's patient has this number.

## See earlier versions

Changing or deleting never removes the old version.

```sh
curl -s -X PUT $FHIR/Patient/bela \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" \
  -d '{"resourceType":"Patient","id":"bela","name":[{"family":"Exampel"}]}'
curl -s -X PUT $FHIR/Patient/bela -H 'If-Match: W/"1"' \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" \
  -d '{"resourceType":"Patient","id":"bela","name":[{"family":"Example"}]}'

curl -s $FHIR/Patient/bela/_history   -H "Authorization: Bearer $TOKEN"   # all versions, newest first
curl -s $FHIR/Patient/bela/_history/1 -H "Authorization: Bearer $TOKEN"   # the first one
```

`GET /Observation/_history` shows the changes of all records of a type, newest first. It needs the permission to search. For callers who are limited to some patients it can be slow when there are many records of others, so use `_since`.

- History shows 20 versions on a page, or up to 50 with `_count`. Follow the `next` link for more.
- `_since=2026-01-31T10:00:00Z` shows only what was saved since then.
- To keep another program up to date, let the server [tell it about each change](notify.md). If you ask again and again with `_since` instead, go back a minute each time: a change that takes long to save can appear a little late.

## When something is refused

Errors come as an `OperationOutcome`. It can list several problems:

```json
{
  "resourceType": "OperationOutcome",
  "issue": [{
    "severity": "error",
    "code": "invalid",
    "diagnostics": "Patient.gender must be one of: male, female, other, unknown",
    "expression": ["Patient.gender"]
  }]
}
```

- `diagnostics` is a sentence for people, in English.
- `expression` says where in the record. Use it to mark the right field in your form.
- The text never repeats the value you sent, because it may be about a patient.

| Status | Meaning | Send it again? |
|---|---|---|
| `400` | The request can't be understood, such as a misspelled search parameter | No, correct it |
| `401` | No token, or it is no longer valid | Yes, with a new token |
| `403` | The token does not allow this | No |
| `404` | There is no such record, or you may not see it. The answer is the same on purpose | No |
| `410` | The record was deleted. Its history is still there | No |
| `412` | Somebody else changed it first, or a search in the address matches several records | Read it again first |
| `413` | Larger than 2 MB | No |
| `422` | The record breaks a FHIR rule, or refers to a patient that does not exist | No, correct it |
| `500` | Something is wrong on the server | No. Report it, with the request id |
| `503` | The server is busy, or a search takes too long | Yes, after the seconds in `Retry-After` if it is there. Give a slow search more conditions |

Every answer has the header `X-Request-Id`. Write it into your own log. The server's log and audit use the same id. **Never log tokens or records.**

## Sending again without saving twice

If the connection breaks, you may not know whether a `POST` was saved. Sending it again could create a second record. To avoid this, use `If-None-Exist` with an `identifier` that your app gives to each record. Or let your app make the id, for example a UUID, and use `PUT /Observation/{id}`. Repeating it only adds a version. Callers who are [limited to some patients](access.md) can't choose ids, but can use `If-None-Exist`.

## All requests and answers

[Requests and answers](samples.md) shows an example of each.
