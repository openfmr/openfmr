-- Telling other programs that a record changed. See "Notifications" in docs/design/0001-storage-and-tenancy.md.

-- Whether the server has to look for deliveries of this tenant. Unlike the tables below, it can be
-- read without choosing a tenant first.
ALTER TABLE tenant ADD COLUMN notifies boolean NOT NULL DEFAULT false;

CREATE TABLE webhook (
    tenant_id  int         NOT NULL REFERENCES tenant,
    webhook_id int         GENERATED ALWAYS AS IDENTITY,
    name       text        COLLATE "C" NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    url        text        NOT NULL,
    types      text[]      NOT NULL,          -- empty means every type
    secret     bytea       NOT NULL,          -- signs the messages
    active     boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, webhook_id),
    UNIQUE (tenant_id, name)
);

-- Changes that a webhook still has to be told about. Saved in the transaction of the change.
CREATE TABLE webhook_delivery (
    tenant_id   int         NOT NULL,
    delivery_id bigint      GENERATED ALWAYS AS IDENTITY,
    webhook_id  int         NOT NULL,
    res_type    text        NOT NULL,
    res_id      text        NOT NULL,
    version_id  bigint      NOT NULL,
    method      text        NOT NULL,
    changed_at  timestamptz NOT NULL,
    attempts    int         NOT NULL DEFAULT 0,
    due_at      timestamptz NOT NULL DEFAULT now(), -- infinity: given up
    error       text,                               -- of the last attempt
    PRIMARY KEY (tenant_id, delivery_id),
    FOREIGN KEY (tenant_id, webhook_id) REFERENCES webhook ON DELETE CASCADE
);
CREATE INDEX webhook_delivery_due ON webhook_delivery (tenant_id, webhook_id, due_at, delivery_id);

DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['webhook', 'webhook_delivery'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
            USING      (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)
            WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)$p$, t);
    END LOOP;
END $$;

-- The server reads where to send, but only the management functions choose it.
GRANT SELECT ON webhook TO openfmr_app;
GRANT SELECT, INSERT, DELETE, UPDATE (attempts, due_at, error) ON webhook_delivery TO openfmr_app;
