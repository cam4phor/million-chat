-- +goose Up
SET lock_timeout = '1s';
-- R56: a workflow made by POST /api/workflows starts as a draft (published_at
-- NULL) until it is published. Widens the status check only.
ALTER TABLE workflows DROP CONSTRAINT workflows_status_check;
ALTER TABLE workflows ADD CONSTRAINT workflows_status_check
    CHECK (status IN ('draft', 'active', 'paused', 'unpublished'));
RESET lock_timeout;

-- +goose Down
SET lock_timeout = '1s';
UPDATE workflows SET status = 'unpublished' WHERE status = 'draft';
ALTER TABLE workflows DROP CONSTRAINT workflows_status_check;
ALTER TABLE workflows ADD CONSTRAINT workflows_status_check
    CHECK (status IN ('active', 'paused', 'unpublished'));
RESET lock_timeout;
