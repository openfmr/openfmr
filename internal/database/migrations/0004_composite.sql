-- The number of the repeated element that a value came from, such as the second component of an
-- observation. Composite searches use it to match two values in the same element. 0 means not needed.
ALTER TABLE idx_token     ADD COLUMN part int NOT NULL DEFAULT 0;
ALTER TABLE idx_quantity  ADD COLUMN part int NOT NULL DEFAULT 0;
ALTER TABLE idx_reference ADD COLUMN part int NOT NULL DEFAULT 0;
