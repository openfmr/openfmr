-- The definitions of a server (CapabilityStatement) that the tenant says it follows, such as one that
-- its country publishes. Only for /metadata: OpenFMR can't check whether the claim is true.
ALTER TABLE tenant ADD COLUMN follows text[] NOT NULL DEFAULT '{}';

-- True if /metadata shows everybody what this tenant has from its packages and what it follows. That
-- also shows that the tenant exists, so normally only callers with a token see it.
ALTER TABLE tenant ADD COLUMN public_metadata boolean NOT NULL DEFAULT false;
