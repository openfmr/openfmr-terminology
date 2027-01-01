-- Which properties mean status, inactive or deprecated as FHIR defines these, by their name. Versions
-- that were loaded before this must be loaded again before value sets can use these meanings.
ALTER TABLE version ADD COLUMN meanings jsonb;
