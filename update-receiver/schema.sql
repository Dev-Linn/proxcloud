-- One row per installation of an app. id_hash is an HMAC of the app and the random installation id: the id itself is not
-- stored.
-- first_version is the version of the first request, for `jumps`.
CREATE TABLE IF NOT EXISTS installs (
  app           TEXT NOT NULL,
  id_hash       TEXT NOT NULL,
  first_seen    INTEGER NOT NULL,
  last_seen     INTEGER NOT NULL,
  first_version TEXT NOT NULL,
  version       TEXT NOT NULL,
  method        TEXT NOT NULL,
  PRIMARY KEY (app, id_hash)
) WITHOUT ROWID;
-- For the hourly delete: without it, each run reads the whole table.
CREATE INDEX IF NOT EXISTS installs_last_seen ON installs (last_seen);
-- New ids of an app per hour (Unix time / 3600), up to the limit of the Worker. Kept for a day.
CREATE TABLE IF NOT EXISTS arrivals (
  app  TEXT NOT NULL,
  hour INTEGER NOT NULL,
  ids  INTEGER NOT NULL,
  PRIMARY KEY (app, hour)
) WITHOUT ROWID;
-- Too many new ids of one version of an app on one UTC day. They are not counted unless the project sets accepted to 1.
CREATE TABLE IF NOT EXISTS jumps (
  app      TEXT NOT NULL,
  day      TEXT NOT NULL,
  version  TEXT NOT NULL,
  ids      INTEGER NOT NULL,
  accepted INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (app, day, version)
) WITHOUT ROWID;
-- What counts as an installation: seen on two different UTC days, and not part of a jump.
CREATE VIEW IF NOT EXISTS counted AS SELECT * FROM installs WHERE last_seen / 86400 > first_seen / 86400
  AND (app, date(first_seen, 'unixepoch'), first_version) NOT IN (SELECT app, day, version FROM jumps WHERE accepted = 0);
-- One row per app and UTC day, kept after the installations are deleted.
CREATE TABLE IF NOT EXISTS daily (
  app        TEXT NOT NULL,
  day        TEXT NOT NULL,
  active_24h INTEGER,
  active_7d  INTEGER,
  active_30d INTEGER,
  new        INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (app, day)
) WITHOUT ROWID;
-- The newest stable release of each app, and when GitHub last gave the list.
CREATE TABLE IF NOT EXISTS release (
  app        TEXT PRIMARY KEY,
  version    TEXT NOT NULL,
  checked_at INTEGER NOT NULL
) WITHOUT ROWID;
-- The newest version of an app whose own CI publishes it, and the answer it gets.
CREATE TABLE IF NOT EXISTS published (
  app     TEXT PRIMARY KEY,
  version TEXT NOT NULL,
  body    TEXT NOT NULL,
  set_at  INTEGER NOT NULL
) WITHOUT ROWID;
