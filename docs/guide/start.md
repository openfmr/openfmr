# Start here

In ten minutes you will have your own FHIR server, with one patient saved and found again. You need only [Docker](https://docs.docker.com/get-started/get-docker/) and a terminal. On Windows, use the terminal of [WSL](https://learn.microsoft.com/windows/wsl/install).

> **Use made-up data only.** This is a practice server, and anyone on your computer can log in.

## 1. Start the server

```sh skip
git clone https://github.com/openfmr/openfmr.git
cd openfmr
docker compose up
```

The first time takes a few minutes. It is ready when it says `listening`. Leave this terminal open, and use a second one for the rest.

You now have:

| | |
|---|---|
| A FHIR server | `http://127.0.0.1:8080/demo/fhir` |
| A practice organisation, called a **tenant** | `demo`, which is why the address contains it |
| A practice login | Gives a token to anyone on your computer. A real server uses [your own login](login.md) |

## 2. Get a token

Every request must say who is asking. A **token** does that. This one works for 8 hours:

```sh
TOKEN=$(curl -s -X POST http://127.0.0.1:8080/dev/token \
  | sed 's/.*"access_token":"\([^"]*\)".*/\1/')
```

If you open a new terminal or restart the server, do this again.

## 3. Save a patient

```sh
curl -i http://127.0.0.1:8080/demo/fhir/Patient \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/fhir+json" \
  -d '{"resourceType":"Patient","name":[{"family":"Example","given":["Asha"]}],"birthDate":"1984-05-06"}'
```

The answer starts with `201 Created`. The record comes back with an `id`, which the server chose, and `"versionId":"1"`.

## 4. Find the patient again

```sh
curl "http://127.0.0.1:8080/demo/fhir/Patient?name=exam" -H "Authorization: Bearer $TOKEN"
```

`name=exam` finds names that start with "exam". The answer is a list, which FHIR calls a **Bundle**, with your patient in `entry`.

## If something goes wrong

| You see | Do this |
|---|---|
| `port is already allocated` | Choose another port: `OPENFMR_PORT=8090 docker compose up`, and use it in the addresses |
| `401` and "a valid access token is required" | Get a new token, as in step 2 |
| `422` | The record breaks a FHIR rule. The answer says which, and where |
| `Connection refused` | The server is not ready yet, or has stopped. Look at the first terminal |

To stop, press Ctrl+C. Your data stays. To delete it all: `docker compose down -v`

## Where to go next

1. [How records fit together](records.md), if FHIR is new to you
2. [Build a patient visit](visit.md), a complete example from registration to prescription
3. The same small app in [Python, JavaScript, Java, C#, PHP, Go and curl](../../examples)
