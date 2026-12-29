-- How many days to keep audit records. NULL keeps them for ever, because the law differs by country
-- and OpenFMR assumes no period. Only "openfmr audit clean" deletes any.
ALTER TABLE tenant ADD COLUMN audit_days int CHECK (audit_days > 0);
