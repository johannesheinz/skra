-- Category tags denormalized out of vcard_raw so books can filter by them and
-- offer the distinct category list without parsing every card per request.
CREATE TABLE contact_categories (
    contact_id INTEGER NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
    category   TEXT NOT NULL,
    PRIMARY KEY (contact_id, category)
);
CREATE INDEX idx_contact_categories_category ON contact_categories(category);
