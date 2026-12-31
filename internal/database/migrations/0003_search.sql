-- One line for each name of a code, with its words as internal/words makes them.
CREATE TABLE search (
    load_id int NOT NULL,
    concept int NOT NULL,
    length  int NOT NULL,       -- of the name; the shortest match is shown first
    words   tsvector NOT NULL
) PARTITION BY LIST (load_id);

-- Versions that were loaded before this must be loaded again before one can search in them.
ALTER TABLE version ADD COLUMN searchable boolean NOT NULL DEFAULT false;
