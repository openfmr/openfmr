# 0001: Storage and tenancy

- **Status:** Draft, for review
- **Date:** 2026-12-24
- **Scope:** How OpenFMR stores FHIR R4 resources in PostgreSQL, and how it keeps tenants apart

These choices come first because they are the hardest to change once real data exists.

## Decisions

1. **One PostgreSQL database is the only required dependency.** No separate search engine, queue or cache.
2. **Tenants share tables.** Every tenant-owned row carries a `tenant_id`, and PostgreSQL row-level security (RLS) enforces it even if our own query forgets to.
3. **Every version of a resource is an immutable row.** A separate `resource` row holds a copy of the current version, so reads and searches fetch one row.
4. **The most common searches use columns on that row; every other search uses typed index tables.** Both are filled in the same transaction as the write, so search is never stale.
5. **No audit record, no access.** The audit record commits before the response is sent.

## Usable from any language

The engine must serve every application, whatever it is written in.

- **The standard FHIR REST API is the product.** Everything an application needs is available over HTTP. No feature may depend on our own SDK.
- **Existing FHIR clients must work unchanged**, whether in Java, Python, .NET, Go, Swift or JavaScript. Any client library we publish is a thin convenience.
- **No Node.js to install, run or build the server.** It ships as one Go binary and a container image.
- **The admin console is HTML rendered by the Go server** and embedded in the binary, with JavaScript only where a page truly needs it.
- **Setup uses the `openfmr` command**, not an npm package.

## Usable in any country

The engine contains no country-specific rules. Each deployment or tenant supplies its own through configuration or standard FHIR packages.

| Varies by country | How it is supplied |
|---|---|
| National profiles and required fields | FHIR Implementation Guide packages |
| Patient and facility identifiers | FHIR `identifier.system` values; no national ID format is built in |
| Code systems | External terminology server |
| Audit and record retention, erasure rules | Settings per tenant, with no legal default assumed |
| Data residency | The operator chooses where the database runs; a tenant can have its own |
| Time zone | Setting per tenant |
| Languages and scripts | Unicode throughout; search must be tested with several scripts |

Dates in the API are always Gregorian, as FHIR requires. Applications can display local calendars.

OpenFMR provides the controls, but **each operator is responsible for meeting its own country's laws**.

## Goals and non-goals

**Goals:** no cross-tenant access, no lost updates, complete history, search that is correct immediately after a write, common searches that are fast without tuning, and a schema that a small team can understand.

**Not covered here:** the login server, profile validation, terminology, subscriptions and bulk export. The schema leaves room for them. Only FHIR R4 is supported at first.

## Tenancy

### What a tenant is

A tenant is an organisation that must never see another's data by accident: a hospital group, a programme, or a customer of a hosted service.

A tenant is **not** a department or a single clinic within a group. Those are `Organization` and `Location` resources inside one tenant, controlled by access policies. Making each clinic a tenant would stop it sharing patients with its sister clinics.

There are no cross-tenant queries in the FHIR API.

### How a request gets its tenant

Each tenant has its own FHIR base URL: `https://host/{tenant-slug}/fhir`.

1. Read the slug from the URL and look up the tenant.
2. Validate the token's signature, expiry, audience and issuer.
3. Check that this **issuer is registered for this tenant**. A tenant claim in a token is never enough by itself, because another tenant's issuer could write any claim it likes.
4. Open a database transaction and set the tenant for that transaction only.
5. Run the request, write the audit record, commit, then respond.

The tenant is set with `set_config('app.tenant_id', $1, true)`. The final `true` limits it to the transaction, so a pooled connection cannot carry one tenant's setting into another's request.

### Three layers of protection

| Layer | Protects against |
|---|---|
| Go data layer: queries can only run through a function that requires a tenant | Ordinary coding mistakes |
| RLS policies on every tenant table | A query that forgets its tenant filter |
| `tenant_id` in every primary and foreign key | A row that points to another tenant's data |

If no tenant is set, RLS returns no rows and rejects inserts. It fails closed.

**Limits of RLS:** superusers and roles with `BYPASSRLS` ignore it, and an attacker who can run arbitrary SQL can set a different tenant. RLS is a safety net for mistakes; parameterised queries are still essential.

### Database roles

| Role | Used by | Rights |
|---|---|---|
| `openfmr_owner` | Migrations and legal erasure | Owns the tables; still subject to RLS because of `FORCE` |
| `openfmr_app` | The running server | Only the grants below; cannot change history or audit rows |
| Backup role | Backups | Needs `BYPASSRLS`, otherwise a dump is refused or incomplete |

The server must **refuse to start** if its role is a superuser, has `BYPASSRLS`, or owns the tables. One-command setup creates the separate roles automatically.

### Alternatives considered

| Option | Why not the default |
|---|---|
| Database per tenant | Strongest isolation, but migrations, connections and backups multiply with every tenant |
| Schema per tenant | Same migration burden, with weaker isolation than separate databases |
| Shared tables without RLS | One missing `WHERE` clause becomes a data breach |

A tenant with strict residency or isolation needs can later be placed in its own database using this same schema. The cost of sharing is that restoring **one** tenant from backup needs a dedicated export tool. That tool is required before the first pilot.

## Schema

The SQL below is the reference for the first migration.

```sql
CREATE TABLE tenant (
    tenant_id   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    slug        text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
    name        text NOT NULL,
    timezone    text NOT NULL DEFAULT 'UTC',
    status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended')),
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- Which token issuers may grant access to which tenant.
CREATE TABLE tenant_issuer (
    tenant_id   uuid NOT NULL REFERENCES tenant,
    issuer      text NOT NULL,
    audience    text NOT NULL,
    PRIMARY KEY (tenant_id, issuer)
);

-- Loaded from FHIR SearchParameter definitions. One row per resource type and code.
CREATE TABLE search_param (
    param_id    int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    res_type    text NOT NULL,
    code        text NOT NULL,
    kind        text NOT NULL,
    expression  text NOT NULL,
    promoted_as text CHECK (promoted_as IN ('patient', 'code', 'date', 'value')),
    status      text NOT NULL DEFAULT 'building' CHECK (status IN ('building', 'active', 'retired')),
    UNIQUE (res_type, code)
);

-- Current state of a resource, with its most-searched values in the s_ columns.
CREATE TABLE resource (
    tenant_id    uuid        NOT NULL REFERENCES tenant,
    rid          bigint      GENERATED ALWAYS AS IDENTITY,
    res_type     text        NOT NULL,
    id           text        NOT NULL CHECK (id ~ '^[A-Za-z0-9.-]{1,64}$'),
    version_id   bigint      NOT NULL CHECK (version_id > 0),
    last_updated timestamptz NOT NULL,
    deleted      boolean     NOT NULL DEFAULT false,
    content      jsonb,
    s_patient    text COLLATE "C",
    s_system     text COLLATE "C",
    s_code       text COLLATE "C",
    s_start      timestamptz,
    s_end        timestamptz,
    s_wide       boolean     NOT NULL DEFAULT false, -- the date range is longer than two days
    s_low        float8,                             -- rounded down from idx_quantity.low
    s_high       float8,                             -- rounded up from idx_quantity.high
    PRIMARY KEY (tenant_id, rid),
    UNIQUE (tenant_id, res_type, id),
    CHECK (deleted = (content IS NULL)),
    CHECK ((s_start IS NULL) = (s_end IS NULL) AND s_start <= s_end),
    CHECK ((s_low IS NULL) = (s_high IS NULL) AND s_low <= s_high)
);
CREATE INDEX resource_patient_code ON resource
    (tenant_id, res_type, s_patient, s_code, s_end DESC NULLS LAST, rid DESC)
    WHERE s_patient IS NOT NULL AND s_code IS NOT NULL;
CREATE INDEX resource_patient ON resource
    (tenant_id, res_type, s_patient, s_end DESC NULLS LAST, rid DESC)
    WHERE s_patient IS NOT NULL;
CREATE INDEX resource_code ON resource
    (tenant_id, res_type, s_code, s_end DESC NULLS LAST, rid DESC)
    INCLUDE (s_system, s_low, s_high) WHERE s_code IS NOT NULL;
CREATE INDEX resource_code_wide ON resource (tenant_id, res_type, s_code) WHERE s_wide;
CREATE INDEX resource_recent ON resource (tenant_id, res_type, last_updated DESC, rid DESC)
    WHERE NOT deleted;

-- Every version, including the current one. Insert-only for the server.
CREATE TABLE resource_version (
    tenant_id    uuid        NOT NULL,
    rid          bigint      NOT NULL,
    version_id   bigint      NOT NULL,
    res_type     text        NOT NULL,
    last_updated timestamptz NOT NULL,
    method       text        NOT NULL CHECK (method IN ('POST', 'PUT', 'PATCH', 'DELETE')),
    content      jsonb,
    txid         xid8        NOT NULL DEFAULT pg_current_xact_id(),
    PRIMARY KEY (tenant_id, rid, version_id),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE,
    CHECK ((method = 'DELETE') = (content IS NULL))
);
CREATE INDEX resource_version_history ON resource_version (tenant_id, res_type, last_updated DESC);
CREATE INDEX resource_version_feed    ON resource_version (tenant_id, txid);

-- Second and later codings of a promoted code. The first is in resource.s_code.
CREATE TABLE resource_extra_code (
    tenant_id uuid NOT NULL, rid bigint NOT NULL, res_type text NOT NULL,
    system text COLLATE "C" NOT NULL DEFAULT '', code text COLLATE "C" NOT NULL,
    s_patient text COLLATE "C", s_end timestamptz, s_wide boolean NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id, rid, code, system),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX resource_extra_code_patient ON resource_extra_code
    (tenant_id, res_type, s_patient, code, s_end DESC NULLS LAST, rid DESC)
    WHERE s_patient IS NOT NULL;
CREATE INDEX resource_extra_code_find ON resource_extra_code
    (tenant_id, res_type, code, s_end DESC NULLS LAST, rid DESC);
CREATE INDEX resource_extra_code_wide ON resource_extra_code (tenant_id, res_type, code) WHERE s_wide;

-- Which patients a resource belongs to. Used for patient-level access and $everything.
CREATE TABLE resource_compartment (
    tenant_id   uuid   NOT NULL,
    patient_id  text   NOT NULL,
    rid         bigint NOT NULL,
    PRIMARY KEY (tenant_id, patient_id, rid),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX resource_compartment_rid ON resource_compartment (tenant_id, rid);

-- Search indexes: one table per kind of value.
CREATE TABLE idx_token (
    tenant_id uuid NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    system text NOT NULL DEFAULT '', code text COLLATE "C" NOT NULL,
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_token_find ON idx_token (tenant_id, param_id, code, system, rid);

CREATE TABLE idx_string (
    tenant_id uuid NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    norm text COLLATE "C" NOT NULL CHECK (length(norm) <= 256), exact text NOT NULL,
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_string_find ON idx_string (tenant_id, param_id, norm, rid);

CREATE TABLE idx_date (
    tenant_id uuid NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    low timestamptz NOT NULL, high timestamptz NOT NULL, CHECK (low <= high),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_date_low  ON idx_date (tenant_id, param_id, low, rid);
CREATE INDEX idx_date_high ON idx_date (tenant_id, param_id, high, rid);

-- Numbers and quantities. Plain numbers leave system and code empty.
-- low and high are rounded outwards for the index; the exact values decide the match.
CREATE TABLE idx_quantity (
    tenant_id uuid NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    system text NOT NULL DEFAULT '', code text NOT NULL DEFAULT '',
    low float8 NOT NULL, high float8 NOT NULL, CHECK (low <= high),
    exact_low numeric NOT NULL, exact_high numeric NOT NULL, CHECK (exact_low <= exact_high),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_quantity_low  ON idx_quantity (tenant_id, param_id, code, low, rid);
CREATE INDEX idx_quantity_high ON idx_quantity (tenant_id, param_id, code, high, rid);

-- Local references set target_type and target_id. External ones set only target_url.
CREATE TABLE idx_reference (
    tenant_id uuid NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    target_type text, target_id text, target_url text,
    CHECK (num_nonnulls(target_id, target_url) = 1),
    CHECK ((target_type IS NULL) = (target_id IS NULL)),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_reference_find ON idx_reference (tenant_id, param_id, target_id, target_type, rid);
CREATE INDEX idx_reference_url  ON idx_reference (tenant_id, param_id, md5(target_url))
    WHERE target_url IS NOT NULL;

CREATE TABLE idx_uri (
    tenant_id uuid NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    uri text COLLATE "C" NOT NULL,
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_uri_find ON idx_uri (tenant_id, param_id, uri, rid);

-- Replacing a resource's index rows needs a lookup by resource.
CREATE INDEX idx_token_rid     ON idx_token     (tenant_id, rid);
CREATE INDEX idx_string_rid    ON idx_string    (tenant_id, rid);
CREATE INDEX idx_date_rid      ON idx_date      (tenant_id, rid);
CREATE INDEX idx_quantity_rid  ON idx_quantity  (tenant_id, rid);
CREATE INDEX idx_reference_rid ON idx_reference (tenant_id, rid);
CREATE INDEX idx_uri_rid       ON idx_uri       (tenant_id, rid);

-- Insert-only for the server. Partitioned by month; see Audit for retention.
CREATE TABLE audit_event (
    tenant_id   uuid        NOT NULL,
    audit_id    uuid        NOT NULL DEFAULT gen_random_uuid(),
    occurred_at timestamptz NOT NULL DEFAULT now(),
    request_id  text        NOT NULL,
    issuer      text        NOT NULL,
    subject     text        NOT NULL,
    client_id   text,
    source_ip   inet,
    action      text        NOT NULL,
    outcome     text        NOT NULL CHECK (outcome IN ('success', 'denied', 'error')),
    res_type    text,
    res_id      text,
    version_id  bigint,
    query       text,
    PRIMARY KEY (tenant_id, occurred_at, audit_id)
) PARTITION BY RANGE (occurred_at);
CREATE TABLE audit_event_default PARTITION OF audit_event DEFAULT;

-- Which patients an audit record concerns. Answers "who accessed this patient?"
CREATE TABLE audit_patient (
    tenant_id   uuid        NOT NULL,
    patient_id  text        NOT NULL,
    occurred_at timestamptz NOT NULL,
    audit_id    uuid        NOT NULL,
    PRIMARY KEY (tenant_id, patient_id, occurred_at, audit_id)
) PARTITION BY RANGE (occurred_at);
CREATE TABLE audit_patient_default PARTITION OF audit_patient DEFAULT;

-- The same isolation rule on every tenant table.
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY[
        'resource', 'resource_extra_code', 'resource_version', 'resource_compartment',
        'idx_token', 'idx_string', 'idx_date', 'idx_quantity', 'idx_reference', 'idx_uri',
        'audit_event', 'audit_patient']
    LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
            USING      (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid)
            WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid)$p$, t);
    END LOOP;
END $$;

-- Least privilege. No rights are granted on audit partitions directly,
-- because RLS on a parent does not apply to queries that name a partition.
GRANT SELECT ON tenant, tenant_issuer, search_param TO openfmr_app;
GRANT SELECT, INSERT ON resource TO openfmr_app;
GRANT UPDATE (version_id, last_updated, deleted, content, s_patient, s_system, s_code,
    s_start, s_end, s_wide, s_low, s_high) ON resource TO openfmr_app;
GRANT SELECT, INSERT ON resource_version, audit_event, audit_patient TO openfmr_app;
GRANT SELECT, INSERT, DELETE ON resource_extra_code, resource_compartment, idx_token,
    idx_string, idx_date, idx_quantity, idx_reference, idx_uri TO openfmr_app;
```

`tenant` and `tenant_issuer` have no RLS because the server reads them before it knows the tenant. They must never hold patient data or secrets.

## How the main operations work

### Create and update

All in one transaction:

1. Insert the `resource` row, or lock the existing one with `SELECT ... FOR UPDATE`.
2. If the client sent `If-Match` and the version differs, stop with `412 Precondition Failed`.
3. Insert the new row in `resource_version`.
4. Update the `resource` row: content, version and search columns.
5. Replace the resource's extra-code, index and compartment rows.
6. Insert the audit record and commit.

The row lock puts concurrent writers in order, so each one gets its own version. To avoid silently overwriting someone else's change, clients must send `If-Match`. Each tenant can make it mandatory for updates, and our examples always send it.

New resources get UUIDv7 ids. They keep index inserts close together but reveal the approximate creation time.

### Read, delete and history

- **Read:** one lookup in `resource`. Reading an old version is one lookup in `resource_version`.
- **Delete:** add a version with no content, mark the `resource` row deleted, clear its content and search columns, and remove its extra-code, index and compartment rows. Later reads return `410 Gone`; history stays.
- **Legal erasure:** a separate, audited operation run as `openfmr_owner`. Deleting the `resource` row removes every version and index row. Backups keep the data until they expire, so the retention period must be documented.

### Search

There are two paths, and an application never needs to know which one ran.

**1. Promoted columns, for the most common searches.** For each resource type, `search_param.promoted_as` names the parameters stored in the `s_` columns. For `Observation`: `patient` and `subject`, `code`, `date` and `value-quantity`. One index lookup then finds the results already in order, with their content in the same row.

**2. Index tables, for everything else.** Each condition becomes an `EXISTS` query on one index table. This path is slower for large results but means every active parameter is indexed without tuning.

One column can't hold every value FHIR allows, so these cases need care. Getting one wrong means **missing results**, not slow ones:

| Case | Where it is found |
|---|---|
| Several codings | The first in `s_code`, the rest in `resource_extra_code`. A code search reads both, merges them in order and removes duplicates |
| Date ranges longer than two days | Marked `s_wide`. A code search with an upper date limit reads these rows separately, because `s_end` can be long after the limit |
| Quantities | `s_low` and `s_high` only narrow the search. The exact value and unit are checked in `idx_quantity` |
| References to something other than a local Patient | `idx_reference` |
| Parameters whose path can give several values, other than codes | Never promoted |

Patient, code and ordinary date values stored in promoted columns are not repeated in the index tables, so chained and `_has` searches must use the promoted columns too. Quantities are stored in both.

#### Index conditions must be leakproof

With RLS on, PostgreSQL uses an index condition only if its operator is marked **leakproof**. Otherwise it may read every row the tenant has, without any error.

| Safe for indexes | Not safe |
|---|---|
| `=`, `<`, `>` on `text` (with the `C` collation), `timestamptz`, `float8`, `bigint`, `uuid` | Any comparison on `numeric`; `LIKE`; `@>` on `jsonb` and arrays |

This is why quantities are indexed as `float8`, name prefixes use a range (`norm >= 'smi' AND norm < 'smj'`) instead of `LIKE`, and audit patients have their own table instead of an array.

#### Why this design

An earlier draft kept content out of `resource` and used only index tables. We compared it with alternatives on PostgreSQL 18, using 1 million synthetic Observations. The table shows the median number of 8 kB pages read per search:

| Search | One combined index table | Hand-tuned JSONB indexes | Promoted columns |
|---|---|---|---|
| One patient and code, latest 20 | 12 | 4 | 4 |
| One patient, latest 50 | 157 | 23 | 23 |
| Common code, latest 20 | 186 | 23 | 23 |
| Common code in one month | 164 | 23 | 23 |
| Common code, high value | 225 | 2744 | 2168 |

The original draft was slower still: 180 to 340 ms at the median for the last three searches. Promoted columns match hand-tuned JSONB on the common searches. High-value searches read many pages, so they may later justify their own index.

**Limits of this test:** database queries only, on one busy laptop, with one tenant and one code per resource. It used a simpler promoted table than the schema above. Write speed for this design has not been measured. **No other FHIR server was tested, so this does not show that OpenFMR is faster than any product.**

**Check of the schema above:** on PostgreSQL 16 and 18, with RLS on and 200,000 synthetic Observations, 360 generated searches returned the same results as checking the JSON directly. The data included second codings, long and missing dates, and `<` and `>` quantities. Each search type used its indexes. Handling these cases correctly has a cost: with a second coding on about 40% of resources, sample searches for a common code read 88 pages, or 345 when limited to one month. Reducing that is the next search improvement to make.

#### Rules that are easy to get wrong

- **Dates** are stored as ranges: `2026-03` means the whole month. Values without a time zone use the tenant's. Open-ended periods use `infinity`.
- **Numbers** in a search keep their implied precision: `5.4` covers 5.35 to 5.45. A stored result such as `<5` is a range with no lower limit.
- **Strings** are lower-cased with accents removed for matching. **Remove accents only from Latin, Greek and Cyrillic letters:** in Devanagari and similar scripts, those marks are vowels, and removing them changes the word.
- **Long values:** `norm` is cut to 256 characters, and longer searches are checked against `exact`. Very long tokens and URIs would exceed the index row limit, so the server rejects them with a clear error.
- **Undated resources** sort last, and cursors must be able to continue into them.
- **Paging** uses a signed cursor tied to the tenant, user and query, not `OFFSET`. Totals are only calculated when asked for.

A new search parameter, or one whose `promoted_as` changes, stays in `building` until existing resources are indexed. Searching on it before then returns an error, not incomplete results.

### Change feed

Subscriptions and exports will read `resource_version` in `txid` order. Timestamps are unsafe here: a slow transaction can commit after a later one and be skipped. Readers only take rows where `txid < pg_snapshot_xmin(pg_current_snapshot())`, which are certain to be complete.

Transaction ids do not survive a dump and restore into a new cluster, so readers must be able to start again.

## Access inside a tenant

RLS separates tenants. Rules inside a tenant, such as "this app may read only this patient", are compiled into the SQL by the Go data layer.

- The rule applies to **every** resource touched, including `_include`, `_revinclude`, chained searches and history. Checking only the main result leaks data.
- Reading something you may not see returns `404`, so its existence isn't revealed.
- Filtering happens in SQL, never after fetching, so counts and paging stay correct.
- With no matching policy, access is denied.

The policy format gets its own design document.

## Audit

- Successful reads and writes are audited in the request's own transaction. If the audit insert fails, the request fails.
- Denied and failed requests are audited in a separate transaction, because their own is rolled back.
- Requests that fail before a tenant is known go to the security log, without tokens or patient data.
- Searches record the query, and the patients returned in `audit_patient`. **Audit rows are therefore patient data** and need the same protection.
- The server cannot change audit rows, but a database administrator can. For tamper evidence, production systems should also stream audit records to separate write-once storage.

**Retention** is set per tenant. Tenants share the monthly partitions of `audit_event` and `audit_patient`, so a partition can only be dropped once it is past the longest retention period of any tenant in it. Rows for tenants with shorter periods are deleted earlier by a separate job running as `openfmr_owner`. Until a retention period is set, audit records are kept.

A scheduled job creates monthly partitions ahead of time. The default partition catches anything it misses, and rows there should raise an alert.

## JSON handling

PostgreSQL `jsonb` keeps decimal precision (`1.50` stays `1.50`), which FHIR requires, but not key order or whitespace. Consequences:

- Go code must not decode decimals into `float64`.
- Digital signatures over the original bytes can't be verified from `jsonb`. If that is needed, the original must also be stored as a `Binary`.
- Numbers in exponent form are rewritten as plain decimals.

## Known costs

| Cost | Plan |
|---|---|
| The current version is stored twice, in `resource` and `resource_version` | Accepted: history stays insert-only and reads stay fast. Measure before considering anything else |
| Every update changes a large row and all its indexes | Measure write speed before the storage layer is merged |
| Index tables can outgrow the resources themselves | Don't repeat promoted values; let operators turn off unused parameters |
| Every update rewrites all index rows for that resource | Later, write only the differences |
| Resources with several codings need extra rows | Measure with realistic data, where two or three codings are common |
| Foreign keys slow down bulk loading | Keep them until measurements justify a change |
| One audit row per request | Partitioning and a retention policy |
| One large tenant can slow down others | Per-tenant rate limits and query timeouts; move it to its own database |

The large tables other than audit are not partitioned at first. Their keys start with `tenant_id`, which leaves that option open, but switching later would mean a planned table rewrite.

## Tests required before merging the storage layer

1. For every tenant table, tenant A cannot read, insert, change or delete tenant B's rows.
2. With no tenant set, no rows are visible. A test fails if any table with a `tenant_id` lacks RLS. The only exceptions are `tenant`, `tenant_issuer` and audit partitions, which the server role must have no direct rights on.
3. A pooled connection reused by another tenant carries nothing over.
4. The server role cannot change or delete history or audit rows.
5. Two concurrent updates with the same `If-Match`: exactly one succeeds.
6. A failed audit insert rolls back the write.
7. The change feed misses nothing when transactions commit out of order.
8. Decimals survive a round trip unchanged.
9. Every search returns the same results as a slow, simple check of the JSON itself, using generated data with several codings, long and missing dates, `<` and `>` quantities, and external references.
10. As the server role with RLS on, every search type uses its index. This catches operators that are not leakproof.
11. After any mix of writes, `resource` matches the latest row in `resource_version`.

These run against real PostgreSQL, not mocks. Performance targets will be set after a baseline with synthetic data. Any public comparison with another FHIR server must test the real product on the same hardware, with a method others can repeat, and only where its licence allows publishing results.

## Open questions

1. **Who is the first user?** A hosted service needs strong multi-tenancy early. A single hospital needs simple installation, backup and offline operation first. The schema suits both, but the build order changes.
2. **Which login server?** Proposal: accept tokens from any standard OpenID Connect provider, and include a development-only login that works only on localhost. Writing our own production login server would be a large security commitment.
3. **Minimum PostgreSQL version?** Proposal: 16.
