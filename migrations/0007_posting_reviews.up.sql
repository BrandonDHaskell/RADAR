-- The operator's own decisions about postings, kept apart from fit_scores so
-- that re-running the model never touches them.
CREATE TABLE posting_reviews (
    posting_id             BIGINT PRIMARY KEY REFERENCES postings(id) ON DELETE CASCADE,
    verdict                TEXT CHECK (verdict IN ('pursue','stretch','skip')),
    reason                 TEXT,
    -- The posting's content_hash when it was dismissed. The posting counts as
    -- dismissed only while the two match, so an edited posting comes back.
    dismissed_content_hash TEXT,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now()
);
