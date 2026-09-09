package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type legacyChannelAvailabilityNotificationEventForScopeMigration struct {
	ID                   int64 `gorm:"primaryKey;autoIncrement"`
	NotificationRevision int64 `gorm:"uniqueIndex;not null"`
	ChannelID            int   `gorm:"index;not null;default:0"`
	ChannelName          string
	FromAvailable        bool
	ToAvailable          bool
	EnabledCount         int64
	TotalCount           int64
	Source               string
	RelatedChannelsJSON  string `gorm:"type:text"`
	RecipientsJSON       string `gorm:"type:text"`
	Status               string `gorm:"index;not null"`
	Owner                string `gorm:"index"`
	LeaseUntil           int64  `gorm:"index"`
	ResultJSON           string `gorm:"type:text"`
	CreatedAt            int64
	CompletedAt          int64
}

func (legacyChannelAvailabilityNotificationEventForScopeMigration) TableName() string {
	return "channel_availability_notification_events"
}

func setupChannelAvailabilityGroupStateTestDB(t *testing.T) {
	t.Helper()
	previousDB := DB
	previousMainDB := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	require.NoError(t, db.AutoMigrate(
		&Channel{},
		&Ability{},
		&ChannelAvailabilityState{},
		&ChannelAvailabilityChannelState{},
		&ChannelAvailabilityGroupState{},
		&ChannelAvailabilityNotificationEvent{},
	))
	t.Cleanup(func() {
		_ = sqlDB.Close()
		DB = previousDB
		common.SetMainDatabaseType(previousMainDB)
	})
}

func TestChannelAvailabilityGroupQueuesOnlyLastOutageAndFirstRecovery(t *testing.T) {
	setupChannelAvailabilityGroupStateTestDB(t)
	channels := []Channel{
		{Name: "primary", Group: "alpha", Status: common.ChannelStatusEnabled},
		{Name: "secondary", Group: "alpha", Status: common.ChannelStatusEnabled},
	}
	require.NoError(t, DB.Create(&channels).Error)
	require.NoError(t, InitializeChannelAvailabilityState())

	require.NoError(t, DB.Model(&channels[0]).Update("status", common.ChannelStatusAutoDisabled).Error)
	events, err := ReconcileChannelAvailabilityGroupNotifications(ChannelAvailabilityGroupNotificationInput{
		Notify:              true,
		Source:              "health check",
		TriggeredChannelIDs: []int{channels[0].Id},
		RecipientsJSON:      `["admin@example.com"]`,
	})
	require.NoError(t, err)
	assert.Empty(t, events, "one healthy member keeps the group available")

	var state ChannelAvailabilityGroupState
	require.NoError(t, DB.First(&state, "group_name = ?", "alpha").Error)
	assert.True(t, state.Available)
	assert.Equal(t, int64(1), state.EnabledCount)
	assert.Equal(t, int64(2), state.TotalCount)

	require.NoError(t, DB.Model(&channels[1]).Update("status", common.ChannelStatusAutoDisabled).Error)
	events, err = ReconcileChannelAvailabilityGroupNotifications(ChannelAvailabilityGroupNotificationInput{
		Notify:              true,
		Source:              "health check",
		TriggeredChannelIDs: []int{channels[1].Id},
		RecipientsJSON:      `["admin@example.com"]`,
	})
	require.NoError(t, err)
	require.Len(t, events, 1)
	outage := events[0]
	assert.Equal(t, ChannelAvailabilityEventScopeGroup, outage.Scope)
	assert.Equal(t, "alpha", outage.GroupName)
	assert.True(t, outage.FromAvailable)
	assert.False(t, outage.ToAvailable)
	assert.Equal(t, int64(0), outage.EnabledCount)
	assert.Equal(t, int64(2), outage.TotalCount)
	var related []ChannelAvailabilityGroupMember
	require.NoError(t, common.UnmarshalJsonStr(outage.RelatedChannelsJSON, &related))
	require.Len(t, related, 2)
	assert.Equal(t, channels[1].Id, related[0].ID)
	assert.True(t, related[0].Triggered)
	assert.False(t, related[1].Triggered)

	require.NoError(t, DB.Model(&channels[0]).Update("status", common.ChannelStatusEnabled).Error)
	events, err = ReconcileChannelAvailabilityGroupNotifications(ChannelAvailabilityGroupNotificationInput{
		Notify:              true,
		Source:              "manual channel status change",
		TriggeredChannelIDs: []int{channels[0].Id},
		RecipientsJSON:      `["admin@example.com"]`,
	})
	require.NoError(t, err)
	require.Len(t, events, 1)
	recovery := events[0]
	assert.False(t, recovery.FromAvailable)
	assert.True(t, recovery.ToAvailable)
	assert.Equal(t, int64(1), recovery.EnabledCount)
}

func TestChannelAvailabilityGroupHandlesMultiGroupMoveAndDeletion(t *testing.T) {
	setupChannelAvailabilityGroupStateTestDB(t)
	channels := []Channel{
		{Name: "multi-group", Group: "alpha, beta, alpha, ", Status: common.ChannelStatusEnabled},
		{Name: "alpha-backup", Group: "alpha", Status: common.ChannelStatusEnabled},
	}
	require.NoError(t, DB.Create(&channels).Error)
	require.NoError(t, InitializeChannelAvailabilityState())

	require.NoError(t, DB.Model(&channels[0]).Update("group", "gamma").Error)
	events, err := ReconcileChannelAvailabilityGroupNotifications(ChannelAvailabilityGroupNotificationInput{
		Notify:              true,
		Source:              "channel state change",
		TriggeredChannelIDs: []int{channels[0].Id},
		RecipientsJSON:      `[]`,
	})
	require.NoError(t, err)
	require.Len(t, events, 2)
	byGroup := make(map[string]*ChannelAvailabilityNotificationEvent)
	for _, event := range events {
		byGroup[event.GroupName] = event
	}
	assert.NotContains(t, byGroup, "alpha", "alpha remains available through its backup")
	require.Contains(t, byGroup, "beta")
	assert.False(t, byGroup["beta"].ToAvailable)
	require.Contains(t, byGroup, "gamma")
	assert.True(t, byGroup["gamma"].ToAvailable)
	var removed []ChannelAvailabilityGroupMember
	require.NoError(t, common.UnmarshalJsonStr(byGroup["beta"].RelatedChannelsJSON, &removed))
	require.Len(t, removed, 1)
	assert.True(t, removed[0].Removed)
	assert.True(t, removed[0].Triggered)

	require.NoError(t, DB.Delete(&channels[1]).Error)
	events, err = ReconcileChannelAvailabilityGroupNotifications(ChannelAvailabilityGroupNotificationInput{
		Notify:              true,
		Source:              "channel deleted",
		TriggeredChannelIDs: []int{channels[1].Id},
		RecipientsJSON:      `[]`,
	})
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "alpha", events[0].GroupName)
	assert.False(t, events[0].ToAvailable)
	assert.Equal(t, int64(0), events[0].TotalCount)
	var tombstone ChannelAvailabilityGroupState
	require.NoError(t, DB.First(&tombstone, "group_name = ?", "alpha").Error)
	assert.JSONEq(t, `[]`, tombstone.ChannelsJSON, "the queued event retains removed members; the state snapshot should reflect the now-empty group")
}

func TestInitializeChannelAvailabilityGroupStateEstablishesQuietBaseline(t *testing.T) {
	setupChannelAvailabilityGroupStateTestDB(t)
	require.NoError(t, DB.Create(&Channel{
		Name:   "primary",
		Group:  "alpha",
		Status: common.ChannelStatusEnabled,
	}).Error)
	require.NoError(t, InitializeChannelAvailabilityState())

	events, err := ReconcileChannelAvailabilityGroupNotifications(ChannelAvailabilityGroupNotificationInput{
		Notify:         true,
		RecipientsJSON: `[]`,
	})
	require.NoError(t, err)
	assert.Empty(t, events)
	var state ChannelAvailabilityGroupState
	require.NoError(t, DB.First(&state, "group_name = ?", "alpha").Error)
	assert.True(t, state.Available)
	assert.True(t, state.NotifiedAvailable)
}

func TestChannelAvailabilityGroupUsesMultiKeyEffectiveAvailability(t *testing.T) {
	setupChannelAvailabilityGroupStateTestDB(t)
	channel := Channel{
		Name:   "multi-key",
		Group:  "alpha",
		Key:    "key-one\nkey-two",
		Status: common.ChannelStatusEnabled,
		ChannelInfo: ChannelInfo{
			IsMultiKey:   true,
			MultiKeySize: 2,
		},
	}
	require.NoError(t, DB.Create(&channel).Error)
	require.NoError(t, InitializeChannelAvailabilityState())

	assert.True(t, UpdateChannelStatus(channel.Id, "key-one", common.ChannelStatusAutoDisabled, "failed"))
	events, err := ReconcileChannelAvailabilityGroupNotifications(ChannelAvailabilityGroupNotificationInput{Notify: true})
	require.NoError(t, err)
	assert.Empty(t, events)

	assert.True(t, UpdateChannelStatus(channel.Id, "key-two", common.ChannelStatusAutoDisabled, "failed"))
	events, err = ReconcileChannelAvailabilityGroupNotifications(ChannelAvailabilityGroupNotificationInput{Notify: true})
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.False(t, events[0].ToAvailable)
}

func TestChannelAvailabilityEventScopeMigrationDefaultsLegacyRowsToChannel(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&legacyChannelAvailabilityNotificationEventForScopeMigration{}))
	require.NoError(t, db.Create(&legacyChannelAvailabilityNotificationEventForScopeMigration{
		NotificationRevision: 1,
		ChannelID:            7,
		ChannelName:          "legacy",
		Status:               ChannelAvailabilityEventPending,
	}).Error)

	require.NoError(t, db.AutoMigrate(&ChannelAvailabilityNotificationEvent{}))
	var event ChannelAvailabilityNotificationEvent
	require.NoError(t, db.First(&event).Error)
	assert.Equal(t, ChannelAvailabilityEventScopeChannel, event.Scope)
	assert.Empty(t, event.GroupName)
}
