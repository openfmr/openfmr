-- Limiting users and apps to some patients. See "Access inside a tenant" in docs/design/0001-storage-and-tenancy.md.

-- What a login server's users may reach when the tenant has no entry for them in access_user:
-- nothing, or the whole tenant. Login servers added before this rule existed keep what they had.
ALTER TABLE tenant_issuer ADD COLUMN all_patients boolean NOT NULL DEFAULT false;
UPDATE tenant_issuer SET all_patients = true;
-- The token claim that names the patient for patient/ scopes.
ALTER TABLE tenant_issuer ADD COLUMN patient_claim text NOT NULL DEFAULT 'patient' CHECK (patient_claim <> '');

-- Users and apps whose reach the tenant decides. An entry always wins over all_patients.
CREATE TABLE access_user (
    tenant_id    int     NOT NULL,
    user_id      int     GENERATED ALWAYS AS IDENTITY,
    issuer       text    NOT NULL,
    subject      text    COLLATE "C" NOT NULL CHECK (subject <> ''),
    all_patients boolean NOT NULL,
    PRIMARY KEY (tenant_id, user_id),
    UNIQUE (tenant_id, issuer, subject),
    FOREIGN KEY (tenant_id, issuer) REFERENCES tenant_issuer
);

-- The patients that an access_user without all_patients may reach.
CREATE TABLE access_patient (
    tenant_id   int    NOT NULL,
    user_id     int    NOT NULL,
    patient_rid bigint NOT NULL,
    PRIMARY KEY (tenant_id, user_id, patient_rid),
    FOREIGN KEY (tenant_id, user_id) REFERENCES access_user ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, patient_rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX access_patient_rid ON access_patient (tenant_id, patient_rid);

-- The patients that each version belonged to when it was saved. A deletion belongs to the
-- patients of the version before it. NULL means unknown, so limited callers can't see it.
ALTER TABLE resource_version ADD COLUMN patients bigint[];

DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['access_user', 'access_patient'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
            USING      (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)
            WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)$p$, t);
    END LOOP;
END $$;

-- For existing records only the patients of the current version are known.
DO $$
DECLARE t int;
BEGIN
    FOR t IN SELECT tenant_id FROM tenant LOOP
        PERFORM set_config('app.tenant_id', t::text, true);
        UPDATE resource_version v SET patients = ARRAY(
            SELECT patient_rid FROM resource_compartment c WHERE c.tenant_id = v.tenant_id AND c.rid = v.rid)
        FROM resource r
        WHERE r.tenant_id = t AND v.tenant_id = t AND v.rid = r.rid AND v.version_id = r.version_id AND NOT r.deleted;
    END LOOP;
    PERFORM set_config('app.tenant_id', '', true);
END $$;

-- The server only reads these. The "openfmr access" command changes them as the owner.
GRANT SELECT ON access_user, access_patient TO openfmr_app;
