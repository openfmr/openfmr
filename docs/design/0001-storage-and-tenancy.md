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
- **The admin console is a separate product**, not part of this program. See [0002](0002-engine-and-products.md).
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

A tenant with strict residency or isolation needs can later be placed in its own database using this same schema. The cost of sharing is that restoring **one** tenant from backup needs a dedicated export tool. That tool is `openfmr tenant export` and `restore`. The file has no row numbers and no search index, because both are made again when it is restored. So its format depends less on this schema, and a restored tenant fits beside others.

## Schema

The SQL below is the reference for the first migration.

```sql
CREATE TABLE tenant (
    tenant_id   int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    slug        text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
    name        text NOT NULL,
    timezone    text NOT NULL DEFAULT 'UTC',
    status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended')),
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- Which token issuers may grant access to which tenant.
CREATE TABLE tenant_issuer (
    tenant_id   int NOT NULL REFERENCES tenant,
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
    expands_to  text[], -- e.g. combo-code: {code, component-code}. Its own values are not stored.
    status      text NOT NULL DEFAULT 'building' CHECK (status IN ('building', 'active', 'retired')),
    UNIQUE (res_type, code)
);

-- Short numbers for the long URLs that identify code systems. 0 means no system.
CREATE TABLE search_system (
    tenant_id   int  NOT NULL REFERENCES tenant,
    system_id   int  GENERATED ALWAYS AS IDENTITY,
    uri         text COLLATE "C" NOT NULL,
    PRIMARY KEY (tenant_id, system_id),
    UNIQUE (tenant_id, uri)
);

-- Dictionaries for compressing old versions. Never changed or deleted.
CREATE TABLE compression_dict (
    dict_id     int   GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    method      text  NOT NULL,
    data        bytea NOT NULL
);

-- Current state of a resource, with its most-searched values in the s_ columns.
CREATE TABLE resource (
    tenant_id    int        NOT NULL REFERENCES tenant,
    rid          bigint      GENERATED ALWAYS AS IDENTITY,
    res_type     text        NOT NULL,
    id           text        NOT NULL CHECK (id ~ '^[A-Za-z0-9.-]{1,64}$'),
    version_id   bigint      NOT NULL CHECK (version_id > 0),
    last_updated timestamptz NOT NULL,
    deleted      boolean     NOT NULL DEFAULT false,
    content      jsonb,
    s_patient    bigint,                             -- rid of the patient
    s_system     int,                                -- search_system.system_id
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
CREATE INDEX resource_code_wide ON resource
    (tenant_id, res_type, s_code, s_end DESC NULLS LAST, rid DESC)
    INCLUDE (s_system, s_start, s_low, s_high) WHERE s_wide;
CREATE INDEX resource_recent ON resource (tenant_id, res_type, last_updated DESC, rid DESC)
    WHERE NOT deleted;

-- Every version, including the current one. Insert-only for the server.
CREATE TABLE resource_version (
    tenant_id    int        NOT NULL,
    rid          bigint      NOT NULL,
    version_id   bigint      NOT NULL,
    res_type     text        NOT NULL,
    last_updated timestamptz NOT NULL,
    method       text        NOT NULL CHECK (method IN ('POST', 'PUT', 'PATCH', 'DELETE')),
    content      bytea,                              -- compressed JSON
    dict_id      int         REFERENCES compression_dict,
    txid         xid8        NOT NULL DEFAULT pg_current_xact_id(),
    PRIMARY KEY (tenant_id, rid, version_id),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE,
    CHECK ((method = 'DELETE') = (content IS NULL)),
    CHECK ((content IS NULL) = (dict_id IS NULL))
);
CREATE INDEX resource_version_history ON resource_version (tenant_id, res_type, last_updated DESC);
CREATE INDEX resource_version_feed    ON resource_version (tenant_id, txid);

-- Second and later codings of a promoted code. The first is in resource.s_code.
-- Repeats the other search values, so filtering and sorting never need the resource row.
CREATE TABLE resource_extra_code (
    tenant_id int NOT NULL, rid bigint NOT NULL, res_type text NOT NULL,
    system int NOT NULL DEFAULT 0, code text COLLATE "C" NOT NULL,
    repeated boolean NOT NULL DEFAULT false, -- same code as an earlier coding, in another system
    s_patient bigint, s_start timestamptz, s_end timestamptz, s_wide boolean NOT NULL DEFAULT false,
    s_low float8, s_high float8,
    PRIMARY KEY (tenant_id, rid, code, system),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX resource_extra_code_patient ON resource_extra_code
    (tenant_id, res_type, s_patient, code, s_end DESC NULLS LAST, rid DESC)
    INCLUDE (system, repeated) WHERE s_patient IS NOT NULL;
CREATE INDEX resource_extra_code_find ON resource_extra_code
    (tenant_id, res_type, code, s_end DESC NULLS LAST, rid DESC)
    INCLUDE (system, s_start, s_low, s_high, s_wide, repeated);
CREATE INDEX resource_extra_code_wide ON resource_extra_code
    (tenant_id, res_type, code, s_end DESC NULLS LAST, rid DESC)
    INCLUDE (system, s_start, s_low, s_high, repeated) WHERE s_wide;

-- Which patients a resource belongs to. Used for patient-level access and $everything.
CREATE TABLE resource_compartment (
    tenant_id   int   NOT NULL,
    patient_rid bigint NOT NULL,
    rid         bigint NOT NULL,
    PRIMARY KEY (tenant_id, patient_rid, rid),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX resource_compartment_rid ON resource_compartment (tenant_id, rid);

-- Search indexes: one table per kind of value.
CREATE TABLE idx_token (
    tenant_id int NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    system int NOT NULL DEFAULT 0, code text COLLATE "C" NOT NULL,
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_token_find ON idx_token (tenant_id, param_id, code, system, rid);

CREATE TABLE idx_string (
    tenant_id int NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    norm text COLLATE "C" NOT NULL CHECK (length(norm) <= 256), exact text NOT NULL,
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_string_find ON idx_string (tenant_id, param_id, norm, rid);

CREATE TABLE idx_date (
    tenant_id int NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    low timestamptz NOT NULL, high timestamptz NOT NULL, CHECK (low <= high),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_date_low  ON idx_date (tenant_id, param_id, low, rid);
CREATE INDEX idx_date_high ON idx_date (tenant_id, param_id, high, rid);

-- Numbers and quantities. Plain numbers leave system and code empty.
-- low and high are rounded outwards for the index; the exact values decide the match.
CREATE TABLE idx_quantity (
    tenant_id int NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    system int NOT NULL DEFAULT 0, code text COLLATE "C" NOT NULL DEFAULT '',
    low float8 NOT NULL, high float8 NOT NULL, CHECK (low <= high),
    exact_low numeric NOT NULL, exact_high numeric NOT NULL, CHECK (exact_low <= exact_high),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_quantity_low  ON idx_quantity (tenant_id, param_id, code, low, rid);
CREATE INDEX idx_quantity_high ON idx_quantity (tenant_id, param_id, code, high, rid);

-- Local references set target_type and target_id. External ones set only target_url.
CREATE TABLE idx_reference (
    tenant_id int NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    target_type text, target_id text, target_url text,
    CHECK (num_nonnulls(target_id, target_url) = 1),
    CHECK ((target_type IS NULL) = (target_id IS NULL)),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_reference_find ON idx_reference (tenant_id, param_id, target_id, target_type, rid);
CREATE INDEX idx_reference_url  ON idx_reference (tenant_id, param_id, md5(target_url))
    WHERE target_url IS NOT NULL;

CREATE TABLE idx_uri (
    tenant_id int NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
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
    tenant_id   int        NOT NULL,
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
    tenant_id   int        NOT NULL,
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
        'search_system', 'resource', 'resource_extra_code', 'resource_version', 'resource_compartment',
        'idx_token', 'idx_string', 'idx_date', 'idx_quantity', 'idx_reference', 'idx_uri',
        'audit_event', 'audit_patient']
    LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
            USING      (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)
            WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)$p$, t);
    END LOOP;
END $$;

-- Least privilege. No rights are granted on audit partitions directly,
-- because RLS on a parent does not apply to queries that name a partition.
GRANT SELECT ON tenant, tenant_issuer, search_param, compression_dict TO openfmr_app;
GRANT SELECT, INSERT ON search_system, resource TO openfmr_app;
GRANT UPDATE (version_id, last_updated, deleted, content, s_patient, s_system, s_code,
    s_start, s_end, s_wide, s_low, s_high) ON resource TO openfmr_app;
GRANT SELECT, INSERT ON resource_version, audit_event, audit_patient TO openfmr_app;
GRANT SELECT, INSERT, DELETE ON resource_extra_code, resource_compartment, idx_token,
    idx_string, idx_date, idx_quantity, idx_reference, idx_uri TO openfmr_app;
```

Later migrations add indexes, and the tables described under "Access inside a tenant".

`tenant` and `tenant_issuer` have no RLS because the server reads them before it knows the tenant. They must never hold patient data or secrets.

## How the main operations work

### Create and update

All in one transaction:

1. Insert the `resource` row, or lock the existing one with `SELECT ... FOR UPDATE`.
2. If the client sent `If-Match` and the version differs, stop with `412 Precondition Failed`.
3. Insert the new row in `resource_version`, compressed.
4. Update the `resource` row: content, version and search columns.
5. Replace the resource's extra-code, index and compartment rows.
6. Insert the audit record and commit.

The row lock puts concurrent writers in order, so each one gets its own version. To avoid silently overwriting someone else's change, clients must send `If-Match`. Each tenant can make it mandatory for updates, and our examples always send it.

New resources get UUIDv7 ids. They keep index inserts close together but reveal the approximate creation time.

### Read, delete and history

- **Read:** one lookup in `resource`. Reading an old version is one lookup in `resource_version`, then decompressing it in Go.
- **Delete:** add a version with no content, mark the `resource` row deleted, clear its content and search columns, and remove its extra-code, index and compartment rows. Later reads return `410 Gone`; history stays.
- **Legal erasure:** a separate, audited operation run as `openfmr_owner`. Deleting the `resource` row removes every version and index row. Backups keep the data until they expire, so the retention period must be documented.

### Search

There are two paths, and an application never needs to know which one ran.

**1. Promoted columns, for the most common searches.** For each resource type, `search_param.promoted_as` names the parameters stored in the `s_` columns. For `Observation`: `patient` and `subject`, `code`, `date` and `value-quantity`. One index lookup then finds the results already in order, with their content in the same row.

**2. Index tables, for everything else.** Each condition becomes an `EXISTS` query on one index table. This path is slower for large results but means every active parameter is indexed without tuning.

One column can't hold every value FHIR allows, so these cases need care. Getting one wrong means **missing results**, not slow ones:

| Case | Where it is found |
|---|---|
| Several codings | The first in `s_code`, the rest in `resource_extra_code`. See "Merging several codings" below |
| Date ranges longer than two days | Marked `s_wide`. A code search with an upper date limit reads these rows separately, because `s_end` can be long after the limit |
| Quantities | `s_low` and `s_high` only narrow the search. The exact value and unit are checked in `idx_quantity` |
| References to something other than a local Patient | `idx_reference` |
| Parameters whose path can give several values, other than codes | Never promoted |

Patient, code and ordinary date values stored in promoted columns are not repeated in the index tables, so chained and `_has` searches must use the promoted columns too. Quantities are stored in both.

**Searching through links** happens in two steps. The server first looks up the linked records, at most 1,001 of them. If there are 1,000 or fewer, it searches with that exact list, so PostgreSQL knows how many there are and picks the right index. If there are more, a match is common, so it reads the results in order and checks the links of each one by index. Leaving all of this to PostgreSQL in one query was tried first: it guessed the order of an 11-table join so badly that a search of 200 records ran out of time.

The slowest case is a condition that many linked records meet but that belong to few results, such as 5,000 tests of one kind that are all about the same patient. Then many records are checked to fill a page. The time grows with the number of records, and the usual limit on search time applies.

Parameters that only combine others, such as `combo-code`, are not stored. The search is rewritten using `search_param.expands_to`.

**Composite parameters**, such as `component-code-value-quantity`, store no values of their own either. Where the values are in a repeated element, the rows in the index tables carry its number in `part`, and the search joins them on it. `code-value-quantity` with one value means the same as `code` and `value-quantity` together, so it is searched that way and uses the promoted columns. With several values, every record that has one of the codes is checked before sorting, so common codes are slower: 29,000 pages for 11,000 matching observations, against 135 for a single code.

#### Merging several codings

A code search reads `resource` and `resource_extra_code` **at the same time, both in date order, and stops when the page is full**:

- Each source is a sorted subquery, joined by `UNION ALL`. PostgreSQL merges them in order (`Merge Append`).
- **Each source has the same `LIMIT` as the page, and every filter is inside it.** Without that limit, PostgreSQL 16 sorted all the extra codes and read 1,252 pages instead of 50.
- `resource_extra_code` holds every value needed to filter and sort. The resource itself is fetched only for rows that reach the page.
- A search that names no system skips rows marked `repeated`, so no resource appears twice. A search that names a system ignores that flag. No `DISTINCT` is needed, which would force PostgreSQL to read everything first.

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

**Limits of this test:** database queries only, on one busy laptop, with one tenant and one code per resource. It used a simpler promoted table than the schema above. Write speed for this design has not been measured. No other FHIR server was part of this test.

**Check of the schema above:** on PostgreSQL 16 and 18, with RLS on and 200,000 synthetic Observations, 720 generated searches returned the same results as checking the JSON directly. The data included second codings, the same code in two systems, long and missing dates, and `<` and `>` quantities. Every search type used its indexes.

#### First comparison with HAPI FHIR

A throwaway Go server using this schema, with RLS and audit on, was compared with HAPI FHIR 6.10.1 at its default settings. Both ran over HTTP on PostgreSQL 18 on one laptop, with the same 50,000 synthetic Observations. All 200 searches compared returned the same records in the same order. Median milliseconds with one client, over two rounds:

| Search | This design | HAPI, results not stored (`no-store`) | HAPI, results stored (`no-cache`) |
|---|---|---|---|
| One patient and code | 5.5 | 5.9–6.8 | 18–25 |
| One patient | 5.3–5.8 | 11 | 22–30 |
| Common code | 6.0–7.8 | 24–26 | 61–70 |
| Common code, one month | 6.5–7.4 | 21–22 | 63–71 |
| Common code, high value | 7.9–10.5 | 20–22 | 61–66 |

Saves per second, 8 clients, single requests, over three rounds:

| Target | Create | Update |
|---|---|---|
| This design | 672–709 | 596–694 |
| This design without compression | 672–749 | 648–682 |
| JSONB table with tuned and GIN indexes, no RLS or audit | 1285–1422 | 1138–1303 |
| HAPI FHIR | 33–38 | 31–33 |

HAPI was much faster with transaction bundles, at about 100 to 190 creates per second. Compression took about 0.5 ms of CPU per save.

**This is an early sign, not proof.** The Go server handled one resource type and did no validation, general FHIR parsing or authentication, which will all cost time. HAPI was not tuned and 6.10.1 is not its latest release. The data set was small. Aidbox was not tested: the JSONB rows only imitate that style of storage.

#### Rules that are easy to get wrong

- **Dates** are stored as ranges: `2026-03` means the whole month. Values without a time zone use the tenant's. Open-ended periods use `infinity`.
- **Numbers** in a search keep their implied precision: `5.4` covers 5.35 to 5.45. A stored result such as `<5` is a range with no lower limit.
- **Strings** are lower-cased with accents removed for matching. **Remove accents only from Latin, Greek and Cyrillic letters:** in Devanagari and similar scripts, those marks are vowels, and removing them changes the word.
- **Long values:** `norm` is cut to 256 characters, and a longer search text is refused with a clear error. Very long tokens and URIs would exceed the index row limit, so the server rejects them with a clear error.
- **Undated resources** sort last, and cursors must be able to continue into them.
- **Paging** continues after the last resource of the previous page, not with `OFFSET`. The cursor holds only that resource's FHIR id and sort time. It is not signed and not trusted: each page runs the whole search and all access checks again, so a changed cursor can only skip or repeat records the caller may already see. Totals are only calculated when asked for.
- **Unknown parameters are refused**, never ignored. FHIR allows ignoring them, but then a spelling mistake would return every patient.

A new search parameter, or one whose `promoted_as` changes, stays in `building` until existing resources are indexed. The server refuses to start before then, so a search never returns incomplete results. `openfmr migrate` does this work, and the server must be stopped while it runs. Search parameters from packages are prepared [while the server runs](0005-search-parameters-from-packages.md).

### Bulk export and import

**An export stores no records.** Starting one saves the row and version numbers that belong in each file, in `bulk_export_file`. Versions never change, so every file shows the same moment, whenever it is downloaded. The lines are read from `resource_version` while they are sent.

| Choice | Why |
|---|---|
| No files on disk, and no second copy of patient data in the database | Nothing to protect, clean up or share between servers |
| The versions are chosen during the first request, not by a job in the background | One statement is enough, and no job can get lost when the server stops. A tenant for which it takes over 80 seconds has to ask for fewer types |
| Version numbers, and not the snapshot (`txid`) of the moment | Transaction ids don't survive a restore into another cluster. Restored records would be missing, without an error |
| Access is checked when choosing, when a file is opened, and for each part that is read | A list can change in between. If a record is hidden by then, the file is refused, because a shorter file would look complete |
| Each part is read in a transaction of its own, and sent after it | A slow caller holds no database connection |
| If a file can't be completed, the connection is cut | The status was sent already, and the caller must not take a part for the whole |

`transactionTime` is a little earlier than the start: before the oldest transaction that is still running, and five seconds more for servers whose clocks differ. A change gets its time before others can see it. So an export since that time can repeat a record, but misses none. This needs the clocks of all servers to agree within five seconds.

**An import** treats each line like a `PUT` sent alone, with the same checks, access rules and audit. Lines are saved in groups of 100, because one transaction for many is faster. If a group fails, its lines are saved one by one to find out which are wrong. A record that is already saved with the same content gets no new version, so a file can be sent again.

It takes the records in the request. It does not fetch them from an address, as some servers do, because then a caller could make the server open addresses inside its own network.

### Change feed

Subscriptions will read `resource_version` in `txid` order. Timestamps are unsafe here: a slow transaction can commit after a later one and be skipped. Readers only take rows where `txid < pg_snapshot_xmin(pg_current_snapshot())`, which are certain to be complete.

Transaction ids do not survive a dump and restore into a new cluster, so readers must be able to start again.

## Access inside a tenant

RLS separates tenants. Rules inside a tenant, such as "this app may read only this patient", are compiled into the SQL by the Go data layer.

- The rule applies to **every** resource touched, including `_include`, `_revinclude`, chained searches and history. Checking only the main result leaks data.
- Reading something you may not see returns `404`, so its existence isn't revealed.
- Filtering happens in SQL, never after fetching, so counts and paging stay correct.
- With no matching policy, access is denied.

### What the first version does

A caller either reaches **every patient** or is **limited** to a set of patients. How to set this up is in the [guide](../guide/access.md). Access by ward, organisation or care team is in [design 0004](0004-access-by-team.md), and emergency access in [design 0006](0006-emergency-access.md).

**Where the set comes from.** One answer covers a whole request:

1. If the tenant has an entry for the caller in `access_user`, it decides: every patient, or those in `access_patient`.
2. Otherwise the token decides. With only `system/` or `patient/` scopes there is no further limit here. With any `user/` scope, `tenant_issuer.all_patients` decides: every patient, or no access.
3. If the token has any `patient/` scope, only the patient in its claim is left of that set. No patient left means no access.

| Choice | Why |
|---|---|
| A list of patients per user, changed with a command | The smallest thing that is exact and easy to check. [Teams](0004-access-by-team.md) came later |
| Lists are not FHIR resources, such as Group | Otherwise everybody who may edit clinical records could change who sees them |
| A new login server's users reach nobody (`all_patients` is false) | A forgotten setting must not open the whole tenant. Existing ones keep `true`, because that is what they were given |
| An entry also limits `system/` and `patient/` scopes | A limited user can't get around the list with another kind of token |
| Entries are never removed, only emptied | Removing one could give the user more than before |
| The narrowest scope decides for the whole token. SMART would add the scopes up | One rule per request is easy to understand and check. The cost: an app that wants both kinds of access needs two tokens |

**Which records are in the set.** `resource_compartment` holds the patients that a record belongs to.

| Record | A limited caller | Why |
|---|---|---|
| All of its patients are in the set | Reads and writes | |
| Only some of them are | Sees nothing | SMART would show it, but it is also the other patient's record |
| No patient, and a type in the `shared` list in `store/access.go`: staff, places, medicines and code lists | Reads | Records are hard to use without the names of doctors and medicines. None of these types has a search parameter that points to a patient, which a test checks |
| No patient, any other type | Sees nothing | It may be about a patient in a way that FHIR's rules don't show, such as Task, Device, Bundle or Binary |

**Old versions.** `resource_version.patients` holds the patients each version belonged to. It never changes. A deletion gets the patients of the version before it, so callers who could see the record get `410`. A limited caller must be able to see the current version, and then gets only versions that belonged to their patients. If a record was moved because it was saved for the wrong patient, neither side should read about the other. The column is empty for versions older than the one that was current when it was added, and those stay hidden.

**Writing.** A record must be in the set both before and after a change. A limited caller can't create a record with `PUT`, because a hidden record with the same id would have to give a different answer. The check runs before waiting for the lock on a record, and again after, because the record may have moved in between.

**Hidden and missing look the same**: status, text and headers. Only the audit record says `denied` for one and `error` for the other. Two things can still give something away:

- Version numbers. The first version somebody sees may be number 3.
- Time. A search may take a little longer when hidden records match its conditions. Single records take the same steps whether hidden or missing, but not exactly the same time.

**In SQL.** `builder.access` adds the condition to every place where a search finds records: each branch of the main query, the count, both ways of following links, and included records. It asks whether all patients of the record are in the set. Sets of up to 1,000 patients are sent as a list, and PostgreSQL may start from their records, so the time grows with the number of records that these patients have. Larger ones are checked in `access_patient` for each record, like linked records. Callers without a limit get exactly the same SQL as before. Their entry is looked up in the same round trip that sets the tenant.

## Audit

- Successful reads and writes are audited in the request's own transaction. If the audit insert fails, the request fails.
- Denied and failed requests are audited in a separate transaction, because their own is rolled back.
- Asking for a record that is hidden from the caller is recorded as `denied`, although the answer is `404`. Changes to who may reach which patients are recorded too.
- Requests that fail before a tenant is known go to the security log, without tokens or patient data.
- Searches record the query, and the patients returned in `audit_patient`. **Audit rows are therefore patient data** and need the same protection.
- The server cannot change audit rows, but a database administrator can. For tamper evidence, production systems should also stream audit records to separate write-once storage.

**Retention** is set per tenant in `tenant.audit_days`. `openfmr audit clean` deletes older rows in small transactions as `openfmr_owner`, and saves how many in the audit. Until a period is set, audit records are kept.

Tenants share the monthly partitions of `audit_event` and `audit_patient`, so a partition can only be dropped once it is past the longest retention period of any tenant in it. Nothing drops partitions yet; deleting rows is enough until tables get very large.

A scheduled job creates monthly partitions ahead of time. The default partition catches anything it misses, and rows there should raise an alert.

## Outside code systems

`internal/terminology` asks a FHIR terminology server about codes that no package has.

- **Never with a transaction open.** Before the transaction of a request, its records are checked once only to collect the questions. They are asked, eight at a time and for 5 seconds at most, and the check in the transaction uses the answers. There are at most three rounds.
- **No answer is "unknown", never "wrong".** A server that does not answer can't stop records from being saved. After a failure, nothing is asked for 30 seconds.
- A "no" only counts if the server also says that it has the whole code system, and the value set. Many servers answer "no" to what they don't know.
- Answers are kept in memory for a day, for all tenants together. They depend only on the code and never on who asked.
- The server is chosen in the settings, not by tenants, because the FHIR server connects to it.

## Notifications

A webhook is told that a record changed, with its type, id and version. `internal/notify` sends the messages, from the queue in `webhook_delivery`.

- **The queue is filled by the statement that saves the version.** So nothing is sent for a change that was undone, and no saved change is forgotten.
- **Messages have no content.** The receiver reads the record with its own token, and all access rules and the audit apply as always. This also means that a wrong address gives away ids, not health data.
- **Only management functions choose where to send.** The server can read `webhook` but not change it, so a mistake in the server can't redirect messages. Redirects are not followed.
- A message is taken for two minutes, then sent without a transaction open, then deleted. If the server stops in between, another sends it again. So a change can arrive twice, but is never lost.
- Each tenant is worked on by itself, at most eight at a time per server, and all its receivers together. A slow receiver holds up only its own tenant.
- `tenant.notifies` tells the server which tenants to look at, because without choosing a tenant it can't see any other table.
- FHIR's `Subscription` in R4 lets any client with a token choose an address and a search. Checking each change against all these searches, for what each subscriber may see, is a large part that can leak data. It can be added later on the same queue.

## Packages

National profiles and code lists come from FHIR packages. `openfmr package` adds them as `openfmr_owner`; the server only reads them, and never downloads anything.

- **A package is stored once**, however many tenants use it. With everything it depends on, one can hold over 400 MB of definitions.
- `tenant_package` lists what a tenant uses: the packages it chose, and all that they depend on. Row-level security on `package`, `package_dependency` and `package_definition` shows the server only those, because a package can be private.
- **A version never changes**, and a link to a dependency stays once it is made. So adding a package never changes what records are checked against, except where something was missing.
- Definitions are kept as published. The form that the validator needs is made from them when they are used, so improving it needs no new import.
- **In memory**, a definition is kept once for all tenants, under its number in the database. Which one an address means depends on the packages of the tenant, so these are part of the key and nothing is ever out of date. When 64 MB of definitions are loaded, the memory is emptied and starts again.
- By default, a record that breaks a profile is still saved. Otherwise, choosing a package could stop a working system. A tenant can refuse such records, with `refuse_profile_errors`.

## Keeping storage small

| Choice | Effect |
|---|---|
| Old versions are compressed in Go, with a shared dictionary | About 230 bytes per version instead of 1,400 in the test below |
| `tenant_id`, patients and code systems are stored as numbers | These repeat in many rows and indexes |
| Promoted and combined parameters are not stored again | Fewer index rows |

Rules that follow from these choices:

- **Dictionaries never contain patient data.** Tenants share them, so they are built only from synthetic resources.
- **A dictionary is never changed or deleted.** Without it, the versions that used it can't be read. An improved dictionary gets a new `dict_id`.
- **References to a local Patient must point to one that exists**, or the write is rejected. The same transaction may create it. A bulk import needs patients first.
- **The numbers are internal.** They never appear in the API, tokens or exports, and new `search_system` numbers are cached only after commit.

**Measured** on PostgreSQL 18 with synthetic lab Observations, 42% with two codings, one version each, after rebuilding all indexes:

| Layout | Bytes per Observation |
|---|---|
| HAPI FHIR 6.10.1, default settings | about 7,700 |
| Previous version of this design | about 5,400 |
| This design | about 3,000 |
| Hand-tuned JSONB with a general GIN index | about 2,000 |

About 1,450 bytes of the HAPI figure are text search rows that this design does not store in the test. HAPI was loaded with 30,000 records and the others with 300,000. HAPI 6.10.1 is not the latest release. Synthetic records compress better than real ones will. The JSONB layout is smaller because it indexes less by type and held no history.

## JSON handling

PostgreSQL `jsonb` keeps decimal precision (`1.50` stays `1.50`), which FHIR requires, but not key order or whitespace. Consequences:

- Go code must not decode decimals into `float64`.
- Digital signatures over the original bytes can't be verified from `jsonb`. If that is needed, the original must also be stored as a `Binary`.
- Numbers in exponent form are rewritten as plain decimals.

## Known costs

| Cost | Plan |
|---|---|
| The current version is stored twice, in `resource` and `resource_version` | Accepted: the second copy is compressed, history stays insert-only and reads stay fast |
| Old versions can't be queried with SQL | Accepted: history is read by resource, and the `openfmr` command will be able to export it |
| Saves run at about half the speed of a plain JSONB table | Accepted for now: they include audit, tenant isolation, history and index rows. Look for savings once the real engine can be measured |
| Index tables can outgrow the resources themselves | Don't repeat promoted values; let operators turn off unused parameters |
| Every update rewrites all index rows for that resource | Later, write only the differences |
| Resources with several codings need extra rows, and one more lookup per result found that way | Merged reading keeps this small. Measure again with real code mixes |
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
12. Every version ever written can still be decompressed after a dictionary is added.
13. A write that refers to a missing local Patient is rejected.
14. Searches by a limited caller return the same results as if the hidden records did not exist, and every operation answers the same for a hidden record as for a missing one.

These run against real PostgreSQL, not mocks. Performance targets will be set after a baseline with synthetic data. Any public comparison with another FHIR server must test the real product on the same hardware, with a method others can repeat, and only where its licence allows publishing results.

## Settled questions

1. **Who is it for?** Everyone. OpenFMR is one generic server, not a product for hosted services or for single hospitals. A single organisation runs it with one tenant and a hosted service with many, using the same program, schema and commands. No feature may need more than one tenant, or assume there is only one. Simple installation, backup and tenant management all matter equally.
2. **Which login server?** Any standard OpenID Connect provider. A development login is included that only works on the same computer.
3. **Minimum PostgreSQL version?** 16.
