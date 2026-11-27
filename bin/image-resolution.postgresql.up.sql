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
-- Require the selected channel to exist and point to ClaudeAPIs; NEVER assume ID 1.
INSERT INTO _image_resolution_guard
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM channels c JOIN _image_resolution_input i ON i.channel_id = c.id
    WHERE i.channel_id > 0 AND c.type = 1
      AND c.base_url IN ('https://claudeapis.xyz', 'https://claudeapis.xyz/')
) THEN 1 ELSE 0 END;
-- One active channel per backup: the model prices are global.
INSERT INTO _image_resolution_guard
SELECT CASE WHEN NOT EXISTS (
    SELECT 1 FROM image_resolution_backup_20261127
    WHERE channel_id <> (SELECT channel_id FROM _image_resolution_input)
) THEN 5 ELSE 0 END;
-- Reruns are no-ops only while the previously applied configuration is unchanged.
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
SELECT c.id AS channel_id, c.settings AS settings_before,
       (SELECT COUNT(*) FROM options WHERE "key" = 'billing_setting.billing_mode') AS mode_existed, (SELECT "value" FROM options WHERE "key" = 'billing_setting.billing_mode') AS mode_before,
       (SELECT COUNT(*) FROM options WHERE "key" = 'billing_setting.billing_expr') AS expr_existed, (SELECT "value" FROM options WHERE "key" = 'billing_setting.billing_expr') AS expr_before,
       COALESCE(NULLIF(c.settings, ''), '{}') AS settings_after,
       COALESCE(NULLIF((SELECT "value" FROM options WHERE "key" = 'billing_setting.billing_mode'), ''), '{}') AS mode_after,
       COALESCE(NULLIF((SELECT "value" FROM options WHERE "key" = 'billing_setting.billing_expr'), ''), '{}') AS expr_after
FROM channels c JOIN _image_resolution_input i ON i.channel_id = c.id
WHERE NOT EXISTS (SELECT 1 FROM image_resolution_backup_20261127 b WHERE b.channel_id = c.id);
-- All configuration documents and an existing per-model mapping must be objects.
INSERT INTO _image_resolution_guard
SELECT CASE WHEN NOT EXISTS (
    SELECT 1 FROM _image_resolution_plan
    WHERE jsonb_typeof(settings_after::jsonb) <> 'object'
       OR jsonb_typeof(mode_after::jsonb) <> 'object'
       OR jsonb_typeof(expr_after::jsonb) <> 'object'
       OR (settings_after::jsonb -> 'image_size_model_modes' IS NOT NULL
           AND jsonb_typeof((settings_after::jsonb -> 'image_size_model_modes')::jsonb) <> 'object')
) THEN 4 ELSE 0 END;

-- Merge only these seven per-model pixel modes; preserve native modes and all other settings.
UPDATE _image_resolution_plan SET settings_after = jsonb_set(settings_after::jsonb, '{image_size_model_modes}', COALESCE(settings_after::jsonb -> 'image_size_model_modes', '{}'::jsonb) || '{"gpt-image-2":"pixels","gpt-image-2.5":"pixels","gpt-image-2.5-flare":"pixels","gpt-image-2.5-sunburst":"pixels","gpt-image-2.6":"pixels","gpt-image-2.6-flare":"pixels","gpt-image-2.6-sunburst":"pixels"}'::jsonb, true)::text;
UPDATE _image_resolution_plan SET mode_after = (mode_after::jsonb || '{"gpt-image-2":"tiered_expr","gpt-image-2.5":"tiered_expr","gpt-image-2.5-flare":"tiered_expr","gpt-image-2.5-sunburst":"tiered_expr","gpt-image-2.6":"tiered_expr","gpt-image-2.6-flare":"tiered_expr","gpt-image-2.6-sunburst":"tiered_expr"}'::jsonb)::text;
UPDATE _image_resolution_plan SET expr_after = (expr_after::jsonb || '{"gpt-image-2":"(param(\"resolution\") == \"4K\" ? tier(\"4K\", fixed(0.03)) : param(\"resolution\") == \"2K\" ? tier(\"2K\", fixed(0.02)) : tier(\"1K\", fixed(0.01))) * image_count","gpt-image-2.5":"(param(\"resolution\") == \"4K\" ? tier(\"4K\", fixed(0.03)) : param(\"resolution\") == \"2K\" ? tier(\"2K\", fixed(0.02)) : tier(\"1K\", fixed(0.01))) * image_count","gpt-image-2.5-flare":"(param(\"resolution\") == \"4K\" ? tier(\"4K\", fixed(0.03)) : param(\"resolution\") == \"2K\" ? tier(\"2K\", fixed(0.02)) : tier(\"1K\", fixed(0.01))) * image_count","gpt-image-2.5-sunburst":"(param(\"resolution\") == \"4K\" ? tier(\"4K\", fixed(0.03)) : param(\"resolution\") == \"2K\" ? tier(\"2K\", fixed(0.02)) : tier(\"1K\", fixed(0.01))) * image_count","gpt-image-2.6":"(param(\"resolution\") == \"4K\" ? tier(\"4K\", fixed(0.03)) : param(\"resolution\") == \"2K\" ? tier(\"2K\", fixed(0.02)) : tier(\"1K\", fixed(0.01))) * image_count","gpt-image-2.6-flare":"(param(\"resolution\") == \"4K\" ? tier(\"4K\", fixed(0.03)) : param(\"resolution\") == \"2K\" ? tier(\"2K\", fixed(0.02)) : tier(\"1K\", fixed(0.01))) * image_count","gpt-image-2.6-sunburst":"(param(\"resolution\") == \"4K\" ? tier(\"4K\", fixed(0.03)) : param(\"resolution\") == \"2K\" ? tier(\"2K\", fixed(0.02)) : tier(\"1K\", fixed(0.01))) * image_count"}'::jsonb)::text;

INSERT INTO image_resolution_backup_20261127
SELECT channel_id, settings_before, mode_existed, mode_before,
       expr_existed, expr_before, settings_after, mode_after, expr_after
FROM _image_resolution_plan;

UPDATE channels SET settings = (SELECT settings_after FROM _image_resolution_plan)
WHERE id = (SELECT channel_id FROM _image_resolution_plan);

UPDATE options SET "value" = (SELECT mode_after FROM _image_resolution_plan)
WHERE "key" = 'billing_setting.billing_mode' AND EXISTS (SELECT 1 FROM _image_resolution_plan);
INSERT INTO options ("key", "value")
SELECT 'billing_setting.billing_mode', mode_after FROM _image_resolution_plan
WHERE NOT EXISTS (SELECT 1 FROM options WHERE "key" = 'billing_setting.billing_mode');

UPDATE options SET "value" = (SELECT expr_after FROM _image_resolution_plan)
WHERE "key" = 'billing_setting.billing_expr' AND EXISTS (SELECT 1 FROM _image_resolution_plan);
INSERT INTO options ("key", "value")
SELECT 'billing_setting.billing_expr', expr_after FROM _image_resolution_plan
WHERE NOT EXISTS (SELECT 1 FROM options WHERE "key" = 'billing_setting.billing_expr');

DROP TABLE _image_resolution_plan;
DROP TABLE _image_resolution_guard;
DROP TABLE _image_resolution_input;
COMMIT;

