# 0005: Search parameters from packages

- **Status:** Built. How to use it is in the [guide](../guide/packages.md#search-by-what-a-package-defines)
- **Date:** 2026-12-29
- **Scope:** Letting an organisation search by values that FHIR itself defines no search for, such as an extension of its country

## The problem

FHIR has no search for the district of a patient, because the district is an extension. National packages define it, as a `SearchParameter`. HAPI FHIR, Aidbox and Medplum can use these.

## Decision

**An organisation can search by what its packages define, without a restart and without stopping.** Nobody writes search parameters over the FHIR API: whoever may edit clinical records must not decide what gets indexed.

- **What FHIR defines stays as it is.** Packages repeat many of these parameters. For a type that has one with the same name, the package's is left out, so a package can't change what an existing search means.
- If several packages have the same one, the choice is the same as for profiles: a package that the organisation chose, then the newest.
- They never decide who sees what. Which patients a record belongs to follows only from FHIR's own definitions.

## How it works

`tenant_search_param` has what each tenant gets from its packages. The numbers come from the same sequence as those in `search_param`, and the values are in the same index tables. So all queries, and all checks of access, work without a second path.

| Status | Meaning |
|---|---|
| `new` | From now on, records are saved with it |
| `preparing` | The records from before are being indexed |
| `ready` | It can be used |
| `unsupported` | OpenFMR can't use it, and says why |
| `failed` | A saved record has a value that can't be indexed |
| `removed` | No package has it any more, and its values are being deleted |

**A search never gives half an answer.** Until a parameter is `ready`, using it is an error, also in a link, an `_include` or a condition for creating a record.

**The server prepares them in the background:**

1. Every transaction reads which parameters the tenant has, in the same trip to the database as its access. This also takes a shared lock on the table until it ends.
2. After a change, the server looks at who holds that lock and waits until they have all ended. Now nobody can still save a record without the new parameter. This is how PostgreSQL makes an index without blocking, too.
3. It indexes the saved records, 100 in each transaction, and keeps how far it is. It can be stopped at any time, and several servers can run.

| Detail | Why |
|---|---|
| It gives up waiting for a locked record after half a second, and comes back later | If it and a request waited for each other, PostgreSQL would stop one of them after a second. It must not be the request |
| A definition that is the same in a newer package keeps its values | Otherwise every update of a package would index everything again |
| A search that was understood before a change is refused in a later transaction | It would find nothing, and "create if it doesn't exist" would then make a duplicate |
| A record with a value that can't be indexed is refused with `422` | As for FHIR's own parameters. Otherwise it would be missing from searches |
| If such a record was saved before, the parameter fails | One bad value must not stop the others, or an update of OpenFMR |
| `/metadata` lists them only with a valid token, unless the organisation [shows them to everyone](../guide/packages.md#show-it-to-everyone) | It is public, and must not show who uses which package |
| The index tables no longer refer to `search_param` | Their numbers now come from two tables |

## Not supported

`composite` and `special` parameters, those for all types at once (`Resource`), those for `phonetic` or `nearby` values, and expressions with functions that OpenFMR doesn't have. They are listed with the reason.

## Alternatives considered

| Option | Why not |
|---|---|
| Indexing during `openfmr migrate`, as for FHIR's own | The server would have to stop whenever one organisation adds a package |
| Indexing as part of `openfmr package use` | It needs the address that clients use, can take long, and must go on after it was stopped |
| Reading the values from the JSON during the search | Simple, but it reads every record |
| `POST SearchParameter` | Anybody who may write records could make the server index everything |
