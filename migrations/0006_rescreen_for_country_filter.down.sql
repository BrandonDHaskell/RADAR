-- Decisions made with the country filter must not outlive it. As in the up
-- migration, clearing the hash makes the next sync recompute them.
UPDATE postings SET screen_profile_hash = NULL WHERE is_open = true;
