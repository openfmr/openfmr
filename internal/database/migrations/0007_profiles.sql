-- Whether to refuse a record that breaks a profile it names. Normally it is saved, because choosing
-- a package must not stop a system that works.
ALTER TABLE tenant ADD COLUMN refuse_profile_errors boolean NOT NULL DEFAULT false;
