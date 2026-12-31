-- Which properties the codes of a version have. A value set that uses another one is not understood.
ALTER TABLE version ADD COLUMN properties text[] NOT NULL DEFAULT '{}';
UPDATE version v SET properties = ARRAY(
    SELECT DISTINCT p.code FROM property p JOIN concept c ON c.load_id = p.load_id AND c.id = p.concept
    WHERE p.load_id = v.load_id AND c.version_id = v.id);

-- Which version answers when nobody names one. For SNOMED CT it can also be an edition, such as
-- http://snomed.info/sct/900000000000207008, and then its newest version answers.
CREATE TABLE default_version (
    url     text PRIMARY KEY,
    version text NOT NULL
);
