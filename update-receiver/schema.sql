-- One row per installation of an app. id_hash is an HMAC of the app and the random installation id: the id itself is not
-- stored. first_version is the version of the first request, for `jumps`.
CREATE TABLE installs (
  app           TEXT NOT NULL,
  id_hash       TEXT NOT NULL,
  first_seen    INTEGER NOT NULL,
  last_seen     INTEGER NOT NULL,
  first_version TEXT NOT NULL,
  version       TEXT NOT NULL,
  PRIMARY KEY (app, id_hash)
) WITHOUT ROWID;
-- For the hourly delete: without it, each run reads the whole table.
CREATE INDEX installs_last_seen ON installs (last_seen);
-- One row per installation and day. props are the PostHog properties, JSON.
-- sent: 0 waiting, 1 stored by PostHog, 2 refused by PostHog, NULL never send.
CREATE TABLE events (
  app     TEXT NOT NULL,
  id_hash TEXT NOT NULL,
  at      INTEGER NOT NULL,
  props   TEXT NOT NULL,
  sent    INTEGER,
  PRIMARY KEY (app, id_hash, at)
) WITHOUT ROWID;
CREATE INDEX events_at ON events (at);
CREATE INDEX events_waiting ON events (at) WHERE sent = 0;
CREATE INDEX events_refused ON events (app) WHERE sent = 2; -- for a metric, which is read every few seconds
-- The newest version of each channel, as the app's CI published it.
CREATE TABLE published (
  app     TEXT NOT NULL,
  channel TEXT NOT NULL,
  version TEXT NOT NULL,
  notes   TEXT NOT NULL,
  set_at  INTEGER NOT NULL,
  PRIMARY KEY (app, channel)
) WITHOUT ROWID;
-- New ids of an app per hour (Unix time / 3600), up to the limit. Kept for a day.
CREATE TABLE arrivals (
  app  TEXT NOT NULL,
  hour INTEGER NOT NULL,
  ids  INTEGER NOT NULL,
  PRIMARY KEY (app, hour)
) WITHOUT ROWID;
-- Too many new ids of one version of an app on one UTC day.
-- accepted: NULL not decided, 1 counted, 0 left out. Only the configuration decides.
CREATE TABLE jumps (
  app      TEXT NOT NULL,
  day      TEXT NOT NULL,
  version  TEXT NOT NULL,
  ids      INTEGER NOT NULL,
  accepted INTEGER,
  PRIMARY KEY (app, day, version)
) WITHOUT ROWID;
-- What counts as an installation: seen on two different UTC days, and not part of a jump that nobody accepted.
CREATE VIEW counted AS SELECT * FROM installs WHERE last_seen / 86400 > first_seen / 86400
  AND (app, date(first_seen, 'unixepoch'), first_version) NOT IN (SELECT app, day, version FROM jumps WHERE accepted IS NOT 1);
-- One row per app and UTC day, kept after the installations are deleted.
CREATE TABLE daily (
  app        TEXT NOT NULL,
  day        TEXT NOT NULL,
  active_24h INTEGER,
  active_7d  INTEGER,
  active_30d INTEGER,
  new        INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (app, day)
) WITHOUT ROWID;
-- posthog_key: a short hash of the key that was used last. send_again: after a change of it, the events before this time
-- are still to be sent again. swept: when the hourly delete last ran.
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID;
