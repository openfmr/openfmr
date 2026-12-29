# The API

**Everything an application needs is here, over plain HTTP and JSON.** No product may use anything else, such as the engine's database or Go code.

- **Records, search, history, transactions and `$validate`** follow [FHIR R4](https://hl7.org/fhir/R4/http.html), so existing FHIR libraries work. Each server lists what it can do at `/{tenant}/fhir/metadata`. Our limits are in the guides on [search](../docs/guide/search.md), [transactions](../docs/guide/transactions.md) and [validation](../docs/guide/validation.md).
- **Many records at once**: `$export` follows the FHIR Bulk Data standard. `POST $import` is our own, because FHIR has none. It takes the same files and answers with a FHIR `Parameters` resource. Both are explained in the [guide](../docs/guide/bulk.md).
- **Managing organisations, logins and access** is an API of its own, in [admin.openapi.json](admin.openapi.json). `internal/admin/admin_test.go` tests it, and the [guide](../docs/guide/manage.md) explains it.
- **Everything else** is in [openapi.json](openapi.json). Tools for most languages can turn it into typed code.
- **[samples.json](samples.json)** shows requests and their answers, to run in order on an empty tenant. An answer can hold more than the sample shows. You can test your own program against them before a server exists.

Both files are tested against the real server by `internal/server/contract_test.go`, so they can't become wrong unnoticed.

## Changing it

1. Change these files first, in a pull request of their own, when other people will build on the feature. Mark samples of a feature that does not work yet with `"planned": true`; the test skips those.
2. Adding is fine. Removing or changing something that clients use needs a new version and a line in the release notes.
