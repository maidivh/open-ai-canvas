package repository

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
)

func archiveTestRun(userID, runID, conversationID string, status string) *model.CloudAgentExecution {
	return &model.CloudAgentExecution{
		ID:                runID,
		UserID:            userID,
		Status:            status,
		Revision:          1,
		CheckpointVersion: 2,
		ConversationID:    conversationID,
		EventCount:        45,
		MessageCount:      1,
		StateJSON:         `{}`,
		CreatedAt:         time.Now().Add(-2 * time.Hour),
		UpdatedAt:         time.Now().Add(-2 * time.Hour),
	}
}

func seedArchiveTestPayload(t *testing.T, repo *Repository, run *model.CloudAgentExecution) {
	t.Helper()
	if err := repo.db.Omit("Journal", "Transcript").Create(run).Error; err != nil {
		t.Fatal(err)
	}
	events := make([]model.CloudAgentEventRecord, 0, run.EventCount)
	for sequence := 1; sequence <= run.EventCount; sequence++ {
		events = append(events, model.CloudAgentEventRecord{RunID: run.ID, UserID: run.UserID, Sequence: sequence, EventJSON: fmt.Sprintf(`{"runId":"%s","seq":%d,"eventId":"%s:%d","type":"receipt","payload":{},"createdAt":"%s"}`, run.ID, sequence, run.ID, sequence, run.CreatedAt.Add(time.Duration(sequence)*time.Second).UTC().Format(time.RFC3339Nano)), CreatedAt: run.CreatedAt.Add(time.Duration(sequence) * time.Second)})
	}
	if err := repo.db.Create(&events).Error; err != nil {
		t.Fatal(err)
	}
	message := model.CloudAgentMessageRecord{RunID: run.ID, UserID: run.UserID, Kind: "canonical", Sequence: 1, MessageJSON: `{"role":"user","content":"hello"}`}
	if err := repo.db.Create(&message).Error; err != nil {
		t.Fatal(err)
	}
	mutation := model.CloudAgentCanvasMutation{ID: run.ID + "-mutation", RunID: run.ID, UserID: run.UserID, CanvasID: "canvas", StepID: "step", BeforeSnapshotHash: "before", AfterSnapshotHash: "after", BeforeJSON: `{"nodes":[]}`, Status: "applied", CreatedAt: run.CreatedAt.Add(time.Minute)}
	if err := repo.db.Create(&mutation).Error; err != nil {
		t.Fatal(err)
	}
	session := model.CloudAgentPiSession{RunID: run.ID, UserID: run.UserID, SessionJSONL: "session\n", Revision: 1, UpdatedAt: run.CreatedAt}
	if err := repo.db.Create(&session).Error; err != nil {
		t.Fatal(err)
	}
	used, err := repo.agentPayloadBytes(run.UserID)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Create(&model.AgentStorageUsage{UserID: run.UserID, StoredBytes: used, UpdatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
}

func TestCompactCloudAgentRunPreservesArchiveReadsAndWindow(t *testing.T) {
	repo, _ := agentLifecycleRepositories(t, "sqlite")
	run := archiveTestRun("user", "run", "conversation", "completed")
	seedArchiveTestPayload(t, repo, run)

	freed, err := repo.CompactCloudAgentRun("user", run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if freed <= 0 {
		t.Fatalf("compact freed %d bytes", freed)
	}
	freedAgain, err := repo.CompactCloudAgentRun("user", run.ID)
	if err != nil || freedAgain != 0 {
		t.Fatalf("repeat compact freed=%d err=%v", freedAgain, err)
	}

	var archive model.CloudAgentHistoryArchive
	if err := repo.db.First(&archive, "run_id = ? AND user_id = ?", run.ID, "user").Error; err != nil {
		t.Fatal(err)
	}
	payload, err := decodeCloudAgentHistoryArchive(&archive)
	if err != nil || payload.StateJSON != run.StateJSON || len(payload.Events) != 45 || len(payload.Mutations) != 1 || payload.Mutations[0].BeforeJSON != `{"nodes":[]}` {
		t.Fatalf("archive payload events=%d mutations=%+v err=%v", len(payload.Events), payload.Mutations, err)
	}

	stored, err := repo.CloudAgent("user", run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.HistoryCompacted || len(stored.Journal) != CloudAgentJournalWindow || stored.Journal[0].Sequence != 6 || stored.Journal[len(stored.Journal)-1].Sequence != 45 {
		t.Fatalf("unexpected compacted journal: compacted=%v len=%d first=%d last=%d", stored.HistoryCompacted, len(stored.Journal), stored.Journal[0].Sequence, stored.Journal[len(stored.Journal)-1].Sequence)
	}
	if stored.StateJSON != run.StateJSON {
		t.Fatalf("compacted state was not restored: %q", stored.StateJSON)
	}
	if len(stored.Transcript) != 1 {
		t.Fatalf("compacted transcript length=%d", len(stored.Transcript))
	}
	if session, err := repo.CloudAgentPiSession("user", run.ID); err != nil || session.SessionJSONL != "session\n" {
		t.Fatalf("archived Pi session=%+v err=%v", session, err)
	}
	if records, err := repo.CloudAgentEventRecords("user", run.ID, 40, 10); err != nil || len(records) != 5 || records[0].Sequence != 41 {
		t.Fatalf("archived event page=%+v err=%v", records, err)
	}
	if records, err := repo.CloudAgentEventRecordsBefore("user", run.ID, 8, 3); err != nil || len(records) != 3 || records[0].Sequence != 5 || records[2].Sequence != 7 {
		t.Fatalf("archived event before page=%+v err=%v", records, err)
	}
	if count, err := repo.CloudAgentEventRecordCount("user", run.ID); err != nil || count != 45 {
		t.Fatalf("archived event count=%d err=%v", count, err)
	}
	used, err := repo.AgentStoredBytes("user")
	if err != nil || used != 0 {
		t.Fatalf("stored bytes after compact=%d err=%v", used, err)
	}
}

func TestAgentHistoryQuotaArchivesAcrossPages(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			testAgentHistoryQuotaArchivesAcrossPages(t, driver)
		})
	}
}

func testAgentHistoryQuotaArchivesAcrossPages(t *testing.T, driver string) {
	const mib = 1 << 20
	const growth = 128 << 10
	const writerID = "writer"
	for _, tc := range []struct {
		name         string
		policy       string
		ownerID      string
		storedBytes  int64
		emptyRuns    int
		reclaimSizes []int
	}{
		{"account", `{"resource":{"agentHistoryMB":1,"agentHistoryGlobalMB":4}}`, writerID, mib, 32, []int{2 * growth}},
		{"global", `{"resource":{"agentHistoryMB":4,"agentHistoryGlobalMB":1}}`, "other-user", mib, 64, []int{2 * growth}},
		{"lowered-account-limit", `{"resource":{"agentHistoryMB":1,"agentHistoryGlobalMB":4}}`, writerID, mib + growth, 0, []int{growth, growth}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, observer := agentLifecycleRepositories(t, driver)
			if err := repo.db.Create(&model.SystemSetting{Key: model.RuntimePolicySettingKey, ValueJSON: tc.policy}).Error; err != nil {
				t.Fatal(err)
			}
			old := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
			addRun := func(id, status, state string, updatedAt time.Time) {
				t.Helper()
				run := model.CloudAgentExecution{ID: id, UserID: tc.ownerID, Status: status, StateJSON: state, UpdatedAt: updatedAt}
				if err := repo.db.Create(&run).Error; err != nil {
					t.Fatal(err)
				}
			}
			for i := range tc.emptyRuns {
				addRun(fmt.Sprintf("empty-%02d", i), "completed", "", old)
			}
			var reclaimable int64
			for i, size := range tc.reclaimSizes {
				addRun(fmt.Sprintf("target-%d", i), "completed", strings.Repeat(" ", size-2)+"{}", old)
				reclaimable += int64(size)
			}
			addRun("untouched", "completed", "{}", old)
			addRun("running", "running", strings.Repeat(" ", int(tc.storedBytes-reclaimable)-4)+"{}", old)
			if err := repo.db.Create(&model.AgentStorageUsage{UserID: tc.ownerID, StoredBytes: tc.storedBytes}).Error; err != nil {
				t.Fatal(err)
			}

			assertStoredBytes := func(userID string, want int64) {
				t.Helper()
				accounted, err := observer.AgentStoredBytes(userID)
				if err != nil || accounted != want {
					t.Fatalf("%s accounted bytes = %d, want %d, error = %v", userID, accounted, want, err)
				}
				measured, err := observer.agentPayloadBytes(userID)
				if err != nil || measured != want {
					t.Fatalf("%s hot payload bytes = %d, want %d, error = %v", userID, measured, want, err)
				}
			}
			assertArchives := func(want int64) {
				t.Helper()
				for _, table := range []struct {
					model any
					where string
				}{
					{&model.CloudAgentHistoryArchive{}, "1 = 1"},
					{&model.CloudAgentExecution{}, "history_compacted = true"},
				} {
					var count int64
					if err := observer.db.Model(table.model).Where(table.where).Count(&count).Error; err != nil || count != want {
						t.Fatalf("%T archive count = %d, want %d, error = %v", table.model, count, want, err)
					}
				}
			}

			session := &model.CloudAgentPiSession{RunID: "new-session", UserID: writerID, SessionJSONL: strings.Repeat("x", 4*growth)}
			err := repo.SaveCloudAgentPiSession(session, 0)
			var quotaErr *kernel.AppError
			if !errors.As(err, &quotaErr) || quotaErr.Reason != kernel.ReasonAgentHistoryCapacityExceeded {
				t.Fatalf("insufficient reclaimable history: %v", err)
			}
			assertArchives(0)
			assertStoredBytes(tc.ownerID, tc.storedBytes)
			if tc.ownerID != writerID {
				assertStoredBytes(writerID, 0)
			}
			if _, err := observer.CloudAgentPiSession(writerID, session.RunID); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("failed write left a session: %v", err)
			}

			session.SessionJSONL = strings.Repeat("x", growth)
			if err := repo.SaveCloudAgentPiSession(session, 0); err != nil {
				t.Fatalf("write with reclaimable history: %v", err)
			}
			assertArchives(int64(tc.emptyRuns + len(tc.reclaimSizes)))
			ownerBytes := tc.storedBytes - reclaimable
			if tc.ownerID == writerID {
				ownerBytes += growth
			} else {
				assertStoredBytes(writerID, growth)
			}
			assertStoredBytes(tc.ownerID, ownerBytes)

			stored, err := observer.CloudAgentPiSession(writerID, session.RunID)
			if err != nil || stored.SessionJSONL != session.SessionJSONL {
				t.Fatalf("new session read failed: %v", err)
			}
			for i, size := range tc.reclaimSizes {
				run, err := observer.CloudAgent(tc.ownerID, fmt.Sprintf("target-%d", i))
				if err != nil || !run.HistoryCompacted || run.StateJSON != strings.Repeat(" ", size-2)+"{}" {
					t.Fatalf("archived run %d did not retain state: %v", i, err)
				}
			}
		})
	}
}

func TestDeleteCloudAgentConversationRemovesHotAndColdHistoryOnly(t *testing.T) {
	repo, _ := agentLifecycleRepositories(t, "sqlite")
	first := archiveTestRun("user", "run-1", "conversation", "completed")
	second := &model.CloudAgentExecution{ID: "run-2", UserID: "user", ConversationID: "conversation", Status: "completed", Revision: 1, StateJSON: `{"second":true}`, CreatedAt: time.Now().Add(-time.Hour), UpdatedAt: time.Now().Add(-time.Hour)}
	seedArchiveTestPayload(t, repo, first)
	if _, err := repo.CompactCloudAgentRun("user", first.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Create(second).Error; err != nil {
		t.Fatal(err)
	}
	used, err := repo.agentPayloadBytes("user")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Model(&model.AgentStorageUsage{}).Where("user_id = ?", "user").Update("stored_bytes", used).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Create(&model.Task{ID: first.ID, UserID: "user", Operation: "cloud_agent", Status: model.TaskStatusSucceeded}).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Create(&model.Task{ID: second.ID, UserID: "user", Operation: "cloud_agent", Status: model.TaskStatusSucceeded}).Error; err != nil {
		t.Fatal(err)
	}
	usedBefore, err := repo.AgentStoredBytes("user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DeleteCloudAgentConversation("user", "conversation"); err != nil {
		t.Fatal(err)
	}
	var runs int64
	if err := repo.db.Model(&model.CloudAgentExecution{}).Where("user_id = ?", "user").Count(&runs).Error; err != nil {
		t.Fatal(err)
	}
	var archives int64
	if err := repo.db.Model(&model.CloudAgentHistoryArchive{}).Where("user_id = ?", "user").Count(&archives).Error; err != nil {
		t.Fatal(err)
	}
	if runs != 0 || archives != 0 {
		t.Fatalf("conversation history remains runs=%d archives=%d", runs, archives)
	}
	var tasks int64
	if err := repo.db.Model(&model.Task{}).Where("user_id = ?", "user").Count(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if tasks != 2 {
		t.Fatalf("task audit rows deleted: %d", tasks)
	}
	usedAfter, err := repo.AgentStoredBytes("user")
	if err != nil || usedAfter != 0 || usedBefore <= usedAfter {
		t.Fatalf("stored bytes after delete=%d before=%d err=%v", usedAfter, usedBefore, err)
	}
}

func TestDeleteCloudAgentConversationRejectsActiveAndCrossUser(t *testing.T) {
	repo, _ := agentLifecycleRepositories(t, "sqlite")
	active := &model.CloudAgentExecution{ID: "active", UserID: "user", ConversationID: "conversation", Status: "running", Revision: 1, StateJSON: `{}`}
	if err := repo.db.Create(active).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DeleteCloudAgentConversation("user", "conversation"); err == nil {
		t.Fatal("active conversation deletion succeeded")
	}
	if _, err := repo.DeleteCloudAgentConversation("other", "conversation"); err != nil {
		t.Fatalf("cross-user deletion returned error: %v", err)
	}
	var count int64
	if err := repo.db.Model(&model.CloudAgentExecution{}).Where("id = ?", active.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("active run deleted count=%d err=%v", count, err)
	}
	if err := repo.db.First(&model.CloudAgentExecution{}, "id = ?", active.ID).Error; err != nil {
		t.Fatal(err)
	}
}
