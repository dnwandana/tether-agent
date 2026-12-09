-- script_sha256 is the SHA-256 of the script file of the job, as lower-case hex. '' means no hash.
ALTER TABLE cron_jobs ADD COLUMN script_sha256 TEXT NOT NULL DEFAULT '';
-- origin_user_id is the Telegram user who made the job. '' means no user.
ALTER TABLE cron_jobs ADD COLUMN origin_user_id TEXT NOT NULL DEFAULT '';
-- origin_kept is 1 when the owner kept the job of a user who is no longer an owner.
ALTER TABLE cron_jobs ADD COLUMN origin_kept INTEGER NOT NULL DEFAULT 0;
