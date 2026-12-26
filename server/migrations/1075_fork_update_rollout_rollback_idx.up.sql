-- Migration 1076 drops this index together with fork_update_rollout. Only the
-- rollback builds it, after 1076's rollback recreated the table.
SELECT 1;
