-- Per-node file transfer mode:
--   network = download the source / upload the result over HTTP (default; off-site nodes)
--   shared  = read/write the library directly through the node's own mounts
ALTER TABLE nodes ADD COLUMN transfer_mode TEXT NOT NULL DEFAULT 'network';
ALTER TABLE pairing_tokens ADD COLUMN transfer_mode TEXT NOT NULL DEFAULT 'network';
