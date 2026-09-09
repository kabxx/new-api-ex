package model

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	channelAvailabilityStateID           = 1
	channelAvailabilityReconcileAttempts = 16

	ChannelAvailabilityEventPending    = "pending"
	ChannelAvailabilityEventProcessing = "processing"
	ChannelAvailabilityEventCompleted  = "completed"
	ChannelAvailabilityEventCancelled  = "cancelled"

	ChannelAvailabilityEventScopeChannel = "channel"
	ChannelAvailabilityEventScopeGroup   = "group"
)

type ChannelAvailabilityState struct {
	ID                   int `gorm:"primaryKey"`
	Available            bool
	NotifiedAvailable    bool
	EnabledCount         int64
	TotalCount           int64
	Revision             int64
	NotificationRevision int64
	UpdatedAt            int64
}

// ChannelAvailabilityChannelState stores the availability baseline for one
// channel.  A channel can contain several downstream keys, but it has only one
// notification edge: available when at least one downstream is usable and
// unavailable when all of them are dead.
type ChannelAvailabilityChannelState struct {
	ChannelID         int `gorm:"primaryKey"`
	ChannelName       string
	Available         bool
	NotifiedAvailable bool
	EnabledCount      int64
	TotalCount        int64
	Revision          int64
	UpdatedAt         int64
}

type ChannelAvailabilityNotificationEvent struct {
	ID                   int64  `gorm:"primaryKey;autoIncrement"`
	NotificationRevision int64  `gorm:"uniqueIndex;not null"`
	Scope                string `gorm:"index;not null;default:channel"`
	ChannelID            int    `gorm:"index;not null;default:0"`
	ChannelName          string
	GroupName            string `gorm:"index"`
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

type ChannelAvailabilitySnapshot struct {
	ChannelID    int
	ChannelName  string
	GroupName    string
	Available    bool
	EnabledCount int64
	TotalCount   int64
}

type ChannelAvailabilityTransition struct {
	FromAvailable bool
	ToAvailable   bool
	Snapshot      ChannelAvailabilitySnapshot
}

type ChannelAvailabilityNotificationInput struct {
	ChannelID           int
	ChannelName         string
	Notify              bool
	Source              string
	RelatedChannelsJSON string
	RecipientsJSON      string
}

var errChannelAvailabilityCASConflict = errors.New("channel availability state changed concurrently")

// SQLite promotes a transaction that has already read the channel and state
// rows to a writer when it queues an edge. Several readers trying that
// promotion simultaneously can all receive SQLITE_BUSY_SNAPSHOT. Serializing
// evaluators in one process avoids that avoidable contention; database row
// locks still provide the cross-process guarantee for MySQL/PostgreSQL.
var channelAvailabilityReconcileMutex sync.Mutex

// ErrChannelAvailabilityChannelStateUnavailable is returned when a caller
// attempts to use the per-channel evaluator before its migration has run.
// Keeping this sentinel exported lets the service layer fall back to the
// legacy aggregate path without matching database error strings.
var ErrChannelAvailabilityChannelStateUnavailable = errors.New("channel availability channel state table is unavailable")

// ChannelAvailabilityChannelStateAvailable reports whether the per-channel
// state table is present on the configured database.
func ChannelAvailabilityChannelStateAvailable() bool {
	return channelAvailabilityChannelStateTableExists(DB)
}

// ChannelAvailabilityNotificationStorageAvailable reports whether the full
// per-channel notification schema is ready. During an online migration the
// state table can briefly exist before the event table's new channel columns
// have been added, so callers that enqueue events must check both pieces.
func ChannelAvailabilityNotificationStorageAvailable() bool {
	return channelAvailabilityNotificationStorageAvailable(DB)
}

func getChannelAvailabilitySnapshot(db *gorm.DB) (ChannelAvailabilitySnapshot, error) {
	var snapshot ChannelAvailabilitySnapshot
	if err := db.Model(&Channel{}).
		Select(
			"COUNT(*) AS total_count, COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0) AS enabled_count",
			common.ChannelStatusEnabled,
		).
		Scan(&snapshot).Error; err != nil {
		return snapshot, err
	}
	snapshot.Available = snapshot.EnabledCount > 0
	return snapshot, nil
}

func GetChannelAvailabilitySnapshot() (ChannelAvailabilitySnapshot, error) {
	return getChannelAvailabilitySnapshot(DB)
}

func channelAvailabilityChannelStateTableExists(db *gorm.DB) bool {
	return db != nil && db.Migrator().HasTable(&ChannelAvailabilityChannelState{})
}

func channelAvailabilityNotificationStorageAvailable(db *gorm.DB) bool {
	return channelAvailabilityChannelStateTableExists(db) &&
		db.Migrator().HasTable(&ChannelAvailabilityNotificationEvent{}) &&
		channelAvailabilityNotificationColumnsAvailable(db)
}

func channelAvailabilityNotificationColumnsAvailable(db *gorm.DB) bool {
	if db == nil || !db.Migrator().HasTable(&ChannelAvailabilityNotificationEvent{}) {
		return false
	}
	return db.Migrator().HasColumn(&ChannelAvailabilityNotificationEvent{}, "channel_id") &&
		db.Migrator().HasColumn(&ChannelAvailabilityNotificationEvent{}, "channel_name")
}

func channelAvailabilityNotificationScopeColumnsAvailable(db *gorm.DB) bool {
	if db == nil || !db.Migrator().HasTable(&ChannelAvailabilityNotificationEvent{}) {
		return false
	}
	return db.Migrator().HasColumn(&ChannelAvailabilityNotificationEvent{}, "scope") &&
		db.Migrator().HasColumn(&ChannelAvailabilityNotificationEvent{}, "group_name")
}

func channelAvailabilitySnapshotFromChannel(channel *Channel) ChannelAvailabilitySnapshot {
	snapshot := ChannelAvailabilitySnapshot{}
	if channel == nil {
		return snapshot
	}
	snapshot.ChannelID = channel.Id
	snapshot.ChannelName = channel.Name
	if channel.ChannelInfo.IsMultiKey {
		keys := channel.GetKeys()
		snapshot.TotalCount = int64(len(keys))
		if channel.Status == common.ChannelStatusEnabled {
			for index := range keys {
				status := common.ChannelStatusEnabled
				if stored, ok := channel.ChannelInfo.MultiKeyStatusList[index]; ok {
					status = stored
				}
				if status == common.ChannelStatusEnabled {
					snapshot.EnabledCount++
				}
			}
		}
	} else {
		// A regular Channel is one downstream route, even when its API key is
		// empty (some providers authenticate through other settings).
		snapshot.TotalCount = 1
		if channel.Status == common.ChannelStatusEnabled {
			snapshot.EnabledCount = 1
		}
	}
	snapshot.Available = snapshot.EnabledCount > 0
	return snapshot
}

// GetChannelAvailabilityChannelSnapshot returns the current availability of a
// single channel. A missing channel is treated as unavailable so deletion can
// still produce the final outage edge for a previously live channel.
func GetChannelAvailabilityChannelSnapshot(channelID int) (ChannelAvailabilitySnapshot, error) {
	return getChannelAvailabilityChannelSnapshotWithDB(DB, channelID)
}

// GetChannelAvailabilityChannelIDs returns current channels plus tombstoned
// channel IDs retained for a pending deletion edge. The result is sorted for
// deterministic event ordering across health-check and batch callers.
func GetChannelAvailabilityChannelIDs() ([]int, error) {
	if DB == nil {
		return nil, errors.New("main database is unavailable")
	}
	ids := make([]int, 0)
	var channelIDs []int
	if err := DB.Model(&Channel{}).Order("id asc").Pluck("id", &channelIDs).Error; err != nil {
		return nil, err
	}
	ids = append(ids, channelIDs...)
	if channelAvailabilityChannelStateTableExists(DB) {
		var stateIDs []int
		if err := DB.Model(&ChannelAvailabilityChannelState{}).Pluck("channel_id", &stateIDs).Error; err != nil {
			return nil, err
		}
		ids = append(ids, stateIDs...)
	}
	seen := make(map[int]struct{}, len(ids))
	unique := ids[:0]
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	sort.Ints(unique)
	return unique, nil
}

func synchronizeChannelAvailabilityStateWithDB(db *gorm.DB, quiet bool) error {
	if !channelAvailabilityChannelStateTableExists(db) {
		return nil
	}
	notificationEventsTableExists := channelAvailabilityNotificationColumnsAvailable(db)

	var channels []Channel
	if err := db.Order("id asc").Find(&channels).Error; err != nil {
		return err
	}
	seen := make(map[int]struct{}, len(channels))
	for index := range channels {
		snapshot := channelAvailabilitySnapshotFromChannel(&channels[index])
		seen[snapshot.ChannelID] = struct{}{}
		var state ChannelAvailabilityChannelState
		result := lockForUpdate(db).Where("channel_id = ?", snapshot.ChannelID).Limit(1).Find(&state)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			state = ChannelAvailabilityChannelState{
				ChannelID:         snapshot.ChannelID,
				ChannelName:       snapshot.ChannelName,
				Available:         snapshot.Available,
				NotifiedAvailable: snapshot.Available,
				EnabledCount:      snapshot.EnabledCount,
				TotalCount:        snapshot.TotalCount,
				UpdatedAt:         time.Now().Unix(),
			}
			if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&state).Error; err != nil {
				return err
			}
			continue
		}
		updates := map[string]any{
			"channel_name":  snapshot.ChannelName,
			"available":     snapshot.Available,
			"enabled_count": snapshot.EnabledCount,
			"total_count":   snapshot.TotalCount,
			"updated_at":    time.Now().Unix(),
		}
		if quiet {
			preserveNotificationEdge := false
			if notificationEventsTableExists {
				var pending int64
				if err := db.Model(&ChannelAvailabilityNotificationEvent{}).
					Where("channel_id = ? AND status IN ?", snapshot.ChannelID, []string{ChannelAvailabilityEventPending, ChannelAvailabilityEventProcessing}).
					Count(&pending).Error; err != nil {
					return err
				}
				preserveNotificationEdge = pending > 0
			}
			if !preserveNotificationEdge {
				updates["notified_available"] = snapshot.Available
			}
		}
		if state.Available != snapshot.Available {
			updates["revision"] = state.Revision + 1
		}
		if err := db.Model(&ChannelAvailabilityChannelState{}).
			Where("channel_id = ?", snapshot.ChannelID).
			Updates(updates).Error; err != nil {
			return err
		}
	}

	// Keep a tombstone for deleted channels. It lets a deletion that happens
	// between two health checks generate one unavailable edge, while avoiding a
	// second edge on later reconciliation passes.
	var states []ChannelAvailabilityChannelState
	if err := db.Find(&states).Error; err != nil {
		return err
	}
	for _, state := range states {
		if _, ok := seen[state.ChannelID]; ok {
			continue
		}
		updates := map[string]any{
			"available":     false,
			"enabled_count": 0,
			"total_count":   0,
			"updated_at":    time.Now().Unix(),
		}
		if quiet && notificationEventsTableExists {
			var pending int64
			if err := db.Model(&ChannelAvailabilityNotificationEvent{}).
				Where("channel_id = ? AND status IN ?", state.ChannelID, []string{ChannelAvailabilityEventPending, ChannelAvailabilityEventProcessing}).
				Count(&pending).Error; err != nil {
				return err
			}
			if pending == 0 {
				updates["notified_available"] = false
			}
		} else if quiet {
			updates["notified_available"] = false
		}
		if state.Available {
			updates["revision"] = state.Revision + 1
		}
		if err := db.Model(&ChannelAvailabilityChannelState{}).
			Where("channel_id = ?", state.ChannelID).
			Updates(updates).Error; err != nil {
			return err
		}
	}
	return nil
}

func initializeChannelAvailabilityChannelStates() error {
	return synchronizeChannelAvailabilityStateWithDB(DB, true)
}

func cancelLegacyChannelAvailabilityNotificationEvents(db *gorm.DB) error {
	if db == nil || !channelAvailabilityNotificationStorageAvailable(db) {
		return nil
	}
	now := time.Now().Unix()
	query := db.Model(&ChannelAvailabilityNotificationEvent{}).
		Where("channel_id = ? AND status IN ?", 0, []string{ChannelAvailabilityEventPending, ChannelAvailabilityEventProcessing})
	if channelAvailabilityNotificationScopeColumnsAvailable(db) {
		query = query.Where("scope = ? OR scope = '' OR scope IS NULL", ChannelAvailabilityEventScopeChannel)
	}
	return query.
		Updates(map[string]any{
			"status":       ChannelAvailabilityEventCancelled,
			"owner":        "",
			"lease_until":  0,
			"result_json":  `{"cancelled":"legacy aggregate availability event superseded by per-channel notifications"}`,
			"completed_at": now,
		}).Error
}

func availabilityStateFromSnapshot(snapshot ChannelAvailabilitySnapshot) ChannelAvailabilityState {
	return ChannelAvailabilityState{
		ID:                channelAvailabilityStateID,
		Available:         snapshot.Available,
		NotifiedAvailable: snapshot.Available,
		EnabledCount:      snapshot.EnabledCount,
		TotalCount:        snapshot.TotalCount,
		UpdatedAt:         time.Now().Unix(),
	}
}

func InitializeChannelAvailabilityState() error {
	if DB == nil {
		return errors.New("main database is unavailable")
	}
	snapshot, err := getChannelAvailabilitySnapshot(DB)
	if err != nil {
		return err
	}
	state := availabilityStateFromSnapshot(snapshot)
	if err := DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&state).Error; err != nil {
		return err
	}
	// The notification tables first ship together. This also makes development
	// databases created by an earlier uncommitted build establish a quiet baseline.
	if err := DB.Model(&ChannelAvailabilityState{}).
		Where("id = ? AND notification_revision = 0", channelAvailabilityStateID).
		Update("notified_available", gorm.Expr("available")).Error; err != nil {
		return err
	}
	if err := cancelLegacyChannelAvailabilityNotificationEvents(DB); err != nil {
		return err
	}
	if err := initializeChannelAvailabilityChannelStates(); err != nil {
		return err
	}
	return initializeChannelAvailabilityGroupStates()
}

func syncChannelAvailabilityStateWithDB(db *gorm.DB) error {
	var before ChannelAvailabilityState
	selected := lockForUpdate(db).Where("id = ?", channelAvailabilityStateID).Limit(1).Find(&before)
	if selected.Error != nil {
		return selected.Error
	}
	if selected.RowsAffected == 0 {
		snapshot, err := getChannelAvailabilitySnapshot(db)
		if err != nil {
			return err
		}
		state := availabilityStateFromSnapshot(snapshot)
		created := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&state)
		if created.Error != nil {
			return created.Error
		}
		if created.RowsAffected != 1 {
			return errChannelAvailabilityCASConflict
		}
		return nil
	}

	snapshot, err := getChannelAvailabilitySnapshot(db)
	if err != nil {
		return err
	}
	if before.Available == snapshot.Available &&
		before.NotifiedAvailable == snapshot.Available &&
		before.EnabledCount == snapshot.EnabledCount &&
		before.TotalCount == snapshot.TotalCount {
		return nil
	}
	revision := before.Revision
	if before.Available != snapshot.Available {
		revision++
	}
	updated := db.Model(&ChannelAvailabilityState{}).
		Where("id = ? AND revision = ? AND notification_revision = ?", channelAvailabilityStateID, before.Revision, before.NotificationRevision).
		Updates(map[string]any{
			"available":          snapshot.Available,
			"notified_available": snapshot.Available,
			"enabled_count":      snapshot.EnabledCount,
			"total_count":        snapshot.TotalCount,
			"revision":           revision,
			"updated_at":         time.Now().Unix(),
		})
	if updated.Error != nil {
		return updated.Error
	}
	if updated.RowsAffected != 1 {
		return errChannelAvailabilityCASConflict
	}
	return nil
}

func SyncChannelAvailabilityStateWithDB(db *gorm.DB) error {
	// Keep the lock order consistent with per-channel reconciliation: channel
	// state rows first, then the singleton sequence row. This avoids a
	// cross-instance deadlock when a sync and an edge evaluator overlap.
	if err := synchronizeChannelAvailabilityStateWithDB(db, true); err != nil {
		return err
	}
	return syncChannelAvailabilityStateWithDB(db)
}

func SyncChannelAvailabilityState() error {
	channelAvailabilityReconcileMutex.Lock()
	defer channelAvailabilityReconcileMutex.Unlock()
	for attempt := 0; attempt < channelAvailabilityReconcileAttempts; attempt++ {
		err := DB.Transaction(func(tx *gorm.DB) error {
			if err := synchronizeChannelAvailabilityStateWithDB(tx, true); err != nil {
				return err
			}
			return syncChannelAvailabilityStateWithDB(tx)
		})
		if errors.Is(err, errChannelAvailabilityCASConflict) || isSQLiteChannelFailureBusy(err) {
			waitForChannelFailureRetry(attempt)
			continue
		}
		return err
	}
	return fmt.Errorf("channel availability state did not stabilize")
}

func ensureChannelAvailabilityNotificationSequence(tx *gorm.DB) (*ChannelAvailabilityState, error) {
	var state ChannelAvailabilityState
	selected := lockForUpdate(tx).Where("id = ?", channelAvailabilityStateID).Limit(1).Find(&state)
	if selected.Error != nil {
		return nil, selected.Error
	}
	if selected.RowsAffected == 1 {
		// A database restored from an older build may contain events whose
		// sequence row was reset. Bring the row forward before allocating the
		// next value so the unique revision index cannot reject a new event.
		if tx.Migrator().HasTable(&ChannelAvailabilityNotificationEvent{}) {
			var maxRevision int64
			if err := tx.Model(&ChannelAvailabilityNotificationEvent{}).
				Select("COALESCE(MAX(notification_revision), 0)").
				Scan(&maxRevision).Error; err != nil {
				return nil, err
			}
			if maxRevision > state.NotificationRevision {
				if err := tx.Model(&ChannelAvailabilityState{}).
					Where("id = ? AND notification_revision = ?", channelAvailabilityStateID, state.NotificationRevision).
					Update("notification_revision", maxRevision).Error; err != nil {
					return nil, err
				}
				state.NotificationRevision = maxRevision
			}
		}
		return &state, nil
	}
	var maxRevision int64
	if tx.Migrator().HasTable(&ChannelAvailabilityNotificationEvent{}) {
		if err := tx.Model(&ChannelAvailabilityNotificationEvent{}).
			Select("COALESCE(MAX(notification_revision), 0)").
			Scan(&maxRevision).Error; err != nil {
			return nil, err
		}
	}
	created := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&ChannelAvailabilityState{
		ID:                   channelAvailabilityStateID,
		NotificationRevision: maxRevision,
		UpdatedAt:            time.Now().Unix(),
	})
	if created.Error != nil {
		return nil, created.Error
	}
	if created.RowsAffected == 0 {
		return nil, errChannelAvailabilityCASConflict
	}
	state = ChannelAvailabilityState{
		ID:                   channelAvailabilityStateID,
		NotificationRevision: maxRevision,
	}
	return &state, nil
}

func allocateChannelAvailabilityNotificationRevision(tx *gorm.DB) (int64, error) {
	state, err := ensureChannelAvailabilityNotificationSequence(tx)
	if err != nil {
		return 0, err
	}
	revision := state.NotificationRevision + 1
	updated := tx.Model(&ChannelAvailabilityState{}).
		Where("id = ? AND notification_revision = ?", channelAvailabilityStateID, state.NotificationRevision).
		Update("notification_revision", revision)
	if updated.Error != nil {
		return 0, updated.Error
	}
	if updated.RowsAffected != 1 {
		return 0, errChannelAvailabilityCASConflict
	}
	return revision, nil
}

func channelAvailabilityInputRelatedJSON(input ChannelAvailabilityNotificationInput, channelName string) string {
	if input.RelatedChannelsJSON != "" {
		return input.RelatedChannelsJSON
	}
	// Keep the old payload column useful for operators inspecting the queue,
	// while the new ChannelID/ChannelName columns remain the source of truth.
	related := []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}{{ID: input.ChannelID, Name: channelName}}
	encoded, err := common.Marshal(related)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

func createChannelAvailabilityNotificationEvent(tx *gorm.DB, event *ChannelAvailabilityNotificationEvent) error {
	// During an online migration the legacy event table can exist before the
	// newly added channel columns. Keep the aggregate compatibility path
	// writable until that migration finishes.
	omit := make([]string, 0, 4)
	if !channelAvailabilityNotificationColumnsAvailable(tx) {
		omit = append(omit, "ChannelID", "ChannelName")
	}
	if !channelAvailabilityNotificationScopeColumnsAvailable(tx) {
		omit = append(omit, "Scope", "GroupName")
	}
	if len(omit) > 0 {
		return tx.Omit(omit...).Create(event).Error
	}
	return tx.Create(event).Error
}

func reconcileChannelAvailabilityNotificationForChannelOnce(db *gorm.DB, input ChannelAvailabilityNotificationInput) (*ChannelAvailabilityNotificationEvent, error) {
	if input.ChannelID <= 0 {
		return nil, errors.New("channel id is required for channel availability reconciliation")
	}
	if !channelAvailabilityNotificationStorageAvailable(db) {
		return nil, ErrChannelAvailabilityChannelStateUnavailable
	}

	var event *ChannelAvailabilityNotificationEvent
	err := db.Transaction(func(tx *gorm.DB) error {
		snapshot, err := getChannelAvailabilityChannelSnapshotWithDB(tx, input.ChannelID)
		if err != nil {
			return err
		}
		channelName := snapshot.ChannelName
		if channelName == "" {
			channelName = input.ChannelName
		}

		var before ChannelAvailabilityChannelState
		selected := lockForUpdate(tx).Where("channel_id = ?", input.ChannelID).Limit(1).Find(&before)
		if selected.Error != nil {
			return selected.Error
		}
		if selected.RowsAffected == 0 {
			// A missing row is a new channel (or a channel first seen after an
			// upgrade). Start from unavailable so an actually live channel gets
			// exactly one recovery edge.
			before = ChannelAvailabilityChannelState{
				ChannelID:         input.ChannelID,
				ChannelName:       channelName,
				Available:         false,
				NotifiedAvailable: false,
			}
			created := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&before)
			if created.Error != nil {
				return created.Error
			}
			if created.RowsAffected == 0 {
				selected = lockForUpdate(tx).Where("channel_id = ?", input.ChannelID).Limit(1).Find(&before)
				if selected.Error != nil {
					return selected.Error
				}
				if selected.RowsAffected == 0 {
					return errChannelAvailabilityCASConflict
				}
			}
		}
		if channelName == "" {
			channelName = before.ChannelName
		}

		notifiedAvailable := before.NotifiedAvailable
		revision := before.Revision
		if before.Available != snapshot.Available {
			revision++
		}
		if !input.Notify {
			notifiedAvailable = snapshot.Available
		} else if before.NotifiedAvailable != snapshot.Available {
			notificationRevision, err := allocateChannelAvailabilityNotificationRevision(tx)
			if err != nil {
				return err
			}
			queued := &ChannelAvailabilityNotificationEvent{
				NotificationRevision: notificationRevision,
				Scope:                ChannelAvailabilityEventScopeChannel,
				ChannelID:            input.ChannelID,
				ChannelName:          channelName,
				FromAvailable:        before.NotifiedAvailable,
				ToAvailable:          snapshot.Available,
				EnabledCount:         snapshot.EnabledCount,
				TotalCount:           snapshot.TotalCount,
				Source:               input.Source,
				RelatedChannelsJSON:  channelAvailabilityInputRelatedJSON(input, channelName),
				RecipientsJSON:       input.RecipientsJSON,
				Status:               ChannelAvailabilityEventPending,
				CreatedAt:            time.Now().Unix(),
			}
			if err := createChannelAvailabilityNotificationEvent(tx, queued); err != nil {
				return err
			}
			notifiedAvailable = snapshot.Available
			event = queued
		}

		updates := map[string]any{
			"channel_name":       channelName,
			"available":          snapshot.Available,
			"notified_available": notifiedAvailable,
			"enabled_count":      snapshot.EnabledCount,
			"total_count":        snapshot.TotalCount,
			"revision":           revision,
			"updated_at":         time.Now().Unix(),
		}
		updated := tx.Model(&ChannelAvailabilityChannelState{}).
			Where("channel_id = ? AND revision = ? AND notified_available = ?", input.ChannelID, before.Revision, before.NotifiedAvailable).
			Updates(updates)
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return errChannelAvailabilityCASConflict
		}
		return nil
	})
	return event, err
}

func getChannelAvailabilityChannelSnapshotWithDB(db *gorm.DB, channelID int) (ChannelAvailabilitySnapshot, error) {
	var channel Channel
	result := db.Where("id = ?", channelID).Limit(1).Find(&channel)
	if result.Error != nil {
		return ChannelAvailabilitySnapshot{}, result.Error
	}
	if result.RowsAffected == 0 {
		return ChannelAvailabilitySnapshot{ChannelID: channelID}, nil
	}
	return channelAvailabilitySnapshotFromChannel(&channel), nil
}

// ReconcileChannelAvailabilityNotificationForChannel atomically evaluates one
// channel and queues at most one edge for that channel.
func ReconcileChannelAvailabilityNotificationForChannel(input ChannelAvailabilityNotificationInput) (*ChannelAvailabilityNotificationEvent, error) {
	channelAvailabilityReconcileMutex.Lock()
	defer channelAvailabilityReconcileMutex.Unlock()
	for attempt := 0; attempt < channelAvailabilityReconcileAttempts; attempt++ {
		event, err := reconcileChannelAvailabilityNotificationForChannelOnce(DB, input)
		if errors.Is(err, errChannelAvailabilityCASConflict) || isSQLiteChannelFailureBusy(err) {
			waitForChannelFailureRetry(attempt)
			continue
		}
		return event, err
	}
	return nil, fmt.Errorf("channel availability notification did not stabilize")
}

func reconcileChannelAvailabilityNotificationOnce(db *gorm.DB, input ChannelAvailabilityNotificationInput) (*ChannelAvailabilityNotificationEvent, error) {
	var event *ChannelAvailabilityNotificationEvent
	err := db.Transaction(func(tx *gorm.DB) error {
		var before ChannelAvailabilityState
		selected := lockForUpdate(tx).Where("id = ?", channelAvailabilityStateID).Limit(1).Find(&before)
		if selected.Error != nil {
			return selected.Error
		}
		if selected.RowsAffected == 0 {
			snapshot, err := getChannelAvailabilitySnapshot(tx)
			if err != nil {
				return err
			}
			state := availabilityStateFromSnapshot(snapshot)
			created := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&state)
			if created.Error != nil {
				return created.Error
			}
			if created.RowsAffected != 1 {
				return errChannelAvailabilityCASConflict
			}
			return nil
		}

		// The singleton lock serializes evaluators. A channel mutation committed
		// after this snapshot is a later edge and its evaluator queues the next event.
		snapshot, err := getChannelAvailabilitySnapshot(tx)
		if err != nil {
			return err
		}
		revision := before.Revision
		if before.Available != snapshot.Available {
			revision++
		}
		notifiedAvailable := before.NotifiedAvailable
		notificationRevision := before.NotificationRevision
		if !input.Notify {
			notifiedAvailable = snapshot.Available
		} else if before.NotifiedAvailable != snapshot.Available {
			notificationRevision++
			queued := &ChannelAvailabilityNotificationEvent{
				NotificationRevision: notificationRevision,
				Scope:                ChannelAvailabilityEventScopeChannel,
				FromAvailable:        before.NotifiedAvailable,
				ToAvailable:          snapshot.Available,
				EnabledCount:         snapshot.EnabledCount,
				TotalCount:           snapshot.TotalCount,
				Source:               input.Source,
				RelatedChannelsJSON:  input.RelatedChannelsJSON,
				RecipientsJSON:       input.RecipientsJSON,
				Status:               ChannelAvailabilityEventPending,
				CreatedAt:            time.Now().Unix(),
			}
			if err := createChannelAvailabilityNotificationEvent(tx, queued); err != nil {
				return err
			}
			notifiedAvailable = snapshot.Available
			event = queued
		}

		if event == nil &&
			before.Available == snapshot.Available &&
			before.NotifiedAvailable == notifiedAvailable &&
			before.EnabledCount == snapshot.EnabledCount &&
			before.TotalCount == snapshot.TotalCount {
			return nil
		}

		updated := tx.Model(&ChannelAvailabilityState{}).
			Where("id = ? AND revision = ? AND notification_revision = ?", channelAvailabilityStateID, before.Revision, before.NotificationRevision).
			Updates(map[string]any{
				"available":             snapshot.Available,
				"notified_available":    notifiedAvailable,
				"enabled_count":         snapshot.EnabledCount,
				"total_count":           snapshot.TotalCount,
				"revision":              revision,
				"notification_revision": notificationRevision,
				"updated_at":            time.Now().Unix(),
			})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return errChannelAvailabilityCASConflict
		}
		return nil
	})
	return event, err
}

func ReconcileChannelAvailabilityNotification(input ChannelAvailabilityNotificationInput) (*ChannelAvailabilityNotificationEvent, error) {
	if input.ChannelID > 0 {
		return ReconcileChannelAvailabilityNotificationForChannel(input)
	}
	channelAvailabilityReconcileMutex.Lock()
	defer channelAvailabilityReconcileMutex.Unlock()
	for attempt := 0; attempt < channelAvailabilityReconcileAttempts; attempt++ {
		event, err := reconcileChannelAvailabilityNotificationOnce(DB, input)
		if errors.Is(err, errChannelAvailabilityCASConflict) || isSQLiteChannelFailureBusy(err) {
			waitForChannelFailureRetry(attempt)
			continue
		}
		return event, err
	}
	return nil, fmt.Errorf("channel availability notification did not stabilize")
}

func ClaimNextChannelAvailabilityNotificationEvent(owner string, now int64) (*ChannelAvailabilityNotificationEvent, error) {
	var claimed *ChannelAvailabilityNotificationEvent
	err := DB.Transaction(func(tx *gorm.DB) error {
		var event ChannelAvailabilityNotificationEvent
		query := lockForUpdate(tx).
			Where("status IN ?", []string{ChannelAvailabilityEventPending, ChannelAvailabilityEventProcessing}).
			Order("notification_revision asc").
			Limit(1).
			Find(&event)
		if query.Error != nil {
			return query.Error
		}
		if query.RowsAffected == 0 {
			return nil
		}
		if event.Status == ChannelAvailabilityEventProcessing && event.LeaseUntil > now {
			return nil
		}
		var recipients []string
		_ = common.UnmarshalJsonStr(event.RecipientsJSON, &recipients)
		leaseSeconds := int64(60 + len(recipients)*35)
		updated := tx.Model(&ChannelAvailabilityNotificationEvent{}).
			Where("id = ? AND (status = ? OR (status = ? AND lease_until <= ?))", event.ID, ChannelAvailabilityEventPending, ChannelAvailabilityEventProcessing, now).
			Updates(map[string]any{
				"status":      ChannelAvailabilityEventProcessing,
				"owner":       owner,
				"lease_until": now + leaseSeconds,
			})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return nil
		}
		event.Status = ChannelAvailabilityEventProcessing
		event.Owner = owner
		event.LeaseUntil = now + leaseSeconds
		claimed = &event
		return nil
	})
	return claimed, err
}

func GetChannelAvailabilityNotificationRetryAt(now int64) (int64, error) {
	var event ChannelAvailabilityNotificationEvent
	query := DB.
		Where("status IN ?", []string{ChannelAvailabilityEventPending, ChannelAvailabilityEventProcessing}).
		Order("notification_revision asc").
		Limit(1).
		Find(&event)
	if query.Error != nil {
		return 0, query.Error
	}
	if query.RowsAffected == 0 {
		return 0, nil
	}
	if event.Status == ChannelAvailabilityEventProcessing && event.LeaseUntil > now {
		return event.LeaseUntil, nil
	}
	return now, nil
}

func CancelPendingChannelAvailabilityNotificationEventsWithDB(db *gorm.DB) error {
	return cancelPendingChannelAvailabilityNotificationEventsForScopeWithDB(db, "")
}

func CancelPendingChannelAvailabilityNotificationEventsForScopeWithDB(db *gorm.DB, scope string) error {
	return cancelPendingChannelAvailabilityNotificationEventsForScopeWithDB(db, scope)
}

func cancelPendingChannelAvailabilityNotificationEventsForScopeWithDB(db *gorm.DB, scope string) error {
	now := time.Now().Unix()
	query := db.Model(&ChannelAvailabilityNotificationEvent{}).
		Where("status IN ?", []string{ChannelAvailabilityEventPending, ChannelAvailabilityEventProcessing})
	if scope != "" {
		if !channelAvailabilityNotificationScopeColumnsAvailable(db) {
			if scope == ChannelAvailabilityEventScopeGroup {
				return nil
			}
		} else if scope == ChannelAvailabilityEventScopeChannel {
			query = query.Where("scope = ? OR scope = '' OR scope IS NULL", ChannelAvailabilityEventScopeChannel)
		} else {
			query = query.Where("scope = ?", scope)
		}
	}
	return query.
		Updates(map[string]any{
			"status":       ChannelAvailabilityEventCancelled,
			"owner":        "",
			"lease_until":  0,
			"result_json":  `{"cancelled":"notifications disabled or reconfigured"}`,
			"completed_at": now,
		}).Error
}

func CancelClaimedChannelAvailabilityNotificationEvent(id int64, owner, reason string) error {
	if strings.TrimSpace(reason) == "" {
		reason = "notification scope disabled"
	}
	resultJSON, err := common.Marshal(map[string]string{"cancelled": reason})
	if err != nil {
		return err
	}
	result := DB.Model(&ChannelAvailabilityNotificationEvent{}).
		Where("id = ? AND status = ? AND owner = ?", id, ChannelAvailabilityEventProcessing, owner).
		Updates(map[string]any{
			"status":       ChannelAvailabilityEventCancelled,
			"owner":        "",
			"lease_until":  0,
			"result_json":  string(resultJSON),
			"completed_at": time.Now().Unix(),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("channel availability notification event lease lost")
	}
	return nil
}

func CompleteChannelAvailabilityNotificationEvent(id int64, owner, resultJSON string) error {
	result := DB.Model(&ChannelAvailabilityNotificationEvent{}).
		Where("id = ? AND status = ? AND owner = ?", id, ChannelAvailabilityEventProcessing, owner).
		Updates(map[string]any{
			"status":       ChannelAvailabilityEventCompleted,
			"owner":        "",
			"lease_until":  0,
			"result_json":  resultJSON,
			"completed_at": time.Now().Unix(),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("channel availability notification event lease lost")
	}
	return nil
}

// ClaimChannelAvailabilityTransition remains for focused model tests. Production
// callers use ReconcileChannelAvailabilityNotification so metadata and the edge
// are persisted atomically.
func ClaimChannelAvailabilityTransition() (*ChannelAvailabilityTransition, error) {
	event, err := ReconcileChannelAvailabilityNotification(ChannelAvailabilityNotificationInput{Notify: true})
	if err != nil || event == nil {
		return nil, err
	}
	return &ChannelAvailabilityTransition{
		FromAvailable: event.FromAvailable,
		ToAvailable:   event.ToAvailable,
		Snapshot: ChannelAvailabilitySnapshot{
			Available:    event.ToAvailable,
			EnabledCount: event.EnabledCount,
			TotalCount:   event.TotalCount,
		},
	}, nil
}
