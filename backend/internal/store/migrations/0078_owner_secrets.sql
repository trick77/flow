-- The owner's stored secrets: values typed once in Settings that every sandbox gets as a file on tmpfs
-- (layout.OwnerSecretsDir), back after a sandbox restart without being typed again. name is the file's name
-- (layout.ValidName); sealed holds the value encrypted with BACKEND_SEAL_KEY, as credentials.sealed does. A row of its
-- own table, not a credentials kind: that CHECK would need a table rebuild, and these are named by the owner, not
-- one per kind and provider.
CREATE TABLE owner_secrets (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    sealed BLOB NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
