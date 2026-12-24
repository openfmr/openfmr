-- Listing and searching by date alone, such as "today's results", without a patient or code.
CREATE INDEX resource_date ON resource (tenant_id, res_type, s_end DESC NULLS LAST, rid DESC);
