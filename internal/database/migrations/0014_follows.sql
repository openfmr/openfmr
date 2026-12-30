-- The definitions of a server (CapabilityStatement) that the tenant says it follows, such as one that
-- its country publishes. Only for /metadata: OpenFMR can't check whether the claim is true.
ALTER TABLE tenant ADD COLUMN follows text[] NOT NULL DEFAULT '{}';
