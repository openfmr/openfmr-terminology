-- What SNOMED CT allows in codes that are made of several codes, as a source.Rules. It is NULL if the
-- files don't say, or if they were loaded before this.
ALTER TABLE version ADD COLUMN rules jsonb;
