-- For $closure: which codes each of the callers' tables has. What is under what is not kept here, because
-- a loaded version never changes, so it can always be asked again.
CREATE TABLE closure (
    name    text PRIMARY KEY,
    version int NOT NULL DEFAULT 0,
    codes   int NOT NULL DEFAULT 0,
    changed timestamptz NOT NULL DEFAULT now()
);

-- The version of each code system. If another one would answer now, the table must be made again.
CREATE TABLE closure_system (
    closure    text NOT NULL REFERENCES closure ON DELETE CASCADE,
    url        text NOT NULL,
    named      text NOT NULL,       -- the version that the caller named, or ''
    version_id int NOT NULL,        -- not a reference, because a load can be removed at any time
    PRIMARY KEY (closure, url)
);

CREATE TABLE closure_code (
    closure    text NOT NULL REFERENCES closure ON DELETE CASCADE,
    version_id int NOT NULL,
    concept    int NOT NULL,
    added      int NOT NULL,        -- the version of the table that has it first
    PRIMARY KEY (closure, version_id, concept)
);
CREATE INDEX ON closure_code (closure, version_id, added);
