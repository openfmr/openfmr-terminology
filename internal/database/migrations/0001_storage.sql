-- One load is one release from a publisher, or one FHIR package, which can have many code systems.
-- Each load has table partitions of its own, so removing it is quick, and nobody sees it until all of
-- it is there.
CREATE TABLE load (
    id           int PRIMARY KEY,
    format       text NOT NULL,
    file         text NOT NULL,                 -- its name, without the folder
    state        text NOT NULL CHECK (state IN ('running', 'done', 'failed', 'stopped', 'interrupted', 'removed')),
    stage        text NOT NULL DEFAULT '',
    done         bigint NOT NULL DEFAULT 0,     -- of this stage
    total        bigint NOT NULL DEFAULT 0,     -- 0 if it is not known
    stop         boolean NOT NULL DEFAULT false, -- someone asked it to stop
    started      timestamptz NOT NULL DEFAULT now(),
    ended        timestamptz,
    confirmed_by text NOT NULL,                 -- who confirmed the right to use it
    error        text NOT NULL DEFAULT '',
    notes        text[] NOT NULL DEFAULT '{}'
);
CREATE SEQUENCE load_id AS int;
CREATE SEQUENCE version_id AS int;

-- One version of one code system. It has a row only when it can be used, and never changes.
CREATE TABLE version (
    id             int PRIMARY KEY,
    load_id        int NOT NULL REFERENCES load,
    url            text NOT NULL,
    version        text NOT NULL,               -- '' if the publisher gives none
    title          text NOT NULL,
    language       text NOT NULL,
    content        text NOT NULL CHECK (content IN ('complete', 'fragment', 'example', 'not-present')),
    hierarchy      text NOT NULL,
    unsure         text[] NOT NULL,
    case_sensitive boolean,
    notice         text NOT NULL,
    concepts       int NOT NULL,
    UNIQUE (url, version)
);
CREATE INDEX ON version (load_id);

-- Codes have a number that is unique in their load, so that the large tables stay small.
CREATE TABLE concept (
    load_id    int NOT NULL,
    version_id int NOT NULL,
    id         int NOT NULL,
    code       text NOT NULL,
    display    text NOT NULL,
    inactive   boolean NOT NULL,
    abstract   boolean NOT NULL,
    place      boolean NOT NULL
) PARTITION BY LIST (load_id);

CREATE TABLE name (
    load_id    int NOT NULL,
    concept    int NOT NULL,
    language   text NOT NULL,
    kind       text NOT NULL,
    value      text NOT NULL,
    preferred  text[],
    acceptable text[]
) PARTITION BY LIST (load_id);

CREATE TABLE property (
    load_id int NOT NULL,
    concept int NOT NULL,
    code    text NOT NULL,
    kind    text NOT NULL,
    value   text NOT NULL
) PARTITION BY LIST (load_id);

CREATE TABLE relation (
    load_id int NOT NULL,
    source  int NOT NULL,
    type    int NOT NULL,
    target  int,
    value   text,
    grp     int NOT NULL,
    CHECK ((target IS NULL) <> (value IS NULL))
) PARTITION BY LIST (load_id);

CREATE TABLE member (
    load_id int NOT NULL,
    refset  int NOT NULL,
    concept int NOT NULL
) PARTITION BY LIST (load_id);

-- parent has one step, above has every number of steps. A code is not above itself, but codes in a
-- circle are above each other.
CREATE TABLE parent (
    load_id int NOT NULL,
    child   int NOT NULL,
    parent  int NOT NULL
) PARTITION BY LIST (load_id);

CREATE TABLE above (
    load_id  int NOT NULL,
    ancestor int NOT NULL,
    concept  int NOT NULL
) PARTITION BY LIST (load_id);

CREATE TABLE resource (
    load_id int NOT NULL,
    type    text NOT NULL,
    url     text NOT NULL,
    version text NOT NULL,
    body    text NOT NULL
) PARTITION BY LIST (load_id);
