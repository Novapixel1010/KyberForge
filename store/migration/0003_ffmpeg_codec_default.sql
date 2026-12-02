-- The FFmpeg plugin's default codec changed from HEVC to AV1 (libsvtav1 on CPU).
-- Pin existing installs that never chose a codec to HEVC so nothing changes for them.
UPDATE plugins
SET config = json_set(CASE WHEN json_valid(config) THEN config ELSE '{}' END, '$.target_codec', 'hevc')
WHERE id = 'ffmpeg' AND json_extract(CASE WHEN json_valid(config) THEN config ELSE '{}' END, '$.target_codec') IS NULL;
