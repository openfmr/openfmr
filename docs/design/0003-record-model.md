# 0003: How records are held in memory

- **Status:** Built. The engine holds records as `map[string]any`
- **Date:** 2026-12-29
- **Question:** Should the engine hold FHIR records in a typed form instead of `map[string]any`, to be faster and lighter?

## Decision

**Keep `map[string]any` for now.** The typed form is better by itself, but reading and writing JSON is such a small part of a request that nobody would notice. The time is better spent on sending fewer messages to PostgreSQL.

## What was measured

A typed form was built and tested in `internal/fhir/record_test.go`: a value with a kind, its text and a list of named members. It gives exactly the same output. Part of its speed comes from a faster JSON reader, so that reader was also tested with maps.

For a laboratory result of 674 bytes:

| | Map, as today | Map with the faster reader | Typed |
|---|--:|--:|--:|
| Read | 15.9 µs | 8.0 µs | 6.3 µs |
| Look at every element | 1.1 µs | | 0.2 µs |
| Write | 9.5 µs | | 5.2 µs |
| Memory while in use | 5.2 kB | 5.3 kB | 3.7 kB |

Then whole requests were profiled with a real database. Checking, search values and writing JSON together were **about 6% of the engine's own work for a create**. Reading results again to find their patients was about 11% for a search. The engine's own work is itself the smaller part, because most of the time goes into waiting for PostgreSQL.

So the typed form would save a few percent of the engine's CPU, and 1.5 kB for each record being worked on, when the whole engine uses 33 MB. The price would be rewriting the validator, FHIRPath, search and storage, about 3,000 lines that protect patient data, and a JSON reader of our own that has to be as strict as the one in Go.

One Go struct for each FHIR type was not built. It has the same small gain at best, adds much more code, and profiles and extensions need a flexible form anyway.

## Types still protect the code

The engine is written in Go, so its own code is typed. Records are checked against FHIR's definitions, where every element has a type, before anything else uses them.

## When to look again

- Reading, checking and writing records reach 25% of the engine's CPU, for example after there are fewer messages to PostgreSQL.
- Bulk import works, because it handles many records with little waiting.

Run the comparison with `go test -run xxx -bench Record ./internal/fhir`, and profile requests as described in `internal/server/bench_test.go`.
