-- Shared-mode delivery safeguard: consecutive "output not visible" failures
-- per node, and why/when the node was paused automatically.
ALTER TABLE nodes ADD COLUMN delivery_failures INTEGER NOT NULL DEFAULT 0;
ALTER TABLE nodes ADD COLUMN paused_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE nodes ADD COLUMN paused_ts INTEGER NOT NULL DEFAULT 0;
