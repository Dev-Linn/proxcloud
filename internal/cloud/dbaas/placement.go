package dbaas

import (
	"context"
	"fmt"
)

// placement.go: where the instances of one database go. The provider says it (config.database.scheduling), a create
// writes it into the values, and so does SCALE_REPLICAS when it adds instances: a database made with one instance, or
// before the provider had a placement, otherwise keeps a rule its new instances may not fit.

// The values of config.database.scheduling.antiAffinity.
const (
	AntiAffinityRequired  = "required"
	AntiAffinityPreferred = "preferred"
)

// haChart is the first chart that reads scheduling.antiAffinity, and whose replicated MariaDB no longer lets the
// application write on a read-only server (0.6.2).
var haChart = []int{0, 6, 2}

// postgresImagesChart is the first chart whose PostgreSQL images are the ones today's chart names for a database without
// osBase (0.5.1). A move from an older one changes the image, and with several instances CloudNativePG refuses that
// together with a parameter (tcp_keepalives_*, chart 0.6.3, and max_slot_wal_keep_size, 0.6.4).
var postgresImagesChart = []int{0, 5, 1}

// spreadValues makes how the instances spread, in a `scheduling` block, what the provider has now: a setting it no longer
// has goes, and the chart's default is back. A chart that does not read antiAffinity gets no such key: its next version
// would read it then, and move the instances.
func spreadValues(cfg Config, chartVersion string, scheduling map[string]any) {
	delete(scheduling, "zoneKey")
	delete(scheduling, "antiAffinity")
	if cfg.ZoneKey != "" {
		scheduling["zoneKey"] = cfg.ZoneKey
	}
	if cfg.AntiAffinity != "" && chartAtLeast(chartVersion, haChart) {
		scheduling["antiAffinity"] = cfg.AntiAffinity
	}
}

// PlacementLimit is how many instances a database on chartVersion can have here, 0 = no limit. An older chart puts every
// instance on a machine of its own, whatever the provider asks for: with fewer machines the others would stay Pending.
func (c Config) PlacementLimit(chartVersion string) int {
	if c.AntiAffinity != AntiAffinityPreferred || chartAtLeast(chartVersion, haChart) {
		return 0
	}
	return max(c.Machines, 1)
}

func (c Config) placementRefusal(chartVersion string, n int) error {
	if limit := c.PlacementLimit(chartVersion); limit == 0 || n <= limit {
		return nil
	}
	return conflict(fmt.Sprintf(
		"%d instances need %d database machines on database chart %s, and this location has fewer. From chart 0.6.2 on, instances can share a machine: ask your platform operator to move the database to it first",
		n, n, chartVersion))
}

// SetInstances serves SCALE_REPLICAS; check sees the live values first. The placement is written only when instances are
// added, because a changed one replaces the instances that run. That is also why a replicated MariaDB whose restart can
// lose writes (mariaDBHeld) keeps the placement it has.
//
// A postgresql or ferretdb database on a chart before haChart takes the provider's chart with them: on its own its primary
// would restart in place although a replica could take over, and the instances could not share a machine. So does one with
// backups on a chart before slotLimitChart, where a new instance that stops following would fill the primary's disk: a
// platform upgrade writes the limit on databases that have several instances then, not on one that gets them later. The bump restarts
// neither engine. Not from a chart before postgresImagesChart, where it changes the image. Not with a store the operator configured, whose plugin a newer chart may not fit (backups turned on keep
// the chart there too). The live backup block says which store it has, not the provider, whose store can have changed since,
// and not the marker alone, which a change of the store leaves.
func (s *Service) SetInstances(ctx context.Context, dbID string, n int, check func(values map[string]any) error) error {
	return s.PatchDatabaseApp(ctx, dbID, func(app map[string]any) error {
		values, chartVersion := appValues(app), digStr(app, "spec", "source", "targetRevision")
		if values == nil {
			return fmt.Errorf("dbaas: database %s: application carries no values", dbID)
		}
		if err := check(values); err != nil {
			return err
		}
		held := holdForImage(app, false)
		if n > intAt(values, "instances") {
			engine, pin := digStr(values, "engine"), s.cfg.ChartVersion
			brings := func(release []int) bool { return !chartAtLeast(chartVersion, release) && chartAtLeast(pin, release) }
			ownStore := values["backup"] != nil
			if ownStore && s.cfg.Backup.PlatformManaged {
				_, err := s.platformBackupBlock(app, digStr(app, "metadata", "labels", LabelProject), dbID)
				ownStore = err != nil
			}
			if (engine == EnginePostgreSQL || engine == EngineFerretDB) && !ownStore &&
				chartAtLeast(chartVersion, postgresImagesChart) && (brings(haChart) || values["backup"] != nil && brings(slotLimitChart)) && ValidateUpgradePath(chartVersion, pin) == nil {
				chartVersion = pin
				dig(app, "spec", "source").(map[string]any)["targetRevision"] = pin
			}
			if err := s.cfg.placementRefusal(chartVersion, n); err != nil {
				return err
			}
			if !mariaDBHeld(app) {
				scheduling, _ := values["scheduling"].(map[string]any)
				if scheduling == nil {
					scheduling = map[string]any{}
				}
				spreadValues(s.cfg, chartVersion, scheduling)
				values["scheduling"] = scheduling
				if len(scheduling) == 0 {
					delete(values, "scheduling")
				}
			}
		}
		values["instances"] = n
		return held()
	})
}

// PlacementNote says what several instances do not survive at this location, for the customer; "" when each has a zone
// of its own.
func (c Config) PlacementNote() string {
	if c.AntiAffinity != AntiAffinityPreferred {
		return ""
	}
	return "This location has fewer than three physical nodes. Several instances of a database can run on the same node, and they stop together when that node does."
}
