# Working on this repo

For AI agents and people. OpenFMR is a generic FHIR R4 server for every country and every programming language. This repo holds **the engine only**: one Go program and PostgreSQL.

## Rules

1. **No products here.** Screens, apps and connectors go in repos of their own and use only the [HTTP API](api/README.md). All of it is open source in the `openfmr` organisation. The engine is shown on openfmr.org, from `website` here, and the applications on openfmr.com, which has its files elsewhere. See [design 0002](docs/design/0002-engine-and-products.md).
2. **No country in the code.** National rules come from FHIR packages and settings. Test with several countries.
3. **No SDK needed.** Anything the engine can do must work with plain HTTP and JSON.
4. **Speed never comes from skipping access checks, audit or validation.** Make no speed claim without a measurement that others can repeat.
5. **Never put patient data or tokens in logs or error messages.** Use made-up data only.
6. The [rules for the code](docs/guide/code-tour.md#rules-to-keep) keep tenants and patients apart. Read them before you touch `internal/store` or `internal/server`.

## Commands

| | |
|---|---|
| `docker compose up` | Start everything for development |
| `scripts/test.sh` | All tests, on PostgreSQL 16 and 18. `go test ./...` alone skips the database tests |
| `examples/run.sh` | Check the examples in all languages. Start the server first |
| `scripts/test-guides.sh` | Run the commands in the guides. Start an empty server first |
| `bench/run.sh` | Measure speed and memory |
| `gofmt -l . && go vet ./...` | Must print nothing |

## Who owns which files

Take one task, on one branch, in one `git worktree`. Work in parallel only when the files don't overlap.

| Area | Files |
|---|---|
| Checking records | `internal/fhir`, `internal/packages` |
| Search | `internal/search`, `internal/store/search*.go` |
| Saving, access, audit | the rest of `internal/store` |
| Login | `internal/auth`, `internal/devlogin` |
| API contract | `api` |
| Examples and guides | `examples`, `docs/guide`, `README.md` |

**Shared files:** `internal/server/route.go`, `server.go`, `metadata.go`, and `internal/database/migrations`. One person or agent, the integrator, merges changes to these one at a time and gives out migration numbers. Never edit a migration that has been released.

If you need a change in someone else's area, open an issue. Don't work around it.

## Before you call a task done

- [ ] `scripts/test.sh` passes, with tests for the new behaviour. If it finds records, that includes a case in `access_test.go`.
- [ ] `api` is right, and was merged first if others build on it.
- [ ] The guide is updated, and its commands run in `scripts/test-guides.sh`. What was missing moves up in `docs/guide/scope.md`.
- [ ] `bench/run.sh` is not clearly worse than [the last results](docs/benchmark.md), or the pull request says why.
- [ ] `README.md` and `website` claim only what works.
- [ ] Someone other than the author reviewed it. The maintainer approves merges to `main` and releases.
