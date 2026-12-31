-- Screening decisions are only recomputed when the profile or the posting
-- changes, so the "Remote (US)" country filter would not reach postings that
-- were already screened. Clearing the hash re-screens open postings on the
-- next sync; screen_status is kept so excluded postings stay hidden until then.
UPDATE postings SET screen_profile_hash = NULL WHERE is_open = true;
