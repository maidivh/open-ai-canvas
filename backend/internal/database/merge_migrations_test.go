package database

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"yingce/backend/internal/model"
)

func TestMergedSchemaPreservesRecentPublishedHistories(t *testing.T) {
	for _, history := range []struct {
		name                string
		latest, upstreamAt  int64
		hasCustomMigrations bool
	}{
		{"development105", 105, 0, true},
		{"development108", 108, 0, true},
		{"development112", 112, 0, true},
		{"main105", 105, 105, false},
		{"main105_then_development108", 108, 105, true},
		{"main106", 106, 106, false},
		{"main107", 107, 107, false},
		{"main108", 108, 108, false},
		{"main109", 109, 109, false},
		{"main110", 110, 110, false},
		{"main111", 111, 111, false},
	} {
		t.Run(history.name, func(t *testing.T) {
			db, err := Open(Config{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "merge.db")})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })
			if err := db.AutoMigrate(&schemaMigration{}); err != nil {
				t.Fatal(err)
			}
			for _, item := range schemaMigrations {
				if history.upstreamAt != 0 && item.version > 102 {
					if item.version >= 106 {
						item.version -= 3
						if item.version > history.upstreamAt {
							continue
						}
					} else if history.hasCustomMigrations {
						item.version += 3
					} else {
						continue
					}
				}
				if item.version > history.latest {
					continue
				}
				if err := item.apply(db); err != nil {
					t.Fatalf("seed %s: %v", item.name, err)
				}
				row := schemaMigration{Version: item.version, Name: item.name, Checksum: item.checksum, AppliedAt: time.Unix(1_790_000_000, 0).UTC()}
				if err := db.Create(&row).Error; err != nil {
					t.Fatal(err)
				}
			}
			var before []schemaMigration
			if err := db.Order("version").Find(&before).Error; err != nil {
				t.Fatal(err)
			}
			if len(before) == 0 || before[len(before)-1].Version != history.latest {
				t.Fatalf("fixture did not reach version %d", history.latest)
			}
			for range 2 {
				if err := MigrateSchema(db); err != nil {
					t.Fatal(err)
				}
				var rows []schemaMigration
				if err := db.Order("version").Find(&rows).Error; err != nil {
					t.Fatal(err)
				}
				if len(rows) != len(schemaMigrations) || rows[len(rows)-1].Version != CurrentSchemaVersion || !reflect.DeepEqual(rows[:len(before)], before) {
					t.Fatalf("previous migration history changed or schema %d incomplete: %d records", CurrentSchemaVersion, len(rows))
				}
				if err := RequireSchemaVersion(db); err != nil {
					t.Fatal(err)
				}
				for _, table := range []any{&model.WalletOperation{}, &model.WantraceAsset{}, &model.MCPConnectionGrant{}, &model.AgentStorageUsage{}, &model.CloudAgentHistoryArchive{}, &model.Team{}, &model.TeamMembership{}, &model.CreditTransfer{}} {
					if !db.Migrator().HasTable(table) {
						t.Fatalf("missing %T", table)
					}
				}
				if !db.Migrator().HasColumn(&model.BillingOrder{}, "ImageUsage") {
					t.Fatal("missing image billing usage")
				}
			}
		})
	}
}

func TestMergedSchemaPreservesPublishedHistories(t *testing.T) {
	for _, history := range []struct {
		name       string
		version    int64
		walletAt58 bool
		walletAt61 bool
		want61     string
		want73     string
		want78     string
		want79     string
	}{
		{"fresh", 0, false, false, "drama_production", "drama_episode_source_format", "drama_cast_voice_looks", "ecommerce_agent_and_knowledge"},
		{"main72", 72, false, false, "drama_production", "drama_episode_source_format", "drama_cast_voice_looks", "ecommerce_agent_and_knowledge"},
		{"main60", 60, false, false, "drama_production", "drama_episode_source_format", "drama_cast_voice_looks", "ecommerce_agent_and_knowledge"},
		{"main77", 77, false, false, "drama_production", "drama_episode_source_format", "drama_cast_voice_looks", "ecommerce_agent_and_knowledge"},
		{"main78", 78, false, false, "drama_production", "drama_episode_source_format", "drama_cast_voice_looks", "ecommerce_agent_and_knowledge"},
		{"main79", 79, false, false, "drama_production", "drama_episode_source_format", "drama_cast_voice_looks", "ecommerce_agent_and_knowledge"},
		{"main92", 92, false, false, "drama_production", "drama_episode_source_format", "drama_cast_voice_looks", "ecommerce_agent_and_knowledge"},
		{"branch79_wallet79", 79, false, false, "drama_production", "drama_episode_source_format", "drama_cast_voice_looks", "shared_wallet_billing"},
		{"branch79_wallet78", 79, false, false, "drama_production", "drama_episode_source_format", "shared_wallet_billing", "drama_cast_voice_looks"},
		{"branch78_wallet78", 78, false, false, "drama_production", "drama_episode_source_format", "shared_wallet_billing", "drama_cast_voice_looks"},
		{"branch78_source78", 78, false, false, "drama_production", "shared_wallet_billing", "drama_episode_source_format", "drama_cast_voice_looks"},
		{"branch73_wallet73", 73, false, false, "drama_production", "shared_wallet_billing", "drama_episode_source_format", "drama_cast_voice_looks"},
		{"branch73_memory58", 73, false, true, "shared_wallet_billing", "drama_production", "drama_episode_source_format", "drama_cast_voice_looks"},
		{"branch73_wallet58", 73, true, false, "agent_memory_proposals", "drama_production", "drama_episode_source_format", "drama_cast_voice_looks"},
		{"branch61_memory58", 61, false, true, "shared_wallet_billing", "drama_production", "drama_episode_source_format", "drama_cast_voice_looks"},
		{"branch61_wallet58", 61, true, false, "agent_memory_proposals", "drama_production", "drama_episode_source_format", "drama_cast_voice_looks"},
		{"legacy_wallet58", 58, true, false, "agent_memory_proposals", "drama_production", "drama_episode_source_format", "drama_cast_voice_looks"},
	} {
		t.Run(history.name, func(t *testing.T) {
			db, err := Open(Config{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "merge.db")})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })
			var before []schemaMigration
			if history.version > 0 {
				if err := MigrateSchema(db); err != nil {
					t.Fatal(err)
				}
				// Recreate the recorded history and remove schemas that did not exist there.
				if err := db.Where("version > ?", history.version).Delete(&schemaMigration{}).Error; err != nil {
					t.Fatal(err)
				}
				for _, version := range []int64{58, 61, 73, 78, 79} {
					var name, checksum string
					if (version == 58 && history.walletAt58) || (version == 61 && history.walletAt61) {
						name, checksum = "shared_wallet_billing", "sha256:shared-wallet-billing-v58-20261019"
					} else if version == 61 && history.walletAt58 {
						name, checksum = "agent_memory_proposals", "sha256:agent-memory-proposals-v58"
					} else if version >= 73 {
						want := history.want73
						if version == 78 {
							want = history.want78
						}
						if version == 79 {
							want = history.want79
						}
						for _, item := range schemaMigrations {
							if item.name == want {
								name, checksum = item.name, item.checksum
							}
						}
					}
					if name != "" && version <= history.version {
						if err := db.Model(&schemaMigration{}).Where("version = ?", version).Updates(map[string]any{
							"name": name, "checksum": checksum, "applied_at": time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC),
						}).Error; err != nil {
							t.Fatal(err)
						}
					}
				}
				var absent []any
				if history.version < 72 {
					absent = append(absent, &model.DramaProduction{}, &model.DramaCast{}, &model.DramaEpisode{}, &model.DramaShot{}, &model.DramaTake{}, &model.DramaJob{}, &model.DramaSegment{}, &model.UserStorageGrant{}, &model.UserStorageState{}, &model.ResourceOffloadJob{}, &model.ReferralProfile{}, &model.ReferralBinding{}, &model.ReferralCommission{})
				}
				if history.version == 58 {
					absent = append(absent, &model.AgentMemoryProposal{}, &model.AgentMemoryRevision{}, &model.UserFeedback{})
					if err := db.Migrator().DropColumn(&model.AgentMemorySetting{}, "CompactProposalID"); err != nil {
						t.Fatal(err)
					}
				}
				if !history.walletAt58 && !history.walletAt61 && history.want73 != "shared_wallet_billing" && !(history.version >= 78 && history.want78 == "shared_wallet_billing") && !(history.version >= 79 && history.want79 == "shared_wallet_billing") {
					absent = append(absent, &model.WalletOperation{})
					if err := db.Migrator().DropColumn(&model.BillingOrder{}, "WalletMode"); err != nil {
						t.Fatal(err)
					}
				}
				for _, table := range absent {
					if err := db.Migrator().DropTable(table); err != nil {
						t.Fatal(err)
					}
				}
				if history.version < 79 || history.want79 != "ecommerce_agent_and_knowledge" {
					for _, table := range []any{&model.EcommerceProject{}, &model.EcommerceAgentRun{}} {
						if err := db.Migrator().DropTable(table); err != nil {
							t.Fatal(err)
						}
					}
				}
				if history.version == 78 && history.want78 != "drama_cast_voice_looks" {
					if err := db.Migrator().DropColumn(&model.DramaCast{}, "VoiceProfileID"); err != nil {
						t.Fatal(err)
					}
					if err := db.Migrator().DropColumn(&model.DramaShot{}, "LookCastIDsJSON"); err != nil {
						t.Fatal(err)
					}
				}
				if history.version >= 72 && history.version < 78 && history.want78 == "drama_episode_source_format" {
					if err := db.Migrator().DropColumn(&model.DramaEpisode{}, "SourceFormat"); err != nil {
						t.Fatal(err)
					}
				}
				if history.version < 75 {
					for _, table := range []any{&model.UserGroup{}, &model.UserGroupChannel{}} {
						if err := db.Migrator().DropTable(table); err != nil {
							t.Fatal(err)
						}
					}
					if err := db.Migrator().DropColumn(&model.BillingOrder{}, "UserGroup"); err != nil {
						t.Fatal(err)
					}
				}
				if err := db.Omit("WalletMode", "UserGroup").Create(&model.BillingOrder{ID: "existing-order", AmountMicrocredits: 12345}).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Create(&model.AgentLesson{ID: "existing-lesson", Lesson: "keep this memory"}).Error; err != nil {
					t.Fatal(err)
				}
				if history.version == 72 {
					if err := db.Create(&model.DramaProduction{ProjectID: "existing-drama", SettingsJSON: "{}"}).Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := db.Order("version").Find(&before).Error; err != nil {
					t.Fatal(err)
				}
			}
			var firstRun []schemaMigration
			for run := range 2 {
				if err := MigrateSchema(db); err != nil {
					t.Fatal(err)
				}
				if err := RequireSchemaVersion(db); err != nil {
					t.Fatal(err)
				}
				var after []schemaMigration
				if err := db.Order("version").Find(&after).Error; err != nil {
					t.Fatal(err)
				}
				if run == 0 {
					firstRun = after
				} else if !reflect.DeepEqual(firstRun, after) {
					t.Fatal("repeated migration changed applied records")
				}
			}
			for _, old := range before {
				var current schemaMigration
				if err := db.First(&current, "version = ?", old.Version).Error; err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(old, current) {
					t.Fatalf("existing migration changed: before=%+v after=%+v", old, current)
				}
			}
			want103 := "ecommerce_agent_and_knowledge"
			if history.want79 == "ecommerce_agent_and_knowledge" {
				want103 = "shared_wallet_billing"
			}
			if history.walletAt58 || history.walletAt61 || history.want73 == "shared_wallet_billing" || history.want78 == "shared_wallet_billing" {
				want103 = ""
			}
			wantMigrations := map[int64]string{61: history.want61, 73: history.want73, 78: history.want78, 79: history.want79, 93: "ecommerce_round_history"}
			if want103 != "" {
				wantMigrations[103] = want103
			}
			for version, want := range wantMigrations {
				var record schemaMigration
				if err := db.First(&record, "version = ?", version).Error; err != nil {
					t.Fatal(err)
				}
				if record.Name != want {
					t.Fatalf("migration %d = %s, want %s", version, record.Name, want)
				}
			}
			for _, table := range []any{&model.AgentMemoryProposal{}, &model.AgentMemoryRevision{}, &model.UserFeedback{}, &model.WalletOperation{}, &model.DramaProduction{}, &model.DramaShot{}, &model.DramaJob{}, &model.DramaSegment{}, &model.UserStorageGrant{}, &model.ResourceOffloadJob{}, &model.ReferralCommission{}} {
				if !db.Migrator().HasTable(table) {
					t.Fatalf("missing merged table %T", table)
				}
			}
			if !db.Migrator().HasColumn(&model.BillingOrder{}, "WalletMode") || !db.Migrator().HasColumn(&model.AgentMemorySetting{}, "CompactProposalID") {
				t.Fatal("merged fields missing")
			}
			for _, table := range []any{&model.EcommerceProject{}, &model.EcommerceKnowledgeSource{}, &model.EcommerceKnowledgeEntry{}, &model.EcommerceAgentAnalysis{}, &model.EcommerceAgentRun{}, &model.EcommerceAgentPage{}, &model.EcommerceAgentCanvasVersion{}} {
				if !db.Migrator().HasTable(table) {
					t.Fatalf("missing ecommerce table %T", table)
				}
			}
			if !db.Migrator().HasColumn(&model.EcommerceKnowledgeEntry{}, "KnowledgeDomain") || !db.Migrator().HasIndex(&model.EcommerceKnowledgeEntry{}, "idx_ecommerce_knowledge_domain") {
				t.Fatal("ecommerce knowledge domain schema missing")
			}
			if !db.Migrator().HasColumn(&model.DramaCast{}, "VoiceProfileID") || !db.Migrator().HasColumn(&model.DramaShot{}, "LookCastIDsJSON") {
				t.Fatal("drama cast voice or shot looks missing")
			}
			if !db.Migrator().HasColumn(&model.DramaEpisode{}, "SourceFormat") || !db.Migrator().HasColumn(&model.BillingOrder{}, "UserGroup") || !db.Migrator().HasColumn(&model.AgentMemoryDocument{}, "NextEntrySeq") || !db.Migrator().HasTable(&model.UserGroupChannel{}) {
				t.Fatal("upstream schema additions missing")
			}
			if history.version > 0 {
				var order model.BillingOrder
				var lesson model.AgentLesson
				if err := db.First(&order, "id = ?", "existing-order").Error; err != nil || order.AmountMicrocredits != 12345 {
					t.Fatalf("billing data lost: %+v, %v", order, err)
				}
				if err := db.First(&lesson, "id = ?", "existing-lesson").Error; err != nil || lesson.Lesson != "keep this memory" {
					t.Fatalf("memory data lost: %+v, %v", lesson, err)
				}
				if history.version == 72 {
					var drama model.DramaProduction
					if err := db.First(&drama, "project_id = ?", "existing-drama").Error; err != nil || drama.SettingsJSON != "{}" {
						t.Fatalf("drama data lost: %+v, %v", drama, err)
					}
				}
			}
			for _, version := range []int64{58, 61, 73, 78, 79, 93} {
				for _, field := range []string{"checksum", "name"} {
					var original schemaMigration
					if err := db.First(&original, "version = ?", version).Error; err != nil {
						t.Fatal(err)
					}
					if err := db.Model(&schemaMigration{}).Where("version = ?", version).Update(field, "invalid").Error; err != nil {
						t.Fatal(err)
					}
					if err := MigrateSchema(db); err == nil {
						t.Fatalf("invalid version %d %s must reject migration", version, field)
					}
					if err := RequireSchemaVersion(db); err == nil {
						t.Fatalf("invalid version %d %s must reject verification", version, field)
					}
					if err := db.Save(&original).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}
