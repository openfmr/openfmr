-- Access by team or department. See docs/design/0004-access-by-team.md.

-- A user of this login server is in every team that this claim names. Empty: no claim counts.
ALTER TABLE tenant_issuer ADD COLUMN team_claim text NOT NULL DEFAULT '';

CREATE TABLE access_team (
    tenant_id    int     NOT NULL REFERENCES tenant,
    team_id      int     GENERATED ALWAYS AS IDENTITY,
    name         text    COLLATE "C" NOT NULL CHECK (name = btrim(name) AND length(name) BETWEEN 1 AND 128),
    keep_days    int     NOT NULL DEFAULT 0 CHECK (keep_days BETWEEN 0 AND 365), -- after a visit or the like ends
    new_patients boolean NOT NULL DEFAULT false,  -- members may register patients, who then join the team
    PRIMARY KEY (tenant_id, team_id),
    UNIQUE (tenant_id, name)
);

CREATE TABLE access_team_user (
    tenant_id int NOT NULL,
    team_id   int NOT NULL,
    user_id   int NOT NULL,
    PRIMARY KEY (tenant_id, user_id, team_id),
    FOREIGN KEY (tenant_id, team_id) REFERENCES access_team ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, user_id) REFERENCES access_user ON DELETE CASCADE
);
CREATE INDEX access_team_user_team ON access_team_user (tenant_id, team_id);

-- The patients that somebody listed for a team, or whom its members registered.
CREATE TABLE access_team_patient (
    tenant_id   int    NOT NULL,
    team_id     int    NOT NULL,
    patient_rid bigint NOT NULL,
    PRIMARY KEY (tenant_id, team_id, patient_rid),
    FOREIGN KEY (tenant_id, team_id) REFERENCES access_team ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, patient_rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX access_team_patient_rid ON access_team_patient (tenant_id, patient_rid);

-- A team also has the patients with a link of this kind to this organisation or place.
CREATE TABLE access_team_source (
    tenant_id int  NOT NULL,
    team_id   int  NOT NULL,
    kind      text NOT NULL CHECK (kind IN ('organization', 'visit', 'care-team')),
    target    text COLLATE "C" NOT NULL, -- such as Location/ward-3
    PRIMARY KEY (tenant_id, team_id, kind, target),
    FOREIGN KEY (tenant_id, team_id) REFERENCES access_team ON DELETE CASCADE
);

-- What the records say: this patient belongs to that organisation, or has a visit in that place.
-- Kept for every patient, also without teams, so that a new team works at once.
CREATE TABLE access_link (
    tenant_id   int         NOT NULL,
    rid         bigint      NOT NULL,                    -- the record that says so
    patient_rid bigint      NOT NULL,
    kind        text        NOT NULL,
    target      text        COLLATE "C" NOT NULL,
    ended_at    timestamptz NOT NULL DEFAULT 'infinity', -- infinity: it has not ended
    PRIMARY KEY (tenant_id, rid, patient_rid, kind, target),
    FOREIGN KEY (tenant_id, rid) REFERENCES resource ON DELETE CASCADE
);
CREATE INDEX access_link_target  ON access_link (tenant_id, kind, target, ended_at) INCLUDE (patient_rid);
CREATE INDEX access_link_patient ON access_link (tenant_id, patient_rid);

-- The teams through which the caller of a request reached patients at that time.
ALTER TABLE audit_event ADD COLUMN teams text[];

DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['access_team', 'access_team_user', 'access_team_patient', 'access_team_source', 'access_link'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
            USING      (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)
            WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::int)$p$, t);
    END LOOP;
END $$;

-- The management functions choose teams, as the owner. The server only adds the patients whom
-- members register, and keeps the links up to date.
GRANT SELECT ON access_team, access_team_user, access_team_source TO openfmr_app;
GRANT SELECT, INSERT ON access_team_patient TO openfmr_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON access_link TO openfmr_app;

-- "openfmr migrate" indexes these types again after this, and so finds the links of existing records.
UPDATE search_param SET status = 'building' WHERE res_type IN ('Patient', 'Encounter', 'CareTeam') AND status = 'active';
