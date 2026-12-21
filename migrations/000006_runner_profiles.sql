ALTER TABLE runner_managers
    ADD COLUMN executor text NOT NULL DEFAULT 'docker',
    ADD COLUMN tag text NOT NULL DEFAULT 'foreman';

ALTER TABLE executions
    ADD COLUMN executor text NOT NULL DEFAULT 'docker';
