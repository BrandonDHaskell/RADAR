-- One column holds one company, so a contact with several keeps only the
-- first. The column stays nullable, unlike before, so that contacts without a
-- company are kept.
ALTER TABLE contacts ADD COLUMN company_id BIGINT REFERENCES companies(id) ON DELETE CASCADE;

UPDATE contacts SET company_id =
    (SELECT min(cc.company_id) FROM contact_companies cc WHERE cc.contact_id = contacts.id);

CREATE INDEX idx_contacts_company ON contacts(company_id);
DROP TABLE contact_companies;
