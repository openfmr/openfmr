# A guide to the code

For developers who are new to Go. Read the code alongside it, starting with one request.

## Where things are

| Folder | What it does |
|---|---|
| `cmd/openfmr` | The commands: `admin`, `dev`, `migrate`, `tenant`, `access`, `audit`, `package`, `serve`, `version` |
| `internal/server` | Turns HTTP requests into actions, and results into answers |
| `internal/admin` | The [management API](manage.md). Runs as a program of its own |
| `internal/notify` | Sends [notifications](notify.md) from the queue in the database |
| `internal/codelist` | Reads [code systems](terminology.md#load-a-code-system-yourself) from the files of their publishers |
| `internal/terminology` | Asks a [terminology server](terminology.md) about codes |
| `internal/auth` | Checks tokens and what they allow |
| `internal/fhir` | Reads and writes FHIR JSON and XML, and checks records against the official definitions |
| `internal/packages` | Reads [FHIR packages](packages.md), the files with national profiles and code lists |
| `internal/search` | Knows the search parameters: reads their values from a record, and understands a search request |
| `internal/store` | Reads and writes tenant data. The only package that does |
| `internal/database` | Creates roles, tables and tenants. Never used while serving |
| `internal/devlogin` | The login server for `openfmr dev` |

Go does not let other projects import anything inside `internal`, so we can change it freely.

## Follow one request

A client updates a patient with `PUT /clinic/fhir/Patient/123`.

1. `serveFHIR` in `internal/server/server.go` receives it and gives it a request id.
2. `Authenticate` in `internal/auth/auth.go` reads which login server the token names, checks that this tenant trusts it, and only then checks the signature. The result says who is calling and for which tenant.
3. `handle` works out the action with `route`, checks the scope with `Can`, and reads the body.
4. `InTenant` in `internal/store/store.go` opens a database transaction for that one tenant, and `findAccess` in `access.go` works out [which patients the caller may reach](access.md).
5. `update` calls `Tx.Update` in `internal/store/resource.go`, which checks that the caller may see the record, locks it, compares versions, and saves the new one.
6. The audit record is saved **in the same transaction**. If that fails, the update is undone.
7. Only after the transaction is saved is the answer sent.

A Bundle of several requests goes to `internal/server/bundle.go`. It runs the same steps for each entry, with the same permission checks and an audit record of its own.

An export or import of [many records](bulk.md) goes to `internal/server/bulk.go`. These don't fit into one transaction. An import saves its lines in groups, and an export reads its files in parts, after saving the audit record.

## Follow one search

`GET /clinic/fhir/Observation?patient=123&code=http://loinc.org|718-7` starts the same way. Then:

1. `search.Parse` in `internal/search/query.go` turns the text into conditions. Anything it does not know is an error.
2. `newBuilder` in `internal/store/searchsql.go` turns the conditions into SQL. Values are always sent separately, never written into the SQL. Conditions on linked records are in `searchlink.go`, which looks those records up first.
3. `page` in `internal/store/search.go` reads one page, plus one record to see whether there is another page.
4. The audit record names every patient on the page.

The values a search looks at are saved with each record by `index.go`. The official search parameters are in `internal/search/parameters.txt`, which `internal/fhir/generate` makes. The choices that are ours, such as each type's main date, are in `internal/search/param.go`. `openfmr migrate` then indexes the existing records. If you change how values are read from a record, raise `extractorVersion` in the same file.

## Where the FHIR rules come from

`internal/fhir/definitions.txt` lists every FHIR type, element, code list and rule. The program in `internal/fhir/generate` makes it from HL7's files, so never edit it by hand. `definitions.go` reads it when the program starts, `validate.go` checks records with it, and `fhirpath.go` runs the rules, which are written in FHIR's own small language, FHIRPath.

National profiles come from packages in the database. `profile.go` checks a record against them. `internal/store/definition.go` finds the definitions that the tenant uses, and keeps them in memory for all tenants, up to a limit.

## Go ideas you will meet

**Errors are values.** There are no exceptions. A function returns an error and the caller decides what to do:

```go
record, err := tx.Read(ctx, "Patient", id)
if err != nil {
	return nil, err
}
```

`errors.Is(err, store.ErrNotFound)` asks which error it was. `fmt.Errorf("...: %w", err)` adds context and keeps the original.

**`ctx` is the request's lifetime.** It is the first argument of anything that waits. When the client disconnects, it is cancelled and database queries stop.

**`defer` runs when the function ends**, whatever happens. It is how things get closed.

**Capital letters mean public.** `Tenant.Slug` can be used from other packages, `Tenant.id` cannot. That is why code outside `store` can't invent a tenant.

**`any` means a value of any type.** FHIR JSON is held as `map[string]any`. Numbers are `json.Number`, which is text, because `float64` would turn `1.50` into `1.5`.

## Rules to keep

- Never add a way to reach tenant data without `InTenant`.
- Every query that finds records must leave out those the caller may not see. In a search, add `b.access(...)` for every resource type the query touches; elsewhere use `find`, or `current` and `owns` in `access.go`. Add the case to `access_test.go` in `internal/server`.
- A record the caller may not see must give the same answer as one that does not exist.
- Never save or show anything outside the transaction that holds its audit record.
- Never put patient data or tokens in logs or error messages.
- Never edit a migration that has been released. Add a new file.
- A new table with a `tenant_id` needs row-level security. A test fails if you forget, and asks you to add an example row.

## Everyday commands

```sh
docker compose up --build    # start everything
go run ./cmd/openfmr dev     # the same without building an image; it has a database of its own
examples/run.sh              # the examples in every language, after docker compose up
bench/run.sh                 # speed and memory
scripts/test.sh              # all tests, on both PostgreSQL versions
scripts/test.sh -run Audit   # only tests with Audit in the name
gofmt -w .                   # format the code
go vet ./...                 # find common mistakes
```

Running `go test ./...` on its own **skips** the database tests.
