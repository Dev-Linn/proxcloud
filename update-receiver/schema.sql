-- One row per installation. id_hash is an HMAC of the random installation id: the id itself is not stored.
-- first_version is the version of the first request, for `jumps`.
CREATE TABLE IF NOT EXISTS installs (
  id_hash       TEXT PRIMARY KEY,
  first_seen    INTEGER NOT NULL,
  last_seen     INTEGER NOT NULL,
  first_version TEXT NOT NULL,
  version       TEXT NOT NULL,
  method        TEXT NOT NULL
) WITHOUT ROWID;
-- New ids per hour (Unix time / 3600), up to the limit of the Worker. Kept for a day.
CREATE TABLE IF NOT EXISTS arrivals (hour INTEGER PRIMARY KEY, ids INTEGER NOT NULL);
-- Too many new ids of one version on one UTC day. They are not counted unless the project sets accepted to 1.
CREATE TABLE IF NOT EXISTS jumps (
  day      TEXT NOT NULL,
  version  TEXT NOT NULL,
  ids      INTEGER NOT NULL,
  accepted INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (day, version)
) WITHOUT ROWID;
-- What counts as an installation: seen on two different UTC days, and not part of a jump.
CREATE VIEW IF NOT EXISTS counted AS SELECT * FROM installs WHERE last_seen / 86400 > first_seen / 86400
  AND (date(first_seen, 'unixepoch'), first_version) NOT IN (SELECT day, version FROM jumps WHERE accepted = 0);
-- One row per UTC day, kept after the installations are deleted.
CREATE TABLE IF NOT EXISTS daily (
  day        TEXT PRIMARY KEY,
  active_24h INTEGER,
  active_7d  INTEGER,
  active_30d INTEGER,
  new        INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;
-- The newest stable release, one row.
CREATE TABLE IF NOT EXISTS release (one INTEGER PRIMARY KEY CHECK (one = 1), version TEXT NOT NULL);
