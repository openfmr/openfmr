-- Search parameters from packages. See docs/design/0005-search-parameters-from-packages.md.

ALTER TABLE package_definition DROP CONSTRAINT package_definition_kind_check;
ALTER TABLE package_definition ADD CONSTRAINT package_definition_kind_check
    CHECK (kind IN ('StructureDefinition', 'ValueSet', 'CodeSystem', 'SearchParameter'));

-- False for packages added before there were search parameters. Adding their file again saves them.
ALTER TABLE package ADD COLUMN has_search boolean NOT NULL DEFAULT false;

-- True if the tenant has rows in tenant_search_param, so that others need not look.
ALTER TABLE tenant ADD COLUMN own_search boolean NOT NULL DEFAULT false;

-- What a tenant can search by because of its packages, besides what FHIR itself defines.
CREATE TABLE tenant_search_param (
    param_id   int    PRIMARY KEY DEFAULT nextval('search_param_param_id_seq'), -- never the same as one in search_param
    tenant_id  int    NOT NULL REFERENCES tenant,
    res_type   text   NOT NULL,
    code       text   NOT NULL,
    kind       text   NOT NULL,
    expression text   NOT NULL,
    targets    text[] NOT NULL,
    url        text   NOT NULL,
    -- new:         records are saved with it from now on
    -- preparing:   and records from before are being indexed, up to position
    -- ready:       it can be used
    -- unsupported: this version of OpenFMR can't use it; problem says why
    -- failed:      a saved record has a value that can't be indexed
    -- removed:     no package has it any more, and its values are being deleted
    status     text   NOT NULL CHECK (status IN ('new', 'preparing', 'ready', 'unsupported', 'failed', 'removed')),
    position   bigint NOT NULL DEFAULT 0,
    problem    text   NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX tenant_search_param_code ON tenant_search_param (tenant_id, res_type, code) WHERE status <> 'removed';

ALTER TABLE tenant_search_param ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_search_param FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON tenant_search_param
    USING      (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)
    WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int);

-- The owner decides which there are, when packages change. The server prepares them.
GRANT SELECT, DELETE, UPDATE (status, position, problem) ON tenant_search_param TO openfmr_app;

-- The values of both kinds are in the same tables, so these can't refer to search_param alone.
-- The check catches a parameter that the program does not know.
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['idx_token', 'idx_string', 'idx_date', 'idx_quantity', 'idx_reference', 'idx_uri'] LOOP
        EXECUTE format('ALTER TABLE %I DROP CONSTRAINT %I', t, t || '_param_id_fkey');
        EXECUTE format('ALTER TABLE %I ADD CONSTRAINT %I CHECK (param_id > 0) NOT VALID', t, t || '_param_id_check');
    END LOOP;
END $$;
