-- The embedding of an archived session's title and recap, which a search over the archive ranks by. text_hash is the
-- hash of the text the vector was made from: a row whose model or hash no longer matches is made anew. vector is
-- float32 little-endian, as long as the model makes it; NULL = the endpoint refused this text, so it is not sent again.
CREATE TABLE session_embeddings (
    session_id  TEXT PRIMARY KEY NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    model       TEXT NOT NULL,
    text_hash   TEXT NOT NULL,
    vector      BLOB,
    embedded_at TEXT NOT NULL
);
