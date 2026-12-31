-- Maps from codes to other codes. The body of a FHIR ConceptMap is also in resource.
CREATE TABLE concept_map (
    load_id    int NOT NULL,
    id         int NOT NULL,        -- unique in its load
    url        text NOT NULL,
    version    text NOT NULL,
    source_set text NOT NULL,       -- the value sets that it is for, '' if it does not say
    target_set text NOT NULL,
    refused    text NOT NULL,       -- why it can't be used, or ''
    groups     jsonb NOT NULL       -- a list of source.MapGroup
) PARTITION BY LIST (load_id);

CREATE TABLE mapping (
    load_id     int NOT NULL,
    map         int NOT NULL,
    grp         int NOT NULL,       -- which of the groups, from 0
    code        text NOT NULL,
    target      text NOT NULL,      -- '' if there is none
    display     text NOT NULL,
    equivalence text NOT NULL,
    comment     text NOT NULL,
    depends     boolean NOT NULL,   -- only right together with other facts
    products    jsonb               -- a list of source.Product
) PARTITION BY LIST (load_id);

-- Versions that were loaded before this must be loaded again before their maps can be used.
ALTER TABLE version ADD COLUMN mapped boolean NOT NULL DEFAULT false;
