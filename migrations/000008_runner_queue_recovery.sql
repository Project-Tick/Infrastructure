-- Older Foreman 3 builds queued all execution jobs in River's default
-- queue. Keep outstanding jobs attached to their registered manager.
DO $$
BEGIN
    IF to_regclass('river_job') IS NOT NULL THEN
        UPDATE river_job AS j
        SET queue = 'runner_' || substr(encode(sha256(convert_to(e.runner_system_id, 'UTF8')), 'hex'), 1, 24)
        FROM executions AS e
        WHERE j.kind = 'foreman_execution'
          AND j.queue = 'default'
          AND j.args->>'execution_id' = e.id
          AND j.state NOT IN ('completed', 'cancelled', 'discarded');
    END IF;
END $$;
