# 0001: Storage and tenancy

- **Status:** Draft, for review
- **Date:** 2026-12-24
- **Scope:** How OpenFMR stores FHIR R4 resources in PostgreSQL, and how it keeps tenants apart

These choices come first because they are the hardest to change once real data exists.

## Decisions

1. **One PostgreSQL database is the only required dependency.** No separate search engine, queue or cache.
2. **Tenants share tables.** Every tenant-owned row carries a `tenant_id`, and PostgreSQL row-level security (RLS) enforces it even if our own query forgets to.
3. **Every version of a resource is an immutable row.** A small "head" row points to the current version.
4. **Search uses typed index tables**, filled in the same transaction as the write. Search is never stale.
5. **No audit record, no access.** The audit record commits before the response is sent.

## Usable from any language

The engine must serve every application, whatever it is written in.

- **The standard FHIR REST API is the product.** Everything an application needs is available over HTTP. No feature may depend on our own SDK.
- **Existing FHIR clients must work unchanged**, whether in Java, Python, .NET, Go, Swift or JavaScript. Any client library we publish is a thin convenience.
- **No Node.js to install, run or build the server.** It ships as one Go binary and a container image.
- **The admin console is HTML rendered by the Go server** and embedded in the binary, with JavaScript only where a page truly needs it.
- **Setup uses the `openfmr` command**, not an npm package.

## Goals and non-goals

**Goals:** no cross-tenant access, no lost updates, complete history, search that is correct immediately after a write, and a schema that a small team can understand.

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
    status      text NOT NULL DEFAULT 'building' CHECK (status IN ('building', 'active', 'retired')),
    UNIQUE (res_type, code)
);

-- Head row: identity and current state of a resource. No content.
CREATE TABLE resource (
    tenant_id    uuid        NOT NULL REFERENCES tenant,
    rid          bigint      GENERATED ALWAYS AS IDENTITY,
    res_type     text        NOT NULL,
    id           text        NOT NULL CHECK (id ~ '^[A-Za-z0-9.-]{1,64}$'),
    version_id   bigint      NOT NULL CHECK (version_id > 0),
    last_updated timestamptz NOT NULL,
    deleted      boolean     NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id, rid),
    UNIQUE (tenant_id, res_type, id)
);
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
CREATE TABLE idx_quantity (
    tenant_id uuid NOT NULL, rid bigint NOT NULL, param_id int NOT NULL REFERENCES search_param,
    system text NOT NULL DEFAULT '', code text NOT NULL DEFAULT '',
    low numeric NOT NULL, high numeric NOT NULL, CHECK (low <= high),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX idx_quantity_find ON idx_quantity (tenant_id, param_id, code, low, rid);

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

-- Insert-only for the server. Monthly partitions make retention cheap.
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
    patient_ids text[]      NOT NULL DEFAULT '{}',
    query       text,
    PRIMARY KEY (tenant_id, occurred_at, audit_id)
) PARTITION BY RANGE (occurred_at);
CREATE TABLE audit_event_default PARTITION OF audit_event DEFAULT;
CREATE INDEX audit_event_patient ON audit_event USING gin (patient_ids);

-- The same isolation rule on every tenant table.
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY[
        'resource', 'resource_version', 'resource_compartment', 'idx_token', 'idx_string',
        'idx_date', 'idx_quantity', 'idx_reference', 'idx_uri', 'audit_event']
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
GRANT UPDATE (version_id, last_updated, deleted) ON resource TO openfmr_app;
GRANT SELECT, INSERT ON resource_version, audit_event TO openfmr_app;
GRANT SELECT, INSERT, DELETE ON resource_compartment, idx_token, idx_string,
    idx_date, idx_quantity, idx_reference, idx_uri TO openfmr_app;
```

`tenant` and `tenant_issuer` have no RLS because the server reads them before it knows the tenant. They must never hold patient data or secrets.

## How the main operations work

### Create and update

All in one transaction:

1. Insert the head row, or lock the existing one with `SELECT ... FOR UPDATE`.
2. If the client sent `If-Match` and the version differs, stop with `412 Precondition Failed`.
3. Insert the new row in `resource_version`.
4. Update the head row.
5. Replace the resource's index and compartment rows.
6. Insert the audit record and commit.

The row lock puts concurrent writers in order, so each one gets its own version. To avoid silently overwriting someone else's change, clients must send `If-Match`. Each tenant can make it mandatory for updates, and our examples always send it.

New resources get UUIDv7 ids. They keep index inserts close together but reveal the approximate creation time.

### Read, delete and history

- **Read:** find the head row, then fetch its current version by primary key.
- **Delete:** add a version with no content, mark the head deleted, and remove its index rows. Later reads return `410 Gone`; history stays.
- **Legal erasure:** a separate, audited operation run as `openfmr_owner`. Deleting the head row removes every version and index row. Backups keep the data until they expire, so the retention period must be documented.

### Search

Each search condition becomes an `EXISTS` query on one index table, joined to `resource`. Rules that are easy to get wrong:

- **Dates** are stored as ranges: `2026-03` means the whole month. Values without a time zone use the tenant's. Open-ended periods use `infinity`.
- **Numbers** keep their implied precision: `5.4` covers 5.35 to 5.45.
- **Strings** are lower-cased with accents removed for matching. **Remove accents only from Latin, Greek and Cyrillic letters:** in Devanagari and similar scripts, those marks are vowels, and removing them changes the word.
- **Long values:** `norm` is cut to 256 characters, and longer searches are checked against `exact`. Very long tokens and URIs would exceed the index row limit, so the server rejects them with a clear error.
- **Paging** uses a signed cursor tied to the tenant, user and query, not `OFFSET`. Totals are only calculated when asked for.

A new search parameter stays in `building` until existing resources are indexed. Searching on it before then returns an error, not incomplete results.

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
- Searches record the query and the patients returned. **Audit rows are therefore patient data** and need the same protection.
- The server cannot change audit rows, but a database administrator can. For tamper evidence, production systems should also stream audit records to separate write-once storage.

A scheduled job creates monthly partitions ahead of time. The default partition catches anything it misses, and rows there should raise an alert.

## JSON handling

PostgreSQL `jsonb` keeps decimal precision (`1.50` stays `1.50`), which FHIR requires, but not key order or whitespace. Consequences:

- Go code must not decode decimals into `float64`.
- Digital signatures over the original bytes can't be verified from `jsonb`. If that is needed, the original must also be stored as a `Binary`.
- Numbers in exponent form are rewritten as plain decimals.

## Known costs

| Cost | Plan |
|---|---|
| Index tables will probably outgrow the resources themselves | Measure with synthetic data; let operators turn off unused parameters |
| Every update rewrites all index rows for that resource | Later, write only the differences |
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

These run against real PostgreSQL, not mocks. Performance targets will be set after a baseline with synthetic data.

## Open questions

1. **Who is the first user?** A hosted service needs strong multi-tenancy early. A single hospital needs simple installation, backup and offline operation first. The schema suits both, but the build order changes.
2. **Which login server?** Proposal: accept tokens from any standard OpenID Connect provider, and include a development-only login that works only on localhost. Writing our own production login server would be a large security commitment.
3. **Which country's rules apply first?** This sets audit retention, erasure and data residency requirements.
4. **Minimum PostgreSQL version?** Proposal: 16.
