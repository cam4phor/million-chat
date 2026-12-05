-- +goose Up
SET lock_timeout = '1s';
-- A follow gate that requires a follow ends the run Expired with
-- expired_by 'not_following' when the person still does not follow after the
-- last ask. A later DM restarts the gate (advance row 4).
ALTER TABLE runs DROP CONSTRAINT runs_expired_by_check;
ALTER TABLE runs ADD CONSTRAINT runs_expired_by_check
    CHECK (expired_by IN ('', 'deadline', 'unpublish', 'not_following'));

-- +goose Down
UPDATE runs SET expired_by = 'deadline' WHERE expired_by = 'not_following';
ALTER TABLE runs DROP CONSTRAINT runs_expired_by_check;
ALTER TABLE runs ADD CONSTRAINT runs_expired_by_check CHECK (expired_by IN ('', 'deadline', 'unpublish'));
