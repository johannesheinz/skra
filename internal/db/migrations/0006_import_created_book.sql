-- Marks address books created by the import flow, so cancelling an upload or
-- pruning a stale one can remove the still-empty book it was created for.
ALTER TABLE import_uploads ADD COLUMN created_book INTEGER NOT NULL DEFAULT 0;
