package main

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func openMigrationTestDB(t *testing.T, models ...any) *gorm.DB {
	t.Helper()
	db, err := database.Open(database.Config{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "test.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	connection, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	if err := db.AutoMigrate(models...); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestTargetTableListMatchesMigratedSchema(t *testing.T) {
	db := openMigrationTestDB(t, &model.IDSequence{})
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	tables, err := db.Migrator().GetTables()
	if err != nil {
		t.Fatal(err)
	}
	businessAndLedgerTables := make([]string, 0, len(tables))
	for _, name := range tables {
		if name != "sqlite_sequence" {
			businessAndLedgerTables = append(businessAndLedgerTables, name)
		}
	}
	if err := validateTargetTableNames(businessAndLedgerTables); err != nil {
		t.Fatal(err)
	}
	if err := validateTargetTableNames(append(businessAndLedgerTables, "unexpected_table")); err == nil {
		t.Fatal("existing target accepted an unexpected table")
	}
}

func migrationByName(t *testing.T, name string) tableMigration {
	t.Helper()
	for _, migration := range migrations() {
		if migration.name == name {
			return migration
		}
	}
	t.Fatalf("missing migration for %s", name)
	return tableMigration{}
}

func TestMigrationReplacesBootstrapMCPTemplatesWithSourceRows(t *testing.T) {
	source := openMigrationTestDB(t, &model.MCPServerTemplate{})
	target := openMigrationTestDB(t, &model.MCPServerTemplate{})
	if err := target.Create(&[]model.MCPServerTemplate{
		{ID: "builtin-github", Definition: `{"name":"GitHub"}`, Published: true},
		{ID: "builtin-feishu", Definition: `{"name":"飞书"}`, Published: true},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := source.Create(&model.MCPServerTemplate{ID: "builtin-github", Definition: `{"name":"Customized GitHub"}`}).Error; err != nil {
		t.Fatal(err)
	}
	migration := migrationByName(t, "mcp_server_templates")
	for _, copyRows := range []bool{true, false} {
		count, err := migration.run(source, target, copyRows)
		if err != nil || count != 1 {
			t.Fatalf("copyRows=%v: count=%d err=%v", copyRows, count, err)
		}
	}
}

func TestMigrationPreservesAndVerifiesIDSequenceHighWaterMarks(t *testing.T) {
	source := openMigrationTestDB(t, &model.IDSequence{})
	target := openMigrationTestDB(t, &model.IDSequence{}, &model.ModelChannel{})
	if err := database.ReconcilePrefixedIDSequences(target); err != nil {
		t.Fatal(err)
	}
	updatedAt := time.Date(2026, 11, 1, 8, 30, 0, 0, time.UTC)
	if err := source.Create(&[]model.IDSequence{
		{Name: "id:CHANNEL", Value: 900, UpdatedAt: updatedAt},
		{Name: "id:OTHER", Value: 12, UpdatedAt: updatedAt},
	}).Error; err != nil {
		t.Fatal(err)
	}
	sequenceMigration := migrationByName(t, "id_sequences")
	count, err := sequenceMigration.run(source, target, true)
	if err != nil || count != 2 {
		t.Fatalf("copy sequences: count=%d err=%v", count, err)
	}
	var sequence model.IDSequence
	if err := target.First(&sequence, "name = ?", "id:CHANNEL").Error; err != nil {
		t.Fatal(err)
	}
	if sequence.Value != 900 || !sequence.UpdatedAt.Equal(updatedAt) {
		t.Fatalf("bootstrap row was not replaced with source sequence: %+v", sequence)
	}
	if err := target.Create(&model.ModelChannel{ID: "CHANNEL_001200"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.ReconcilePrefixedIDSequences(target); err != nil {
		t.Fatal(err)
	}
	count, err = sequenceMigration.run(source, target, false)
	if err != nil || count != 2 {
		t.Fatalf("verify reconciled sequences: count=%d err=%v", count, err)
	}
	if err := target.First(&sequence, "name = ?", "id:CHANNEL").Error; err != nil {
		t.Fatal(err)
	}
	if sequence.Value != 1200 {
		t.Fatalf("verification changed the reconciled sequence: %+v", sequence)
	}
	if err := target.Model(&sequence).UpdateColumn("value", 899).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := sequenceMigration.run(source, target, false); err == nil {
		t.Fatal("verification accepted a sequence below the source high-water mark")
	}
}

func TestMigrationCopiesSoftDeletedRows(t *testing.T) {
	source := openMigrationTestDB(t, &model.ModelChannel{})
	target := openMigrationTestDB(t, &model.ModelChannel{})
	deletedAt := time.Date(2026, 11, 1, 8, 30, 0, 0, time.UTC)
	channel := model.ModelChannel{ID: "CHANNEL_000020", DeletedAt: gorm.DeletedAt{Time: deletedAt, Valid: true}}
	if err := source.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	count, err := migrateTable[model.ModelChannel]("model_channels").run(source, target, true)
	if err != nil || count != 1 {
		t.Fatalf("copy soft-deleted channel: count=%d err=%v", count, err)
	}
	var migrated model.ModelChannel
	if err := target.Unscoped().First(&migrated, "id = ?", channel.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !migrated.DeletedAt.Valid || !migrated.DeletedAt.Time.Equal(deletedAt) {
		t.Fatalf("soft-deleted channel lost its deletion timestamp: %+v", migrated.DeletedAt)
	}
}

func TestMigrationListCoversSchemaModels(t *testing.T) {
	models := migrationModels()
	want := make(map[string]bool, len(models))
	cache := &sync.Map{}
	for _, value := range models {
		parsed, err := schema.Parse(value, cache, schema.NamingStrategy{})
		if err != nil {
			t.Fatal(err)
		}
		want[parsed.Table] = false
	}
	for _, migration := range migrations() {
		if _, exists := want[migration.name]; !exists {
			t.Fatalf("migration list contains unknown table %q", migration.name)
		}
		if want[migration.name] {
			t.Fatalf("migration list contains duplicate table %q", migration.name)
		}
		want[migration.name] = true
	}
	for table, covered := range want {
		if !covered {
			t.Errorf("migration list is missing table %q", table)
		}
	}
}

func TestCanvasHistoryCompositeKeyMigration(t *testing.T) {
	source, err := database.Open(database.Config{Driver: "sqlite", DSN: "file:history-migration-source?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	target, err := database.Open(database.Config{Driver: "sqlite", DSN: "file:history-migration-target?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []*gorm.DB{source, target} {
		if err := db.AutoMigrate(&model.Resource{}, &model.CanvasSnapshotResource{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.Resource{ID: "resource"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	refs := []model.CanvasSnapshotResource{{SnapshotID: "b", ResourceID: "resource"}, {SnapshotID: "a", ResourceID: "resource"}}
	if err := source.Create(&refs).Error; err != nil {
		t.Fatal(err)
	}
	count, err := migrateTable[model.CanvasSnapshotResource]("canvas_snapshot_resources").run(source, target, true)
	if err != nil || count != 2 {
		t.Fatalf("history refs not copied/verified: %d %v", count, err)
	}
}

func TestDramaSettingsPresetMigration(t *testing.T) {
	open := func() *gorm.DB {
		t.Helper()
		db, err := database.Open(database.Config{Driver: "sqlite", DSN: t.TempDir() + "/presets.db"})
		if err != nil {
			t.Fatal(err)
		}
		connection, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = connection.Close() })
		if err := db.AutoMigrate(&model.DramaSettingsPreset{}); err != nil {
			t.Fatal(err)
		}
		return db
	}
	source, target := open(), open()
	preset := model.DramaSettingsPreset{ID: "saved", UserID: "owner", Name: "固定机位", SettingsJSON: `{"aspectRatio":"16:9"}`, BudgetMicrocredits: 12500}
	if err := source.Create(&preset).Error; err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations() {
		if migration.name == "drama_settings_presets" {
			count, err := migration.run(source, target, true)
			if err != nil || count != 1 {
				t.Fatalf("settings preset copy: %d rows, %v", count, err)
			}
			return
		}
	}
	t.Fatal("settings preset migration not registered")
}

func TestMigrationDependencyOrder(t *testing.T) {
	positions := make(map[string]int)
	for i, migration := range migrations() {
		positions[migration.name] = i
	}
	for _, dependency := range [][2]string{
		{"channel_websites", "model_channels"},
		{"model_channels", "channel_catalog_snapshots"},
		{"channel_websites", "channel_protocol_selections"},
		{"channel_models", "channel_protocol_selections"},
		{"users", "channel_protocol_selections"},
		{"users", "mcp_connection_grants"},
		{"mcp_connections", "mcp_connection_grants"},
		{"users", "mcp_storage_usages"},
		{"users", "agent_storage_usages"},
	} {
		parent, parentFound := positions[dependency[0]]
		child, childFound := positions[dependency[1]]
		if !parentFound || !childFound || parent >= child {
			t.Errorf("migration must copy %s before %s", dependency[0], dependency[1])
		}
	}
}
