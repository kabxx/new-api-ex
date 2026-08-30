package model

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type legacyChannelAvailabilityNotificationEvent struct {
	ID                   int64 `gorm:"primaryKey;autoIncrement"`
	NotificationRevision int64 `gorm:"uniqueIndex;not null"`
	FromAvailable        bool
	ToAvailable          bool
	EnabledCount         int64
	TotalCount           int64
	Source               string
	RelatedChannelsJSON  string
	RecipientsJSON       string
	Status               string `gorm:"index;not null"`
	Owner                string
	LeaseUntil           int64 `gorm:"index"`
	ResultJSON           string
	CreatedAt            int64
	CompletedAt          int64
}

func (legacyChannelAvailabilityNotificationEvent) TableName() string {
	return "channel_availability_notification_events"
}

func TestChannelAvailabilitySequenceStartsAfterExistingEventsWhenStateRowMissing(t *testing.T) {
	previousDB := DB
	previousMainDB := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		DB = previousDB
		common.SetMainDatabaseType(previousMainDB)
	})
	require.NoError(t, db.AutoMigrate(
		&Channel{},
		&Ability{},
		&ChannelAvailabilityState{},
		&ChannelAvailabilityChannelState{},
		&ChannelAvailabilityNotificationEvent{},
	))
	channel := Channel{Name: "primary", Status: common.ChannelStatusEnabled}
	require.NoError(t, db.Create(&channel).Error)
	require.NoError(t, InitializeChannelAvailabilityState())
	require.NoError(t, db.Create(&ChannelAvailabilityNotificationEvent{
		NotificationRevision: 7,
		ChannelID:            channel.Id,
		Status:               ChannelAvailabilityEventCompleted,
	}).Error)
	require.NoError(t, db.Delete(&ChannelAvailabilityState{}, "id = ?", channelAvailabilityStateID).Error)
	require.NoError(t, db.Model(&Channel{}).Where("id = ?", channel.Id).Update("status", common.ChannelStatusAutoDisabled).Error)

	event, err := ReconcileChannelAvailabilityNotificationForChannel(ChannelAvailabilityNotificationInput{
		ChannelID:      channel.Id,
		ChannelName:    channel.Name,
		Notify:         true,
		RecipientsJSON: `[]`,
	})
	require.NoError(t, err)
	require.NotNil(t, event)
	require.Equal(t, int64(8), event.NotificationRevision)
}

func TestInitializeChannelAvailabilityCancelsLegacyAggregateEvents(t *testing.T) {
	previousDB := DB
	previousMainDB := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		_ = sqlDB.Close()
		DB = previousDB
		common.SetMainDatabaseType(previousMainDB)
	})
	require.NoError(t, db.AutoMigrate(
		&Channel{},
		&Ability{},
		&ChannelAvailabilityState{},
		&ChannelAvailabilityChannelState{},
		&ChannelAvailabilityNotificationEvent{},
	))
	require.NoError(t, db.Create(&ChannelAvailabilityNotificationEvent{
		NotificationRevision: 1,
		Status:               ChannelAvailabilityEventPending,
	}).Error)
	require.NoError(t, InitializeChannelAvailabilityState())
	var event ChannelAvailabilityNotificationEvent
	require.NoError(t, db.First(&event).Error)
	require.Equal(t, ChannelAvailabilityEventCancelled, event.Status)
}

func TestInitializeChannelAvailabilityKeepsLegacyEventsUntilChannelStateMigration(t *testing.T) {
	previousDB := DB
	previousMainDB := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		_ = sqlDB.Close()
		DB = previousDB
		common.SetMainDatabaseType(previousMainDB)
	})
	require.NoError(t, db.AutoMigrate(&Channel{}, &Ability{}, &ChannelAvailabilityState{}, &ChannelAvailabilityNotificationEvent{}))
	require.NoError(t, db.Create(&ChannelAvailabilityNotificationEvent{
		NotificationRevision: 1,
		Status:               ChannelAvailabilityEventPending,
	}).Error)
	require.NoError(t, InitializeChannelAvailabilityState())
	var event ChannelAvailabilityNotificationEvent
	require.NoError(t, db.First(&event).Error)
	require.Equal(t, ChannelAvailabilityEventPending, event.Status)
}

func TestLegacyAvailabilityEventWriteOmitsUnmigratedChannelColumns(t *testing.T) {
	previousDB := DB
	previousMainDB := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		_ = sqlDB.Close()
		DB = previousDB
		common.SetMainDatabaseType(previousMainDB)
	})
	require.NoError(t, db.AutoMigrate(
		&Channel{},
		&Ability{},
		&ChannelAvailabilityState{},
		&ChannelAvailabilityChannelState{},
		&legacyChannelAvailabilityNotificationEvent{},
	))
	require.NoError(t, InitializeChannelAvailabilityState())
	channel := Channel{Name: "legacy", Status: common.ChannelStatusEnabled}
	require.NoError(t, db.Create(&channel).Error)
	event, err := ReconcileChannelAvailabilityNotification(ChannelAvailabilityNotificationInput{
		Notify:         true,
		Source:         "legacy migration",
		RecipientsJSON: `[]`,
	})
	require.NoError(t, err)
	require.NotNil(t, event)
	require.Equal(t, int64(1), event.NotificationRevision)
	var stored legacyChannelAvailabilityNotificationEvent
	require.NoError(t, db.First(&stored, event.ID).Error)
	require.Equal(t, ChannelAvailabilityEventPending, stored.Status)
	claimed, err := ClaimNextChannelAvailabilityNotificationEvent("legacy-owner", 100)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.Equal(t, event.ID, claimed.ID)
	require.Equal(t, ChannelAvailabilityEventProcessing, claimed.Status)
}

func TestInitializeChannelAvailabilityKeepsLegacyEventsDuringEventColumnMigration(t *testing.T) {
	previousDB := DB
	previousMainDB := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		_ = sqlDB.Close()
		DB = previousDB
		common.SetMainDatabaseType(previousMainDB)
	})
	require.NoError(t, db.AutoMigrate(
		&Channel{},
		&Ability{},
		&ChannelAvailabilityState{},
		&ChannelAvailabilityChannelState{},
	))
	// Simulate the short interval during an online migration where the new
	// per-channel table exists but the legacy event table has not received its
	// channel_id column yet.
	require.NoError(t, db.Exec(`CREATE TABLE channel_availability_notification_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		notification_revision INTEGER NOT NULL UNIQUE,
		from_available BOOLEAN,
		to_available BOOLEAN,
		enabled_count INTEGER,
		total_count INTEGER,
		source TEXT,
		related_channels_json TEXT,
		recipients_json TEXT,
		status TEXT NOT NULL,
		owner TEXT,
		lease_until INTEGER,
		result_json TEXT,
		created_at INTEGER,
		completed_at INTEGER
	)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO channel_availability_notification_events (notification_revision, status) VALUES (1, 'pending')`).Error)
	require.NoError(t, InitializeChannelAvailabilityState())
	var event struct {
		Status string
	}
	require.NoError(t, db.Table("channel_availability_notification_events").Select("status").First(&event).Error)
	require.Equal(t, ChannelAvailabilityEventPending, event.Status)
}

func TestChannelAvailabilityConcurrentReconcileUsesOneEdgeWithSQLiteConnections(t *testing.T) {
	previousDB := DB
	previousMainDB := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "availability.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(8)
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		_ = sqlDB.Close()
		DB = previousDB
		common.SetMainDatabaseType(previousMainDB)
	})
	require.NoError(t, db.AutoMigrate(
		&Channel{},
		&Ability{},
		&ChannelAvailabilityState{},
		&ChannelAvailabilityChannelState{},
		&ChannelAvailabilityNotificationEvent{},
	))
	channel := Channel{Name: "primary", Status: common.ChannelStatusEnabled}
	require.NoError(t, db.Create(&channel).Error)
	require.NoError(t, InitializeChannelAvailabilityState())
	require.NoError(t, db.Model(&Channel{}).Where("id = ?", channel.Id).
		Update("status", common.ChannelStatusAutoDisabled).Error)

	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, reconcileErr := ReconcileChannelAvailabilityNotificationForChannel(ChannelAvailabilityNotificationInput{
				ChannelID:      channel.Id,
				ChannelName:    channel.Name,
				Notify:         true,
				RecipientsJSON: `[]`,
			})
			if reconcileErr != nil {
				errs <- reconcileErr
			}
		}()
	}
	wg.Wait()
	close(errs)
	for reconcileErr := range errs {
		require.NoError(t, reconcileErr)
	}
	var eventCount int64
	require.NoError(t, db.Model(&ChannelAvailabilityNotificationEvent{}).Count(&eventCount).Error)
	require.Equal(t, int64(1), eventCount)
}

func TestChannelAvailabilitySyncPreservesPendingPerChannelEdge(t *testing.T) {
	previousDB := DB
	previousMainDB := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		_ = sqlDB.Close()
		DB = previousDB
		common.SetMainDatabaseType(previousMainDB)
	})
	require.NoError(t, db.AutoMigrate(
		&Channel{},
		&Ability{},
		&ChannelAvailabilityState{},
		&ChannelAvailabilityChannelState{},
		&ChannelAvailabilityNotificationEvent{},
	))
	channel := Channel{Name: "primary", Status: common.ChannelStatusAutoDisabled}
	require.NoError(t, db.Create(&channel).Error)
	require.NoError(t, InitializeChannelAvailabilityState())
	require.NoError(t, db.Model(&Channel{}).Where("id = ?", channel.Id).
		Update("status", common.ChannelStatusEnabled).Error)
	event, err := ReconcileChannelAvailabilityNotificationForChannel(ChannelAvailabilityNotificationInput{
		ChannelID:      channel.Id,
		ChannelName:    channel.Name,
		Notify:         true,
		RecipientsJSON: `[]`,
	})
	require.NoError(t, err)
	require.NotNil(t, event)

	// The channel changes again before the queued recovery is delivered. A
	// startup/baseline sync must update the observed state without erasing the
	// pending edge marker.
	require.NoError(t, db.Model(&Channel{}).Where("id = ?", channel.Id).
		Update("status", common.ChannelStatusAutoDisabled).Error)
	require.NoError(t, SyncChannelAvailabilityState())
	var state ChannelAvailabilityChannelState
	require.NoError(t, db.First(&state, "channel_id = ?", channel.Id).Error)
	require.True(t, state.Available == false)
	require.True(t, state.NotifiedAvailable, "pending recovery edge must remain acknowledged")

	require.NoError(t, db.Model(&Channel{}).Where("id = ?", channel.Id).
		Update("status", common.ChannelStatusEnabled).Error)
	_, err = ReconcileChannelAvailabilityNotificationForChannel(ChannelAvailabilityNotificationInput{
		ChannelID:      channel.Id,
		ChannelName:    channel.Name,
		Notify:         true,
		RecipientsJSON: `[]`,
	})
	require.NoError(t, err)
	var eventCount int64
	require.NoError(t, db.Model(&ChannelAvailabilityNotificationEvent{}).Count(&eventCount).Error)
	require.Equal(t, int64(1), eventCount, "the pending recovery must not be duplicated")
}
