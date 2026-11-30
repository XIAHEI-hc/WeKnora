-- Historical fixture: the fork's pre-v0.9.1 PostgreSQL migration 000116.
-- External principals such as "pixlab:<subject>" are longer than a bare UUID,
-- so the fork widened audit attribution to VARCHAR(512).
ALTER TABLE audit_logs
    ALTER COLUMN actor_user_id TYPE VARCHAR(512),
    ALTER COLUMN target_user_id TYPE VARCHAR(512);
