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

## See earlier versions

Changing or deleting never removes the old version.

```sh
TOKEN=$(curl -s -X POST http://127.0.0.1:8080/dev/token \
  | sed 's/.*"access_token":"\([^"]*\)".*/\1/')
FHIR=http://127.0.0.1:8080/demo/fhir

curl -s -X PUT $FHIR/Patient/bela \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" \
  -d '{"resourceType":"Patient","id":"bela","name":[{"family":"Exampel"}]}'
curl -s -X PUT $FHIR/Patient/bela -H 'If-Match: W/"1"' \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" \
  -d '{"resourceType":"Patient","id":"bela","name":[{"family":"Example"}]}'

curl -s $FHIR/Patient/bela/_history   -H "Authorization: Bearer $TOKEN"   # all versions, newest first
curl -s $FHIR/Patient/bela/_history/1 -H "Authorization: Bearer $TOKEN"   # the first one
```

History shows 20 versions on a page, or up to 50 with `_count`.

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
| `412` | Somebody else changed it first | Read it again first |
| `413` | Larger than 2 MB | No |
| `422` | The record breaks a FHIR rule, or refers to a patient that does not exist | No, correct it |
| `500` | Something is wrong on the server | No. Report it, with the request id |
| `503` | The server is busy, or a search takes too long | Yes, after the seconds in `Retry-After` if it is there. Give a slow search more conditions |

Every answer has the header `X-Request-Id`. Write it into your own log. The server's log and audit use the same id. **Never log tokens or records.**

## Sending again without saving twice

If the connection breaks, you may not know whether a `POST` was saved. Sending it again could create a second record. To avoid this, let your app make the id, for example a UUID, and use `PUT /Observation/{id}`. Repeating it only adds a version. Callers who are [limited to some patients](access.md) can't choose ids, so they should search first.

## All requests and answers

[Requests and answers](samples.md) shows an example of each.
