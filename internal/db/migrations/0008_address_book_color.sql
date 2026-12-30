-- User-chosen book colour. -1 keeps the historical behaviour of deriving the
-- palette bucket from the book's sequential id.
ALTER TABLE address_books ADD COLUMN color INTEGER NOT NULL DEFAULT -1;
