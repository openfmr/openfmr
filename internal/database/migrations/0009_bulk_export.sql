-- Exports in FHIR's bulk format. See "Bulk export and import" in docs/design/0001-storage-and-tenancy.md.

-- One export that somebody started. It belongs to that caller alone.
CREATE TABLE bulk_export (
    tenant_id  int         NOT NULL REFERENCES tenant,
    export_id  text        COLLATE "C" NOT NULL,
    issuer     text        NOT NULL,
    subject    text        NOT NULL,
    request    text        NOT NULL,          -- the address that started it
    as_of      timestamptz NOT NULL,          -- every change up to here is in it
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, export_id)
);

-- Its files. They hold no records, only which versions belong in them. Versions never change, so
-- all files show the same moment, whenever they are downloaded.
CREATE TABLE bulk_export_file (
    tenant_id  int      NOT NULL,
    export_id  text     COLLATE "C" NOT NULL,
    number     int      NOT NULL,
    res_type   text     NOT NULL,
    deleted    boolean  NOT NULL,             -- the file lists deletions
    rids       bigint[] NOT NULL,
    versions   bigint[] NOT NULL,
    PRIMARY KEY (tenant_id, export_id, number),
    FOREIGN KEY (tenant_id, export_id) REFERENCES bulk_export ON DELETE CASCADE,
    CHECK (cardinality(rids) = cardinality(versions))
);

DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['bulk_export', 'bulk_export_file'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
            USING      (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)
            WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)$p$, t);
    END LOOP;
END $$;

GRANT SELECT, INSERT, DELETE ON bulk_export, bulk_export_file TO openfmr_app;
