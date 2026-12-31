-- Before this version, a content change did not trigger a new screening
-- decision, so open postings may hold one made against old content.
-- Clearing the hash re-screens them on the next sync; screen_status is kept
-- so excluded postings stay hidden until then.
UPDATE postings SET screen_profile_hash = NULL WHERE is_open = true;
