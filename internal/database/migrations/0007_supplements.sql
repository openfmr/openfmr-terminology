-- A supplement only adds names and properties to the codes of another code system. It has its own codes,
-- names and properties like a version, but never answers by itself.
ALTER TABLE version DROP CONSTRAINT version_content_check;
ALTER TABLE version ADD CONSTRAINT version_content_check CHECK (content IN ('complete', 'fragment', 'example', 'not-present', 'supplement'));
ALTER TABLE version ADD COLUMN supplements text NOT NULL DEFAULT '';         -- the address of that code system
ALTER TABLE version ADD COLUMN supplements_version text NOT NULL DEFAULT ''; -- '' for all of its versions
ALTER TABLE version ADD COLUMN global boolean NOT NULL DEFAULT false;        -- used also if nobody asks for it
CREATE INDEX ON version (supplements) WHERE supplements <> '';
