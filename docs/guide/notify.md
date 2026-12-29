# Being told when a record changes

A program that needs to know about changes, such as a laboratory system or a dashboard, doesn't have to ask again and again. OpenFMR sends it a short message when a record is created, changed or deleted. This is often called a webhook.

**The message never has the record itself**, only its type, its id and the new version. Your program then reads the record with a token of its own, so the usual [rules for who sees what](access.md) apply.

## Switch it on

An administrator does this with the [management API](manage.md). On the practice server:

```sh
ADMIN=$(curl -s -X POST http://127.0.0.1:8080/dev/token -d scope=openfmr.manage \
  | sed 's/.*"access_token":"\([^"]*\)".*/\1/')

curl -s http://127.0.0.1:8080/admin/v1/tenants/demo/webhooks -H "Authorization: Bearer $ADMIN" \
  -d '{"name":"dashboard","url":"http://127.0.0.1:9000/","types":["Patient","Observation"]}'
```

The answer has a `secret`. **Save it now: it is not shown again.** Your program needs it to check that a message is really from this server.

- Without `types`, you hear about every type.
- The address must use `https`. Only the practice server also accepts others.
- The practice server runs in Docker, where `127.0.0.1` is the container. To reach a program on your own computer with Docker Desktop, write `http://host.docker.internal:9000/`.

## What arrives

A `POST` with JSON, usually within a second:

```json
{
  "type": "records.changed",
  "timestamp": "2026-01-15T09:30:00Z",
  "data": {
    "tenant": "demo",
    "webhook": "dashboard",
    "changes": [
      {"resourceType": "Patient", "id": "p1", "versionId": "2", "deleted": false, "lastUpdated": "2026-01-15T09:29:59.8Z"}
    ]
  }
}
```

One message has up to 100 changes. Answer with any status from `200` to `299`, **within 15 seconds**. If there is much to do, answer first and work afterwards.

## Check the signature

Anyone who knows your address could send you something. So check each message, with a library from [Standard Webhooks](https://www.standardwebhooks.com) or a few lines of your own. This is a complete receiver in Python:

```python skip
import base64, hashlib, hmac, json, os, time
from http.server import BaseHTTPRequestHandler, HTTPServer

secret = base64.b64decode(os.environ["WEBHOOK_SECRET"].removeprefix("whsec_"))

class Receiver(BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        sent = self.headers["webhook-timestamp"]
        signed = f'{self.headers["webhook-id"]}.{sent}.'.encode() + body
        right = "v1," + base64.b64encode(hmac.new(secret, signed, hashlib.sha256).digest()).decode()
        ok = hmac.compare_digest(right, self.headers["webhook-signature"]) and abs(time.time() - int(sent)) < 300
        self.send_response(204 if ok else 401)
        self.end_headers()
        if ok:
            for change in json.loads(body)["data"]["changes"]:
                print(change["resourceType"], change["id"], "version", change["versionId"])

HTTPServer(("127.0.0.1", 9000), Receiver).serve_forever()
```

## What you can rely on

- **No change is lost.** It is noted in the same step that saves the record. If your program can't be reached, the server tries again after 10 seconds, then waits longer each time, up to an hour, for three days.
- **A change can arrive twice**, for example when your answer got lost. Do nothing if you have that version already.
- **The order can differ** after a failure. A higher `versionId` is always newer.
- Undone requests and refused records send nothing.

## See how it is going

```sh
curl -s http://127.0.0.1:8080/admin/v1/tenants/demo/webhooks -H "Authorization: Bearer $ADMIN"
```

`waiting` is how many changes were not delivered yet, `failed` how many the server gave up on, and `lastError` why. After you have repaired your program, send them all again:

```sh
curl -s -X POST http://127.0.0.1:8080/admin/v1/tenants/demo/webhooks/dashboard/retry -H "Authorization: Bearer $ADMIN"
```

What was given up is deleted 30 days after the change. `PATCH` with `{"active":false}` stops the messages, and changes made meanwhile are not sent later. `DELETE` removes it:

```sh
curl -s -X DELETE http://127.0.0.1:8080/admin/v1/tenants/demo/webhooks/dashboard -H "Authorization: Bearer $ADMIN"
```

## Before you use it

- **The receiver learns the ids of all patients of the organisation that change**, whatever it may read. Only choose receivers that may know this.
- The server connects to the address you enter, so let it out only to where it must go, with your firewall.
- Every message is in the audit, with the patients whose own record it names, and so is every change to a webhook.
- FHIR's own `Subscription` records are not supported, and saving one is refused.
- [An export of one organisation](backup.md) does not have its webhooks. Add them again after a restore.
