package service

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupPerChannelAvailabilityTest(t *testing.T) {
	t.Helper()
	previousDB := model.DB
	previousSender := sendChannelAvailabilityEmail
	previousCache := common.MemoryCacheEnabled
	previousSetting := operationSettingSnapshotForTest()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	model.DB = db
	common.MemoryCacheEnabled = false
	require.NoError(t, db.AutoMigrate(
		&model.Channel{},
		&model.Ability{},
		&model.ChannelAvailabilityState{},
		&model.ChannelAvailabilityChannelState{},
		&model.ChannelAvailabilityNotificationEvent{},
	))
	recipientsJSON, err := common.Marshal([]string{"admin@example.com"})
	require.NoError(t, err)
	require.True(t, config.GlobalConfig.Update("monitor_setting", map[string]string{
		"channel_availability_notify_enabled":    "true",
		"channel_availability_notify_recipients": string(recipientsJSON),
	}))
	t.Cleanup(func() {
		model.DB = previousDB
		common.MemoryCacheEnabled = previousCache
		sendChannelAvailabilityEmail = previousSender
		restoreOperationSettingForTest(previousSetting)
	})
}

func TestEvaluateChannelAvailabilityNotifiesEachChannelEdgeIndependently(t *testing.T) {
	setupPerChannelAvailabilityTest(t)
	channels := []model.Channel{
		{Name: "primary", Status: common.ChannelStatusEnabled},
		{Name: "backup", Status: common.ChannelStatusEnabled},
	}
	require.NoError(t, model.DB.Create(&channels).Error)
	require.NoError(t, model.InitializeChannelAvailabilityState())

	var subjects []string
	var contents []string
	sendChannelAvailabilityEmail = func(subject, _, content string) error {
		subjects = append(subjects, subject)
		contents = append(contents, content)
		return nil
	}
	for index := range channels {
		require.NoError(t, model.DB.Model(&model.Channel{}).
			Where("id = ?", channels[index].Id).
			Update("status", common.ChannelStatusAutoDisabled).Error)
	}

	result, err := EvaluateChannelAvailability(ChannelAvailabilitySourceAutomaticDisable, []ChannelAvailabilityRelatedChannel{
		{ID: channels[0].Id, Name: channels[0].Name},
		{ID: channels[1].Id, Name: channels[1].Name},
	})
	require.NoError(t, err)
	assert.Len(t, result.Transitions, 2)
	assert.Len(t, result.Deliveries, 2)
	assert.Len(t, subjects, 2)
	assert.True(t, strings.Contains(subjects[0], "primary") || strings.Contains(subjects[1], "primary"))
	assert.True(t, strings.Contains(subjects[0], "backup") || strings.Contains(subjects[1], "backup"))
	for index, subject := range subjects {
		if strings.Contains(subject, "primary") {
			assert.Contains(t, contents[index], "primary")
			assert.NotContains(t, contents[index], "backup")
		} else {
			assert.Contains(t, contents[index], "backup")
			assert.NotContains(t, contents[index], "primary")
		}
	}
	assert.False(t, result.Transitions[0].ToAvailable)
	assert.False(t, result.Transitions[1].ToAvailable)

	result, err = EvaluateChannelAvailability(ChannelAvailabilitySourceAutomaticDisable, []ChannelAvailabilityRelatedChannel{
		{ID: channels[0].Id, Name: channels[0].Name},
		{ID: channels[1].Id, Name: channels[1].Name},
	})
	require.NoError(t, err)
	assert.Empty(t, result.Transitions)
	assert.Len(t, subjects, 2)

	require.NoError(t, model.DB.Model(&model.Channel{}).
		Where("id = ?", channels[0].Id).
		Update("status", common.ChannelStatusEnabled).Error)
	result, err = EvaluateChannelAvailability(ChannelAvailabilitySourceOther, []ChannelAvailabilityRelatedChannel{{
		ID: channels[0].Id, Name: channels[0].Name,
	}})
	require.NoError(t, err)
	require.Len(t, result.Transitions, 1)
	assert.True(t, result.Transitions[0].ToAvailable)
	assert.Len(t, subjects, 3)

	var events []model.ChannelAvailabilityNotificationEvent
	require.NoError(t, model.DB.Order("notification_revision asc").Find(&events).Error)
	require.Len(t, events, 3)
	assert.Equal(t, channels[0].Id, events[0].ChannelID)
	assert.Equal(t, channels[1].Id, events[1].ChannelID)
	assert.Equal(t, channels[0].Id, events[2].ChannelID)
}

func TestEvaluateChannelAvailabilityTreatsMultiKeyPartialFailureAsAvailable(t *testing.T) {
	setupPerChannelAvailabilityTest(t)
	channel := model.Channel{
		Name:   "multi",
		Key:    "key-one\nkey-two",
		Status: common.ChannelStatusEnabled,
		ChannelInfo: model.ChannelInfo{
			IsMultiKey:   true,
			MultiKeySize: 2,
		},
	}
	require.NoError(t, model.DB.Create(&channel).Error)
	require.NoError(t, model.InitializeChannelAvailabilityState())

	deliveries := 0
	sendChannelAvailabilityEmail = func(_, _, _ string) error {
		deliveries++
		return nil
	}
	assert.True(t, model.UpdateChannelStatus(channel.Id, "key-one", common.ChannelStatusAutoDisabled, "failed"))
	result, err := EvaluateChannelAvailability(ChannelAvailabilitySourceAutomaticDisable, []ChannelAvailabilityRelatedChannel{{
		ID: channel.Id, Name: channel.Name,
	}})
	require.NoError(t, err)
	assert.Empty(t, result.Transitions)
	assert.Zero(t, deliveries)

	assert.True(t, model.UpdateChannelStatus(channel.Id, "key-two", common.ChannelStatusAutoDisabled, "failed"))
	result, err = EvaluateChannelAvailability(ChannelAvailabilitySourceAutomaticDisable, []ChannelAvailabilityRelatedChannel{{
		ID: channel.Id, Name: channel.Name,
	}})
	require.NoError(t, err)
	require.Len(t, result.Transitions, 1)
	assert.False(t, result.Transitions[0].ToAvailable)
	assert.Equal(t, 1, deliveries)

	assert.True(t, model.UpdateChannelStatus(channel.Id, "key-one", common.ChannelStatusEnabled, ""))
	result, err = EvaluateChannelAvailability(ChannelAvailabilitySourceOther, []ChannelAvailabilityRelatedChannel{{
		ID: channel.Id, Name: channel.Name,
	}})
	require.NoError(t, err)
	require.Len(t, result.Transitions, 1)
	assert.True(t, result.Transitions[0].ToAvailable)
	assert.Equal(t, 2, deliveries)

	result, err = EvaluateChannelAvailability(ChannelAvailabilitySourceOther, []ChannelAvailabilityRelatedChannel{{
		ID: channel.Id, Name: channel.Name,
	}})
	require.NoError(t, err)
	assert.Empty(t, result.Transitions)
	assert.Equal(t, 2, deliveries)
}

func TestEvaluateChannelAvailabilityReconcilesDeletedChannelsOnEmptyRelatedSet(t *testing.T) {
	setupPerChannelAvailabilityTest(t)
	channel := model.Channel{Name: "to-delete", Status: common.ChannelStatusEnabled}
	require.NoError(t, model.DB.Create(&channel).Error)
	require.NoError(t, model.InitializeChannelAvailabilityState())
	require.NoError(t, model.DB.Delete(&channel).Error)

	deliveries := 0
	var subject string
	sendChannelAvailabilityEmail = func(value, _, _ string) error {
		deliveries++
		subject = value
		return nil
	}
	result, err := EvaluateChannelAvailability(ChannelAvailabilitySourceDelete, nil)
	require.NoError(t, err)
	require.Len(t, result.Transitions, 1)
	assert.False(t, result.Transitions[0].ToAvailable)
	assert.Equal(t, 1, deliveries)
	assert.Contains(t, subject, "to-delete")

	result, err = EvaluateChannelAvailability(ChannelAvailabilitySourceHealthCheckPartial, nil)
	require.NoError(t, err)
	assert.Empty(t, result.Transitions)
	assert.Equal(t, 1, deliveries)
}
