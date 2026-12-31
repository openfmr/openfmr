# OpenFMR

An open-source FHIR R4 server, secure by default. One Go program and PostgreSQL, for any country and any programming language.

> **Before you use it with real patient data:** No outside security review and no large load test has been done yet. [What is ready and what is not](docs/guide/scope.md).

## Try it

You need only [Docker](https://docs.docker.com/get-started/get-docker/).

```sh
git clone https://github.com/openfmr/openfmr.git
cd openfmr
docker compose up
```

The first time takes a few minutes. When it says `listening`, get a token in another terminal and save a patient:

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

Data stays between runs. To delete it all: `docker compose down -v`. If port 8080 is in use, choose another with `OPENFMR_PORT=8090 docker compose up`.

## Use it from your language

It is plain HTTP and JSON, so nothing of ours needs to be installed. The same small app is here in [curl](examples/curl/app.sh), [Python](examples/python/app.py), [JavaScript](examples/javascript/app.mjs), [Java](examples/java/App.java), [C#](examples/csharp/app.cs), [PHP](examples/php/app.php) and [Go](examples/go/main.go): it logs in, saves, searches, updates safely and handles a mistake. Every change to OpenFMR is tested against all of them.

The [API](api/README.md) has samples of requests and answers, and a file that tools can turn into typed code.

## What works today

- 144 of the 146 FHIR R4 resource types: create, read, update, delete, old versions and history
- Every record is checked against the [official FHIR definitions](docs/guide/validation.md) before it is saved
- [Checking a record without saving it](docs/guide/validation.md#check-without-saving), with `$validate`. Each problem has a code for programs, and its line
- [XML as well as JSON](docs/guide/xml.md)
- [Search](docs/guide/search.md) for every record type, by the search parameters FHIR defines for it, such as name, identifier, code, date and patient. You can also search by linked records, such as observations by the patient's name, and results can bring linked records with them
- Several tenants in one database, kept apart by the program and again by PostgreSQL
- Login with tokens from any OpenID Connect provider, with SMART on FHIR `system/`, `user/` and `patient/` scopes
- [Limiting users and apps to some patients](docs/guide/access.md), or a ward to the patients who are there now. Everything else stays hidden, also from searches, totals and history
- [A way in for an emergency](docs/guide/access.md#in-an-emergency), if you allow it: one patient, for a reason, for a few hours, and marked for review
- An audit record for every request from an identified caller, saved before the answer is sent
- [Loading FHIR packages](docs/guide/packages.md) with the profiles and code lists of any country, and [checking records against them](docs/guide/validation.md#national-profiles)
- [Searching by what a package defines](docs/guide/packages.md#search-by-what-a-package-defines), such as an extension of your country, without stopping the server
- [Export and restore of one tenant](docs/guide/backup.md), with every version, access rule and audit record, and a choice of how long to keep the audit
- [Import and export of many records](docs/guide/bulk.md) as NDJSON files. The export follows the FHIR Bulk Data standard
- [Managing tenants, login servers and access over an API](docs/guide/manage.md) that runs apart from the FHIR server, with every change in the audit
- [Telling your program when a record changes](docs/guide/notify.md), with signed messages that have ids but no health data
- [Checking codes](docs/guide/terminology.md) from SNOMED CT, LOINC or ICD, after you load their files or connect a terminology server of your choice, such as our own [OpenFMR Terminology](https://github.com/openfmr/openfmr-terminology)
- [Create only if it doesn't exist, change only a part](docs/guide/changes.md), and change or delete by a search, without creating duplicates
- The whole file of a patient in one request, with [`$everything`](docs/guide/visit.md#6-open-the-file-again)
- Protection against overwriting someone else's change, with `If-Match`

## What comes next

Load tests, an outside security review, and then version 1.0. [What is ready, what comes next, and what we leave out](docs/guide/scope.md) says more.

**Before the first release** we will publish a benchmark against other FHIR servers that anyone can run again, covering create, read, update, delete, import, search and export. Until then we make no speed claims.

## Guides

They are on [openfmr.org/guide](https://openfmr.org/guide/), and here in [docs/guide](docs/guide):

- **Begin:** [start](docs/guide/start.md), [how records fit together](docs/guide/records.md), [build a patient visit](docs/guide/visit.md)
- **Build your app:** [search](docs/guide/search.md), [changes and errors](docs/guide/changes.md), [several changes in one request](docs/guide/transactions.md), [moving many records](docs/guide/bulk.md), [validation](docs/guide/validation.md)
- **Protect it:** [login and permissions](docs/guide/login.md), [who sees which patients](docs/guide/access.md)
- **Run it:** [on a server](docs/guide/server.md), [managing organisations](docs/guide/manage.md), [notifications](docs/guide/notify.md), [backup and restore](docs/guide/backup.md), [FHIR packages](docs/guide/packages.md)

## Develop

With [Go](https://go.dev/dl/) 1.26 or newer, `go run ./cmd/openfmr dev` starts your changed code, with a database of its own in Docker. `scripts/test.sh` runs every test against PostgreSQL 16 and 18, and `bench/run.sh` [measures speed and memory](docs/benchmark.md).

Read [AGENTS.md](AGENTS.md) before you change something; it is for people too. New to Go? Start with the [guide to the code](docs/guide/code-tour.md). The reasons behind the design are in [docs/design](docs/design): [storage and tenants](docs/design/0001-storage-and-tenancy.md), [engine and products](docs/design/0002-engine-and-products.md), and [how records are held in memory](docs/design/0003-record-model.md).
