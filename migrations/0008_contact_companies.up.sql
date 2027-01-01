-- A contact can belong to no company, or to several: an agency recruiter
-- works for many of the companies applied to.
CREATE TABLE contact_companies (
    contact_id BIGINT NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
    company_id BIGINT NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
    PRIMARY KEY (contact_id, company_id)
);
CREATE INDEX idx_contact_companies_company ON contact_companies(company_id);

INSERT INTO contact_companies (contact_id, company_id)
SELECT id, company_id FROM contacts WHERE company_id IS NOT NULL;

ALTER TABLE contacts DROP COLUMN company_id;
