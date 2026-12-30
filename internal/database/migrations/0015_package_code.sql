-- Large code systems, such as SNOMED CT and LOINC, that an organisation loads from the files of their
-- publishers. Their codes are looked up here one by one, and never all of them in memory.
-- See "Load a code system yourself" in docs/guide/terminology.md.
CREATE TABLE package_code (
    package_id    int    NOT NULL REFERENCES package,
    definition_id bigint NOT NULL REFERENCES package_definition,
    code          text   COLLATE "C" NOT NULL,
    display       text   NOT NULL,
    parents       text[] COLLATE "C" NOT NULL, -- the codes one step wider
    PRIMARY KEY (definition_id, code)
);

-- Many code systems need a licence, so the server only sees those of the tenant it works for.
ALTER TABLE package_code ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_uses ON package_code FOR SELECT TO openfmr_app
    USING (package_id IN (SELECT package_id FROM tenant_package));
GRANT SELECT ON package_code TO openfmr_app;

-- True if the codes are in package_code and not in the content.
ALTER TABLE package_definition ADD COLUMN has_codes boolean NOT NULL DEFAULT false;
CREATE INDEX package_definition_codes ON package_definition (package_id) WHERE has_codes;
