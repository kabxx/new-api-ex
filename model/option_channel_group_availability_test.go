package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestAvailabilityNotificationTogglesValidateAndCancelIndependentScopes(t *testing.T) {
	previousDB := DB
	previousOptionMap := common.OptionMap
	previousSetting := operation_setting.GetMonitorSettingSnapshot()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	DB = db
	common.OptionMap = make(map[string]string)
	require.NoError(t, db.AutoMigrate(
		&Option{},
		&Channel{},
		&Ability{},
		&ChannelAvailabilityState{},
		&ChannelAvailabilityChannelState{},
		&ChannelAvailabilityGroupState{},
		&ChannelAvailabilityNotificationEvent{},
	))
	require.True(t, config.GlobalConfig.Update("monitor_setting", map[string]string{
		"channel_availability_notify_enabled":       "false",
		"channel_group_availability_notify_enabled": "false",
		"channel_availability_notify_recipients":    `[]`,
	}))
	t.Cleanup(func() {
		DB = previousDB
		common.OptionMap = previousOptionMap
		recipients, _ := common.Marshal(previousSetting.ChannelAvailabilityNotifyRecipients)
		config.GlobalConfig.Update("monitor_setting", map[string]string{
			"channel_availability_notify_enabled":       common.Interface2String(previousSetting.ChannelAvailabilityNotifyEnabled),
			"channel_group_availability_notify_enabled": common.Interface2String(previousSetting.ChannelGroupAvailabilityNotifyEnabled),
			"channel_availability_notify_recipients":    string(recipients),
		})
	})

	require.Error(t, UpdateOptionsBulk(map[string]string{
		"monitor_setting.channel_group_availability_notify_enabled": "true",
	}))
	var optionCount int64
	require.NoError(t, db.Model(&Option{}).Count(&optionCount).Error)
	assert.Zero(t, optionCount)

	channel := Channel{Name: "primary", Group: "alpha", Status: common.ChannelStatusEnabled}
	require.NoError(t, db.Create(&channel).Error)
	require.NoError(t, InitializeChannelAvailabilityState())
	require.NoError(t, UpdateOptionsBulk(map[string]string{
		"monitor_setting.channel_availability_notify_enabled":       "true",
		"monitor_setting.channel_group_availability_notify_enabled": "true",
		"monitor_setting.channel_availability_notify_recipients":    `["admin@example.com"]`,
	}))
	setting := operation_setting.GetMonitorSettingSnapshot()
	assert.True(t, setting.ChannelAvailabilityNotifyEnabled)
	assert.True(t, setting.ChannelGroupAvailabilityNotifyEnabled)

	require.NoError(t, db.Model(&channel).Update("status", common.ChannelStatusAutoDisabled).Error)
	channelEvent, err := ReconcileChannelAvailabilityNotificationForChannel(ChannelAvailabilityNotificationInput{
		ChannelID:      channel.Id,
		ChannelName:    channel.Name,
		Notify:         true,
		RecipientsJSON: `["admin@example.com"]`,
	})
	require.NoError(t, err)
	require.NotNil(t, channelEvent)
	groupEvents, err := ReconcileChannelAvailabilityGroupNotifications(ChannelAvailabilityGroupNotificationInput{
		Notify:              true,
		TriggeredChannelIDs: []int{channel.Id},
		RecipientsJSON:      `["admin@example.com"]`,
	})
	require.NoError(t, err)
	require.Len(t, groupEvents, 1)

	require.NoError(t, UpdateOptionsBulk(map[string]string{
		"monitor_setting.channel_group_availability_notify_enabled": "false",
	}))
	var storedChannelEvent ChannelAvailabilityNotificationEvent
	var storedGroupEvent ChannelAvailabilityNotificationEvent
	require.NoError(t, db.First(&storedChannelEvent, channelEvent.ID).Error)
	require.NoError(t, db.First(&storedGroupEvent, groupEvents[0].ID).Error)
	assert.Equal(t, ChannelAvailabilityEventPending, storedChannelEvent.Status)
	assert.Equal(t, ChannelAvailabilityEventCancelled, storedGroupEvent.Status)
	setting = operation_setting.GetMonitorSettingSnapshot()
	assert.True(t, setting.ChannelAvailabilityNotifyEnabled)
	assert.False(t, setting.ChannelGroupAvailabilityNotifyEnabled)

	require.NoError(t, UpdateOptionsBulk(map[string]string{
		"monitor_setting.channel_availability_notify_enabled": "false",
	}))
	require.NoError(t, db.First(&storedChannelEvent, channelEvent.ID).Error)
	assert.Equal(t, ChannelAvailabilityEventCancelled, storedChannelEvent.Status)
}
