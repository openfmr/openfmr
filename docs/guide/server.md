# Run it on a server

This is for the person who installs and looks after OpenFMR.

> **Before real patients:** No outside security review and no large load test has been done yet. Have your installation tested first, and see [what is ready](scope.md).

## What you need

- OpenFMR: the container image `ghcr.io/openfmr/openfmr:v0.1.0-alpha.1`, for Intel, AMD and ARM. Or build the program with Go: `go build ./cmd/openfmr`
- PostgreSQL 16 or newer
- A login server that follows [OpenID Connect](login.md)
- A web server in front that adds HTTPS, such as Caddy, nginx or Traefik

## Settings

All of them are environment variables.

| Variable | Used by | Meaning |
|---|---|---|
| `OPENFMR_DATABASE_URL` | `serve`, first `migrate` | Database address for the role `openfmr_app` |
| `OPENFMR_OWNER_DATABASE_URL` | `migrate`, `tenant`, `access`, `team`, `emergency`, `package`, `audit`, `admin` | Database address for the role `openfmr_owner` |
| `OPENFMR_ADMIN_DATABASE_URL` | first `migrate` only | PostgreSQL superuser; creates the two roles and the database |
| `OPENFMR_PUBLIC_URL` | `serve`, `migrate`, `tenant export`, `tenant restore` | The address that clients use, such as `https://fhir.example.org` |
| `OPENFMR_LISTEN` | `serve` | Where to listen; `127.0.0.1:8080` if not set |
| `OPENFMR_ADMIN_ISSUER`, `OPENFMR_ADMIN_AUDIENCE`, `OPENFMR_ADMIN_LISTEN` | `admin` | The login and address of the [management API](manage.md) |
| `OPENFMR_TERMINOLOGY_URL`, `OPENFMR_TERMINOLOGY_TOKEN` | `serve` | A [terminology server](terminology.md), if you have one, and a token if it needs one |

You choose the two passwords. Write them into the addresses, and the first `migrate` creates the roles with them:

```sh skip
export OPENFMR_ADMIN_DATABASE_URL='postgres://postgres:ADMIN-PASSWORD@db.example.org/postgres'
export OPENFMR_OWNER_DATABASE_URL='postgres://openfmr_owner:OWNER-PASSWORD@db.example.org/openfmr'
export OPENFMR_DATABASE_URL='postgres://openfmr_app:APP-PASSWORD@db.example.org/openfmr'
export OPENFMR_PUBLIC_URL='https://fhir.example.org'
```

## Install

```sh skip
openfmr migrate
openfmr tenant create -slug clinic -name "City Clinic"
openfmr tenant add-issuer -slug clinic -issuer https://login.example.org -audience openfmr
openfmr serve
```

With the container image, `openfmr` stands for this. The names without a value are passed on from your settings:

```sh skip
docker run --rm -e OPENFMR_DATABASE_URL -e OPENFMR_OWNER_DATABASE_URL -e OPENFMR_ADMIN_DATABASE_URL -e OPENFMR_PUBLIC_URL \
  ghcr.io/openfmr/openfmr:v0.1.0-alpha.1 migrate
```

`serve` needs only two of them. It also has to listen outside the container:

```sh skip
docker run -d --name openfmr --restart unless-stopped -p 127.0.0.1:8080:8080 \
  -e OPENFMR_DATABASE_URL -e OPENFMR_PUBLIC_URL -e OPENFMR_LISTEN=:8080 \
  ghcr.io/openfmr/openfmr:v0.1.0-alpha.1 serve
```

Clients then use `https://fhir.example.org/clinic/fhir`.

- If dates in your records can come without a time zone, add yours to the first `tenant` command, such as `-timezone Asia/Kathmandu`. It can't be changed later.
- A **tenant** is an organisation whose data nobody else may see. The departments of one hospital are not tenants.
- Users of a new login server reach **no patients** until you [say which](access.md). If they may all see every patient, add `-users all` to the third command.
- If you use [notifications](notify.md), `serve` connects to the addresses of the receivers. Let it out to those only.
- Give `serve` only `OPENFMR_DATABASE_URL`, never the address of the owner or superuser. It refuses to start with a role that could get past the protection between tenants.
- OpenFMR itself speaks plain HTTP. **Never open its port to a network without HTTPS in front.** Audit records show the address of that web server as the source.

## Update

1. Make a [backup](backup.md) of the database.
2. Stop the server.
3. Run `openfmr migrate` with the new version. It may index existing records again for search.
4. Start the new version.

An older version refuses to start with a newer database. To go back, restore the backup.

## Look after it

- **Every day,** make a [backup](backup.md). If you chose how long to keep the audit, also run `openfmr audit clean`.
- **Once a year at least,** run `openfmr migrate`, because it also prepares the monthly audit tables.
- **Health checks:** `/livez` says that the program runs, and `/readyz` that it reaches the database.
- **Logs** are lines of JSON on standard error. They contain no tokens and no records.
- **The audit** is in the database tables `audit_event` and `audit_patient`. It says who looked at which patient, so protect it like the records.

OpenFMR itself needs little: [our test](../benchmark.md) ran it with 1 CPU, and it used at most 33 MB of memory. Plan the server for PostgreSQL.
