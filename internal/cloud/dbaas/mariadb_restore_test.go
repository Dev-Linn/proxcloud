package dbaas

import "testing"

// PITR is an input from the source lookup. The target's own replication controls
// its future binlog archive, not the choice of recovery source at bootstrap.
func TestChartMariaDBRestore(t *testing.T) {
	const source = "pc-d-0abc1234"
	const instant = "2026-11-01T09:30:00Z"
	cfg := testConfig()
	cfg.Backup = BackupConfig{Endpoint: "https://s3.example.com:9000", Bucket: "db-backups", Prefix: "region/backup"}

	for _, tc := range []struct {
		name           string
		targetReplicas int
		pitr           bool
		targetTime     string
		wantBinlogs    bool
	}{
		{"physical at time to replicated target", 3, false, instant, false},
		{"replay binlogs to single target", 1, true, instant, true},
		{"replay source binlogs and archive target separately", 3, true, instant, true},
		{"latest physical backup", 1, false, "", false},
		{"PITR flag alone cannot select replay", 3, true, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := chartSpec(EngineMariaDB, tc.targetReplicas)
			spec.RestoreFrom = &RestoreSource{SourceID: source, TargetTime: tc.targetTime, PITR: tc.pitr}
			checkReferences := func(raw any) {
				t.Helper()
				s3, _ := raw.(map[string]any)
				for field, key := range map[string]string{"accessKeyIdSecretKeyRef": "AWS_ACCESS_KEY_ID", "secretAccessKeySecretKeyRef": "AWS_SECRET_ACCESS_KEY"} {
					if digStr(s3, field, "name") != BackupSecretName(spec.ID) || digStr(s3, field, "key") != key {
						t.Errorf("%s must refer to the target's own backup Secret and key", field)
					}
				}
			}
			byKind := map[string]map[string]any{}
			for _, doc := range renderChart(t, BuildValues(cfg, spec)) {
				kind := digStr(doc, "kind")
				switch kind {
				case "MariaDB", "PhysicalBackup", "PointInTimeRecovery":
					if byKind[kind] != nil {
						t.Fatalf("multiple %s objects for one restored database", kind)
					}
					byKind[kind] = doc
				}
			}

			db := byKind["MariaDB"]
			if digStr(db, "metadata", "name") != spec.ID || dig(db, "spec", "replicas") != tc.targetReplicas {
				t.Fatal("missing MariaDB for the requested target and replica count")
			}
			boot, ok := dig(db, "spec", "bootstrapFrom").(map[string]any)
			if !ok {
				t.Fatal("missing bootstrapFrom")
			}
			if got, present := boot["targetRecoveryTime"]; present != (tc.targetTime != "") || (present && got != tc.targetTime) {
				t.Errorf("targetRecoveryTime = %v, requested %q", got, tc.targetTime)
			}
			if tc.wantBinlogs {
				if digStr(boot, "pointInTimeRecoveryRef", "name") != source+"-pitr" || boot["s3"] != nil || boot["backupContentType"] != nil {
					t.Errorf("expected only the source PITR reference and recovery time, got %v", boot)
				}
			} else if boot["pointInTimeRecoveryRef"] != nil || boot["backupContentType"] != "Physical" ||
				digStr(boot, "s3", "prefix") != cfg.Backup.Prefix+"/"+source || digStr(boot, "s3", "bucket") != cfg.Backup.Bucket {
				t.Errorf("expected physical restore from the source folder, got %v", boot)
			}

			if !tc.wantBinlogs {
				checkReferences(boot["s3"])
			}
			prefix := cfg.Backup.Prefix + "/" + spec.ID
			backup := byKind["PhysicalBackup"]
			checkReferences(dig(backup, "spec", "storage", "s3"))
			if digStr(backup, "metadata", "name") != spec.ID+"-backup" ||
				digStr(backup, "spec", "mariaDbRef", "name") != spec.ID ||
				digStr(backup, "spec", "storage", "s3", "bucket") != cfg.Backup.Bucket ||
				digStr(backup, "spec", "storage", "s3", "prefix") != prefix {
				t.Errorf("expected a new physical backup for %s under %s", spec.ID, prefix)
			}
			archive := byKind["PointInTimeRecovery"]
			if tc.targetReplicas > 1 {
				checkReferences(dig(archive, "spec", "storage", "s3"))
			}
			if tc.targetReplicas == 1 {
				if archive != nil {
					t.Error("single target must not archive binlogs")
				}
			} else if digStr(archive, "metadata", "name") != spec.ID+"-pitr" ||
				digStr(archive, "spec", "physicalBackupRef", "name") != spec.ID+"-backup" ||
				digStr(archive, "spec", "storage", "s3", "bucket") != cfg.Backup.Bucket ||
				digStr(archive, "spec", "storage", "s3", "prefix") != prefix+"-binlog" {
				t.Errorf("expected the target's own binlog archive under %s-binlog", prefix)
			}
		})
	}
}
