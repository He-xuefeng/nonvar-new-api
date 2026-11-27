-- postgresql: new-api ChatGPT image resolution configuration.
-- Stop ALL gateway nodes before running; start the updated build after success.
-- Existing ClaudeAPIs OpenAI channel required; no credentials are copied or created.
-- EDIT channel_id below. Run the WHOLE file with stop-on-error enabled.
-- Prices are GLOBAL for these seven model names, across all channels.
-- Preserve image_resolution_backup_20261127 until rollback is no longer needed.
-- A duplicate-key error in _image_resolution_guard means a precondition failed.

BEGIN;
LOCK TABLE channels, options IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE IF NOT EXISTS image_resolution_backup_20261127 (
    channel_id BIGINT PRIMARY KEY,
    settings_before TEXT,
    mode_existed INTEGER NOT NULL,
    mode_before TEXT,
    expr_existed INTEGER NOT NULL,
    expr_before TEXT,
    settings_after TEXT NOT NULL,
    mode_after TEXT NOT NULL,
    expr_after TEXT NOT NULL
);

CREATE TEMPORARY TABLE _image_resolution_input (channel_id BIGINT NOT NULL PRIMARY KEY);
INSERT INTO _image_resolution_input VALUES (0); -- channel_id: replace 0 with the ONLINE channel ID

CREATE TEMPORARY TABLE _image_resolution_guard (must_be_true INTEGER PRIMARY KEY);
INSERT INTO _image_resolution_guard VALUES (0);
-- Require an explicit online channel ID.
INSERT INTO _image_resolution_guard
SELECT CASE WHEN (SELECT channel_id FROM _image_resolution_input) > 0 THEN 1 ELSE 0 END;
-- One active channel per backup: the model prices are global.
INSERT INTO _image_resolution_guard
SELECT CASE WHEN NOT EXISTS (
    SELECT 1 FROM image_resolution_backup_20261127
    WHERE channel_id <> (SELECT channel_id FROM _image_resolution_input)
) THEN 5 ELSE 0 END;
-- Refuse rollback if ANY affected row changed after migration; restore no stale configuration.
INSERT INTO _image_resolution_guard
SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM image_resolution_backup_20261127 b WHERE b.channel_id = (SELECT channel_id FROM _image_resolution_input))
    OR EXISTS (
        SELECT 1 FROM image_resolution_backup_20261127 b JOIN channels c ON c.id = b.channel_id
        WHERE b.channel_id = (SELECT channel_id FROM _image_resolution_input)
          AND c.settings IS NOT DISTINCT FROM b.settings_after
          AND EXISTS (SELECT 1 FROM options o WHERE o."key" = 'billing_setting.billing_mode' AND o."value" IS NOT DISTINCT FROM b.mode_after)
          AND EXISTS (SELECT 1 FROM options o WHERE o."key" = 'billing_setting.billing_expr' AND o."value" IS NOT DISTINCT FROM b.expr_after)
    ) THEN 2 ELSE 0 END;

CREATE TEMPORARY TABLE _image_resolution_plan AS
SELECT * FROM image_resolution_backup_20261127 b WHERE b.channel_id = (SELECT channel_id FROM _image_resolution_input);

UPDATE channels SET settings = (SELECT settings_before FROM _image_resolution_plan)
WHERE id = (SELECT channel_id FROM _image_resolution_plan);

UPDATE options SET "value" = (SELECT mode_before FROM _image_resolution_plan)
WHERE "key" = 'billing_setting.billing_mode'
  AND EXISTS (SELECT 1 FROM _image_resolution_plan WHERE mode_existed = 1);
DELETE FROM options WHERE "key" = 'billing_setting.billing_mode'
  AND EXISTS (SELECT 1 FROM _image_resolution_plan WHERE mode_existed = 0);

UPDATE options SET "value" = (SELECT expr_before FROM _image_resolution_plan)
WHERE "key" = 'billing_setting.billing_expr'
  AND EXISTS (SELECT 1 FROM _image_resolution_plan WHERE expr_existed = 1);
DELETE FROM options WHERE "key" = 'billing_setting.billing_expr'
  AND EXISTS (SELECT 1 FROM _image_resolution_plan WHERE expr_existed = 0);

DELETE FROM image_resolution_backup_20261127 WHERE channel_id = (SELECT channel_id FROM _image_resolution_plan);
DROP TABLE _image_resolution_plan;
DROP TABLE _image_resolution_guard;
DROP TABLE _image_resolution_input;
COMMIT;

