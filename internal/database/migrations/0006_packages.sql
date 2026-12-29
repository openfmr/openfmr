-- FHIR packages: the profiles, extensions and code lists that countries and organisations publish.
-- See "Packages" in docs/design/0001-storage-and-tenancy.md.

-- A package is stored once, however many tenants use it, and never changes.
CREATE TABLE package (
    package_id   int         GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name         text        COLLATE "C" NOT NULL,
    version      text        COLLATE "C" NOT NULL,
    title        text        NOT NULL,
    fhir_version text        NOT NULL,
    checksum     bytea       NOT NULL, -- SHA-256 of the file
    added_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (name, version)
);

CREATE TABLE package_dependency (
    package_id  int  NOT NULL REFERENCES package,
    name        text NOT NULL,
    version     text NOT NULL,         -- as the package names it, such as 1.0.x
    found_id    int  REFERENCES package, -- NULL while that package is missing
    PRIMARY KEY (package_id, name)
);

-- Published packages can define the same url twice, so url is not unique.
CREATE TABLE package_definition (
    definition_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    package_id    int    NOT NULL REFERENCES package,
    kind          text   NOT NULL CHECK (kind IN ('StructureDefinition', 'ValueSet', 'CodeSystem')),
    url           text   COLLATE "C" NOT NULL,
    version       text   NOT NULL,
    describes     text   NOT NULL,     -- the type a StructureDefinition is about, such as Patient
    content       json   NOT NULL      -- as published
);
CREATE INDEX package_definition_url ON package_definition (url, package_id);
CREATE INDEX package_definition_package ON package_definition (package_id);

-- The packages that a tenant uses: those it chose, and everything they depend on.
CREATE TABLE tenant_package (
    tenant_id   int     NOT NULL REFERENCES tenant,
    package_id  int     NOT NULL REFERENCES package,
    chosen      boolean NOT NULL,
    PRIMARY KEY (tenant_id, package_id)
);
ALTER TABLE tenant_package ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_package FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON tenant_package
    USING      (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)
    WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int);

-- A package can be private, so the server only sees those of the tenant it works for.
-- The owner role is not limited, because it adds packages before any tenant uses them.
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['package', 'package_dependency', 'package_definition'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_uses ON %I FOR SELECT TO openfmr_app
            USING (package_id IN (SELECT package_id FROM tenant_package))', t);
    END LOOP;
END $$;

-- The server only reads these. The "openfmr package" command changes them as the owner.
GRANT SELECT ON package, package_dependency, package_definition, tenant_package TO openfmr_app;
