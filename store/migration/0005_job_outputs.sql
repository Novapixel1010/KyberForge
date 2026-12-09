-- Every file a job delivered, e.g. the primary encode plus the FFmpeg plugin's
-- optional secondary (compatibility) copy. JSON array of JobOutput.
ALTER TABLE jobs ADD COLUMN outputs TEXT NOT NULL DEFAULT '[]';
