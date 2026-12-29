-- Emergency access to one patient. See docs/design/0006-emergency-access.md.

-- For how many hours members of this team reach a patient whom they ask for in an emergency. 0: they may not.
ALTER TABLE access_team ADD COLUMN emergency_hours int NOT NULL DEFAULT 0 CHECK (emergency_hours BETWEEN 0 AND 72);

CREATE TABLE access_emergency (
    tenant_id    int         NOT NULL REFERENCES tenant,
    emergency_id uuid        NOT NULL DEFAULT gen_random_uuid(),
    issuer       text        NOT NULL,
    subject      text        NOT NULL,
    client_id    text        NOT NULL DEFAULT '',
    patient_rid  bigint      NOT NULL,
    reason       text        NOT NULL,
    started_at   timestamptz NOT NULL DEFAULT now(),
    ends_at      timestamptz NOT NULL,
    -- Somebody looked at whether it was right.
    reviewed_at  timestamptz,
    reviewed_by  text        NOT NULL DEFAULT '',
    note         text        NOT NULL DEFAULT '',
    PRIMARY KEY (tenant_id, emergency_id),
    FOREIGN KEY (tenant_id, patient_rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX access_emergency_user    ON access_emergency (tenant_id, issuer, subject, ends_at);
CREATE INDEX access_emergency_list    ON access_emergency (tenant_id, started_at, emergency_id);
CREATE INDEX access_emergency_patient ON access_emergency (tenant_id, patient_rid);

ALTER TABLE access_emergency ENABLE ROW LEVEL SECURITY;
ALTER TABLE access_emergency FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON access_emergency
    USING      (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)
    WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int);

-- The server starts them. Only the management functions end or review them.
GRANT SELECT, INSERT ON access_emergency TO openfmr_app;

-- True if the request was about a patient whom the caller had emergency access to.
ALTER TABLE audit_event ADD COLUMN emergency boolean NOT NULL DEFAULT false;
CREATE INDEX audit_event_emergency ON audit_event (tenant_id, issuer, subject, occurred_at) WHERE action = 'emergency-access';
