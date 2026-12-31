-- From here on, above also has each concept under itself. "This concept and all below it", which most
-- questions ask for, is then one lookup, and PostgreSQL can choose between more ways to do it.
INSERT INTO above (load_id, ancestor, concept) SELECT load_id, id, id FROM concept;
