-- An approved spec no build was started from is the owner's open work and no longer set aside: those that were come
-- back. One whose build is archived stays, it was built.
UPDATE sessions SET settled_at = NULL
WHERE settled_at IS NOT NULL AND archived_at IS NULL AND kind = 'spec' AND spec_approved_at IS NOT NULL
    AND revision_of IS NULL AND revision_sent_at IS NULL
    AND NOT EXISTS (SELECT 1 FROM sessions b WHERE b.spec_id = sessions.id);
