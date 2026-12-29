# OpenFMR

An open-source FHIR R4 server, secure by default. One Go program and PostgreSQL, for any country and any programming language.

> **Early development. Do not use it with real patient data.**

## Try it

You need [Go](https://go.dev/dl/) 1.26 or newer, and Docker.

```sh
go run ./cmd/openfmr dev
```

In another terminal, get a token and save a patient:

```sh
TOKEN=$(curl -s -X POST http://127.0.0.1:8080/dev/token | sed 's/.*"access_token":"\([^"]*\)".*/\1/')

curl -i http://127.0.0.1:8080/demo/fhir/Patient \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" \
  -d '{"resourceType":"Patient","name":[{"family":"Example","given":["Asha"]}]}'
```

The answer includes the new id. Read the patient back at `/demo/fhir/Patient/{id}` with the same token, or search:

```sh
curl "http://127.0.0.1:8080/demo/fhir/Patient?name=exam" -H "Authorization: Bearer $TOKEN"
```

Data stays between runs. To delete it all: `docker rm -f openfmr-dev-postgres && docker volume rm openfmr-dev-data`.

## What works today

- 144 of the 146 FHIR R4 resource types: create, read, update, delete, old versions and history
- Every record is checked against the [official FHIR definitions](docs/guide/validation.md) before it is saved
- [Checking a record without saving it](docs/guide/validation.md#check-without-saving), with `$validate`
- [Search](docs/guide/search.md) for every record type, by the search parameters FHIR defines for it, such as name, identifier, code, date and patient. You can also search by linked records, such as observations by the patient's name, and results can bring linked records with them
- Several tenants in one database, kept apart by the program and again by PostgreSQL
- Login with tokens from any OpenID Connect provider, with SMART on FHIR `system/`, `user/` and `patient/` scopes
- [Limiting users and apps to some patients](docs/guide/access.md). Everything else stays hidden, also from searches, totals and history
- An audit record for every request from an identified caller, saved before the answer is sent
- [Loading FHIR packages](docs/guide/packages.md) with the profiles and code lists of any country, and choosing which ones a tenant uses. Records are not checked against them yet
- Protection against overwriting someone else's change, with `If-Match`

## What does not work yet

- Transactions, import and export
- Checks against national profiles and code systems such as SNOMED CT and LOINC
- Subscriptions
- Managing access to patients over the API, or by care team or department. Today it takes a command and a list of patients
- Requiring `If-Match` on every update
- Audit retention and backup tools

**Before the first release** we will publish a benchmark against other FHIR servers that anyone can run again, covering create, read, update, delete, import, search and export. Until then we make no speed claims.

## Run it on a server

Settings are environment variables. OpenFMR needs PostgreSQL 16 or newer.

| Variable | Used by | Meaning |
|---|---|---|
| `OPENFMR_DATABASE_URL` | `serve`, first `migrate` | Database address for the role `openfmr_app` |
| `OPENFMR_OWNER_DATABASE_URL` | `migrate`, `tenant`, `access`, `package` | Database address for the role `openfmr_owner` |
| `OPENFMR_ADMIN_DATABASE_URL` | first `migrate` only | PostgreSQL superuser; creates the two roles and the database |
| `OPENFMR_PUBLIC_URL` | `serve`, `migrate` | The address clients use, such as `https://fhir.example.org` |
| `OPENFMR_LISTEN` | `serve` | Where to listen; `127.0.0.1:8080` if not set |

```sh
openfmr migrate
openfmr tenant create -slug clinic -name "City Clinic"
openfmr tenant add-issuer -slug clinic -issuer https://login.example.org -audience openfmr
openfmr serve
```

- Users of a new login server reach **no patients** until you [say which](docs/guide/access.md). If they may all see every patient, add `-users all` to the third command.
- Give `serve` only `OPENFMR_DATABASE_URL`, never the owner or superuser address.
- The server speaks plain HTTP, so put a reverse proxy with HTTPS in front of it. Audit records then show the proxy's address as the source.
- For every update: stop the server, run `openfmr migrate`, then start the new version. Migrating may index existing records again for search.
- Run `openfmr migrate` at least once a year, because it also prepares the monthly audit tables.
- `/livez` and `/readyz` are for health checks.

## Develop

`scripts/test.sh` runs every test against PostgreSQL 16 and 18. New to Go? Start with the [guide to the code](docs/guide/code-tour.md). The reasons behind the storage are in the [design document](docs/design/0001-storage-and-tenancy.md).
