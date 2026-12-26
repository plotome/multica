-- The coordinated update channel was never enabled, so its ledger is empty
-- everywhere. A row would be an update someone approved: refuse to discard it.
-- The lock keeps a row from arriving between the check and the drop.
DO $$ BEGIN
    IF to_regclass('fork_update_rollout') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE fork_update_rollout IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM fork_update_rollout) THEN
        RAISE EXCEPTION 'fork_update_rollout is not empty: export and delete its rows before dropping it';
    END IF;
END $$;
DROP TABLE IF EXISTS fork_update_rollout;
