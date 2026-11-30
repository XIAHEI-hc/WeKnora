-- Historical fixture: the fork's pre-v0.9.1 SQLite migration 000035.
-- SQLite does not enforce VARCHAR lengths, so the widening was a no-op kept
-- only to stay in step with the PostgreSQL chain's numbering.
SELECT 1;
