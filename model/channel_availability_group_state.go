package model

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ChannelAvailabilityGroupState stores the most recent availability and
// membership snapshot for one routing group. A group stays available while at
// least one member channel has a usable downstream.
type ChannelAvailabilityGroupState struct {
	GroupName         string `gorm:"primaryKey;size:64"`
	Available         bool
	NotifiedAvailable bool
	EnabledCount      int64
	TotalCount        int64
	Revision          int64
	ChannelsJSON      string `gorm:"type:text"`
	UpdatedAt         int64
}

type ChannelAvailabilityGroupMember struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Triggered bool   `json:"triggered,omitempty"`
	Removed   bool   `json:"removed,omitempty"`
}

type ChannelAvailabilityGroupSnapshot struct {
	GroupName    string
	Available    bool
	EnabledCount int64
	TotalCount   int64
	Channels     []ChannelAvailabilityGroupMember
}

type ChannelAvailabilityGroupNotificationInput struct {
	Notify              bool
	Source              string
	TriggeredChannelIDs []int
	RecipientsJSON      string
}

var ErrChannelAvailabilityGroupStateUnavailable = errors.New("channel availability group state table is unavailable")

func channelAvailabilityGroupStateTableExists(db *gorm.DB) bool {
	return db != nil && db.Migrator().HasTable(&ChannelAvailabilityGroupState{})
}

func ChannelAvailabilityGroupNotificationStorageAvailable() bool {
	return channelAvailabilityGroupStateTableExists(DB) &&
		channelAvailabilityNotificationStorageAvailable(DB) &&
		channelAvailabilityNotificationScopeColumnsAvailable(DB)
}

func normalizedChannelAvailabilityGroups(channel *Channel) []string {
	if channel == nil {
		return nil
	}
	groups := make([]string, 0)
	seen := make(map[string]struct{})
	for _, rawGroup := range channel.GetGroups() {
		group := strings.TrimSpace(rawGroup)
		if group == "" {
			continue
		}
		if _, ok := seen[group]; ok {
			continue
		}
		seen[group] = struct{}{}
		groups = append(groups, group)
	}
	sort.Strings(groups)
	return groups
}

func getChannelAvailabilityGroupSnapshotsWithDB(db *gorm.DB) (map[string]ChannelAvailabilityGroupSnapshot, error) {
	var channels []Channel
	if err := db.Order("id asc").Find(&channels).Error; err != nil {
		return nil, err
	}
	snapshots := make(map[string]ChannelAvailabilityGroupSnapshot)
	for index := range channels {
		channel := &channels[index]
		channelSnapshot := channelAvailabilitySnapshotFromChannel(channel)
		member := ChannelAvailabilityGroupMember{
			ID:        channel.Id,
			Name:      channel.Name,
			Available: channelSnapshot.Available,
		}
		for _, groupName := range normalizedChannelAvailabilityGroups(channel) {
			snapshot := snapshots[groupName]
			snapshot.GroupName = groupName
			snapshot.TotalCount++
			if member.Available {
				snapshot.EnabledCount++
			}
			snapshot.Channels = append(snapshot.Channels, member)
			snapshots[groupName] = snapshot
		}
	}
	for groupName, snapshot := range snapshots {
		snapshot.Available = snapshot.EnabledCount > 0
		sort.Slice(snapshot.Channels, func(i, j int) bool {
			return snapshot.Channels[i].ID < snapshot.Channels[j].ID
		})
		snapshots[groupName] = snapshot
	}
	return snapshots, nil
}

func encodeChannelAvailabilityGroupMembers(members []ChannelAvailabilityGroupMember) (string, error) {
	if members == nil {
		members = []ChannelAvailabilityGroupMember{}
	}
	encoded, err := common.Marshal(members)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func decodeChannelAvailabilityGroupMembers(value string) []ChannelAvailabilityGroupMember {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	var members []ChannelAvailabilityGroupMember
	if err := common.UnmarshalJsonStr(value, &members); err != nil {
		return nil
	}
	return members
}

func pendingChannelAvailabilityGroupEventExists(db *gorm.DB, groupName string) (bool, error) {
	if !channelAvailabilityNotificationScopeColumnsAvailable(db) {
		return false, nil
	}
	var count int64
	err := db.Model(&ChannelAvailabilityNotificationEvent{}).
		Where("scope = ? AND group_name = ? AND status IN ?", ChannelAvailabilityEventScopeGroup, groupName, []string{ChannelAvailabilityEventPending, ChannelAvailabilityEventProcessing}).
		Count(&count).Error
	return count > 0, err
}

func synchronizeChannelAvailabilityGroupStateWithDB(db *gorm.DB, quiet bool) error {
	if !channelAvailabilityGroupStateTableExists(db) {
		return nil
	}
	snapshots, err := getChannelAvailabilityGroupSnapshotsWithDB(db)
	if err != nil {
		return err
	}
	var existing []ChannelAvailabilityGroupState
	if err := db.Find(&existing).Error; err != nil {
		return err
	}
	states := make(map[string]ChannelAvailabilityGroupState, len(existing))
	for _, state := range existing {
		states[state.GroupName] = state
	}

	groupNames := make([]string, 0, len(snapshots)+len(states))
	seen := make(map[string]struct{}, len(snapshots)+len(states))
	for groupName := range snapshots {
		seen[groupName] = struct{}{}
		groupNames = append(groupNames, groupName)
	}
	for groupName := range states {
		if _, ok := seen[groupName]; ok {
			continue
		}
		groupNames = append(groupNames, groupName)
	}
	sort.Strings(groupNames)

	for _, groupName := range groupNames {
		snapshot, current := snapshots[groupName]
		state, exists := states[groupName]
		if !exists {
			channelsJSON, encodeErr := encodeChannelAvailabilityGroupMembers(snapshot.Channels)
			if encodeErr != nil {
				return encodeErr
			}
			state = ChannelAvailabilityGroupState{
				GroupName:         groupName,
				Available:         snapshot.Available,
				NotifiedAvailable: snapshot.Available,
				EnabledCount:      snapshot.EnabledCount,
				TotalCount:        snapshot.TotalCount,
				ChannelsJSON:      channelsJSON,
				UpdatedAt:         time.Now().Unix(),
			}
			if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&state).Error; err != nil {
				return err
			}
			continue
		}

		if !current {
			snapshot = ChannelAvailabilityGroupSnapshot{GroupName: groupName}
		}
		channelsJSON, encodeErr := encodeChannelAvailabilityGroupMembers(snapshot.Channels)
		if encodeErr != nil {
			return encodeErr
		}
		updates := map[string]any{
			"available":     snapshot.Available,
			"enabled_count": snapshot.EnabledCount,
			"total_count":   snapshot.TotalCount,
			"channels_json": channelsJSON,
			"updated_at":    time.Now().Unix(),
		}
		if state.Available != snapshot.Available {
			updates["revision"] = state.Revision + 1
		}
		if quiet {
			pending, pendingErr := pendingChannelAvailabilityGroupEventExists(db, groupName)
			if pendingErr != nil {
				return pendingErr
			}
			if !pending {
				updates["notified_available"] = snapshot.Available
			}
		}
		if err := db.Model(&ChannelAvailabilityGroupState{}).Where("group_name = ?", groupName).Updates(updates).Error; err != nil {
			return err
		}
	}
	return nil
}

func initializeChannelAvailabilityGroupStates() error {
	return synchronizeChannelAvailabilityGroupStateWithDB(DB, true)
}

func SyncChannelAvailabilityGroupStateWithDB(db *gorm.DB) error {
	if !channelAvailabilityGroupStateTableExists(db) || !channelAvailabilityNotificationScopeColumnsAvailable(db) {
		return ErrChannelAvailabilityGroupStateUnavailable
	}
	return synchronizeChannelAvailabilityGroupStateWithDB(db, true)
}

func SyncChannelAvailabilityGroupState() error {
	channelAvailabilityReconcileMutex.Lock()
	defer channelAvailabilityReconcileMutex.Unlock()
	for attempt := 0; attempt < channelAvailabilityReconcileAttempts; attempt++ {
		err := DB.Transaction(func(tx *gorm.DB) error {
			return SyncChannelAvailabilityGroupStateWithDB(tx)
		})
		if errors.Is(err, errChannelAvailabilityCASConflict) || isSQLiteChannelFailureBusy(err) {
			waitForChannelFailureRetry(attempt)
			continue
		}
		return err
	}
	return fmt.Errorf("channel availability group state did not stabilize")
}

func channelAvailabilityGroupEventMembers(snapshot ChannelAvailabilityGroupSnapshot, before ChannelAvailabilityGroupState, triggeredIDs map[int]struct{}) []ChannelAvailabilityGroupMember {
	previous := decodeChannelAvailabilityGroupMembers(before.ChannelsJSON)
	previousByID := make(map[int]ChannelAvailabilityGroupMember, len(previous))
	for _, member := range previous {
		previousByID[member.ID] = member
	}
	currentByID := make(map[int]struct{}, len(snapshot.Channels))
	related := make([]ChannelAvailabilityGroupMember, 0, len(snapshot.Channels)+len(previous))
	hasTrigger := false
	for _, member := range snapshot.Channels {
		currentByID[member.ID] = struct{}{}
		_, explicit := triggeredIDs[member.ID]
		old, existed := previousByID[member.ID]
		member.Triggered = explicit || !existed || old.Available != member.Available
		hasTrigger = hasTrigger || member.Triggered
		related = append(related, member)
	}
	for _, member := range previous {
		if _, ok := currentByID[member.ID]; ok {
			continue
		}
		member.Available = false
		member.Removed = true
		member.Triggered = true
		hasTrigger = true
		related = append(related, member)
	}
	if !hasTrigger {
		for index := range related {
			if snapshot.Available {
				related[index].Triggered = related[index].Available
			} else if old, ok := previousByID[related[index].ID]; ok {
				related[index].Triggered = old.Available && !related[index].Available
			}
		}
	}
	sort.SliceStable(related, func(i, j int) bool {
		if related[i].Triggered != related[j].Triggered {
			return related[i].Triggered
		}
		return related[i].ID < related[j].ID
	})
	return related
}

func reconcileChannelAvailabilityGroupNotificationsOnce(db *gorm.DB, input ChannelAvailabilityGroupNotificationInput) ([]*ChannelAvailabilityNotificationEvent, error) {
	if !channelAvailabilityGroupStateTableExists(db) || !channelAvailabilityNotificationScopeColumnsAvailable(db) {
		return nil, ErrChannelAvailabilityGroupStateUnavailable
	}
	triggeredIDs := make(map[int]struct{}, len(input.TriggeredChannelIDs))
	for _, id := range input.TriggeredChannelIDs {
		if id > 0 {
			triggeredIDs[id] = struct{}{}
		}
	}

	var events []*ChannelAvailabilityNotificationEvent
	err := db.Transaction(func(tx *gorm.DB) error {
		snapshots, err := getChannelAvailabilityGroupSnapshotsWithDB(tx)
		if err != nil {
			return err
		}
		var existing []ChannelAvailabilityGroupState
		if err := lockForUpdate(tx).Find(&existing).Error; err != nil {
			return err
		}
		states := make(map[string]ChannelAvailabilityGroupState, len(existing))
		for _, state := range existing {
			states[state.GroupName] = state
		}
		groupNames := make([]string, 0, len(snapshots)+len(states))
		seen := make(map[string]struct{}, len(snapshots)+len(states))
		for groupName := range snapshots {
			seen[groupName] = struct{}{}
			groupNames = append(groupNames, groupName)
		}
		for groupName := range states {
			if _, ok := seen[groupName]; !ok {
				groupNames = append(groupNames, groupName)
			}
		}
		sort.Strings(groupNames)

		for _, groupName := range groupNames {
			snapshot, current := snapshots[groupName]
			before, exists := states[groupName]
			if !exists {
				before = ChannelAvailabilityGroupState{
					GroupName:    groupName,
					ChannelsJSON: "[]",
					UpdatedAt:    time.Now().Unix(),
				}
				created := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&before)
				if created.Error != nil {
					return created.Error
				}
				if created.RowsAffected == 0 {
					return errChannelAvailabilityCASConflict
				}
			}
			if !current {
				snapshot = ChannelAvailabilityGroupSnapshot{GroupName: groupName}
			}
			channelsJSON, encodeErr := encodeChannelAvailabilityGroupMembers(snapshot.Channels)
			if encodeErr != nil {
				return encodeErr
			}

			notifiedAvailable := before.NotifiedAvailable
			revision := before.Revision
			if before.Available != snapshot.Available {
				revision++
			}
			if !input.Notify {
				notifiedAvailable = snapshot.Available
			} else if before.NotifiedAvailable != snapshot.Available {
				notificationRevision, allocateErr := allocateChannelAvailabilityNotificationRevision(tx)
				if allocateErr != nil {
					return allocateErr
				}
				related := channelAvailabilityGroupEventMembers(snapshot, before, triggeredIDs)
				relatedJSON, encodeErr := encodeChannelAvailabilityGroupMembers(related)
				if encodeErr != nil {
					return encodeErr
				}
				event := &ChannelAvailabilityNotificationEvent{
					NotificationRevision: notificationRevision,
					Scope:                ChannelAvailabilityEventScopeGroup,
					GroupName:            groupName,
					FromAvailable:        before.NotifiedAvailable,
					ToAvailable:          snapshot.Available,
					EnabledCount:         snapshot.EnabledCount,
					TotalCount:           snapshot.TotalCount,
					Source:               input.Source,
					RelatedChannelsJSON:  relatedJSON,
					RecipientsJSON:       input.RecipientsJSON,
					Status:               ChannelAvailabilityEventPending,
					CreatedAt:            time.Now().Unix(),
				}
				if err := createChannelAvailabilityNotificationEvent(tx, event); err != nil {
					return err
				}
				notifiedAvailable = snapshot.Available
				events = append(events, event)
			}
			if before.Available == snapshot.Available &&
				before.NotifiedAvailable == notifiedAvailable &&
				before.EnabledCount == snapshot.EnabledCount &&
				before.TotalCount == snapshot.TotalCount &&
				before.ChannelsJSON == channelsJSON {
				continue
			}

			updates := map[string]any{
				"available":          snapshot.Available,
				"notified_available": notifiedAvailable,
				"enabled_count":      snapshot.EnabledCount,
				"total_count":        snapshot.TotalCount,
				"revision":           revision,
				"channels_json":      channelsJSON,
				"updated_at":         time.Now().Unix(),
			}
			updated := tx.Model(&ChannelAvailabilityGroupState{}).
				Where("group_name = ? AND revision = ? AND notified_available = ?", groupName, before.Revision, before.NotifiedAvailable).
				Updates(updates)
			if updated.Error != nil {
				return updated.Error
			}
			if updated.RowsAffected != 1 {
				return errChannelAvailabilityCASConflict
			}
		}
		return nil
	})
	return events, err
}

// ReconcileChannelAvailabilityGroupNotifications evaluates all current and
// tombstoned groups in one transaction and queues at most one edge per group.
func ReconcileChannelAvailabilityGroupNotifications(input ChannelAvailabilityGroupNotificationInput) ([]*ChannelAvailabilityNotificationEvent, error) {
	channelAvailabilityReconcileMutex.Lock()
	defer channelAvailabilityReconcileMutex.Unlock()
	for attempt := 0; attempt < channelAvailabilityReconcileAttempts; attempt++ {
		events, err := reconcileChannelAvailabilityGroupNotificationsOnce(DB, input)
		if errors.Is(err, errChannelAvailabilityCASConflict) || isSQLiteChannelFailureBusy(err) {
			waitForChannelFailureRetry(attempt)
			continue
		}
		return events, err
	}
	return nil, fmt.Errorf("channel availability group notification did not stabilize")
}
