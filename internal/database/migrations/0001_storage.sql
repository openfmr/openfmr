-- The storage design. Explained in docs/design/0001-storage-and-tenancy.md.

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
