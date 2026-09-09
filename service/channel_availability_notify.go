package service

import (
	"errors"
	"fmt"
	"html"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

const (
	ChannelAvailabilitySourceAutomaticDisable   = "automatic channel disable"
	ChannelAvailabilitySourceHealthCheck        = "channel health check"
	ChannelAvailabilitySourceHealthCheckPartial = "partial or cancelled channel health check"
	ChannelAvailabilitySourceManualStatus       = "manual channel status change"
	ChannelAvailabilitySourceManualBatch        = "manual channel batch change"
	ChannelAvailabilitySourceTag                = "channel tag status change"
	ChannelAvailabilitySourceCreate             = "channel created"
	ChannelAvailabilitySourceCopy               = "channel copied"
	ChannelAvailabilitySourceEdit               = "channel edited"
	ChannelAvailabilitySourceDelete             = "channel deleted"
	ChannelAvailabilitySourceMultiKey           = "multi-key status change"
	ChannelAvailabilitySourceOther              = "channel state change"
)

const (
	maxAvailabilityRelatedChannels       = 20
	availabilityNotificationPollInterval = 30 * time.Second
)

type ChannelAvailabilityRelatedChannel struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	Available bool   `json:"available,omitempty"`
	Triggered bool   `json:"triggered,omitempty"`
	Removed   bool   `json:"removed,omitempty"`
}

type ChannelAvailabilityEmailResult struct {
	Recipient string `json:"recipient"`
	Success   bool   `json:"success"`
	Error     string `json:"error,omitempty"`
}

type ChannelAvailabilityEvaluation struct {
	Transition  *model.ChannelAvailabilityTransition
	Transitions []*model.ChannelAvailabilityTransition
	Deliveries  []ChannelAvailabilityEmailResult
}

var sendChannelAvailabilityEmail = common.SendEmail

var (
	availabilityNotificationWorkerOnce sync.Once
	availabilityNotificationWake       = make(chan struct{}, 1)
)

func SyncChannelAvailabilityBaseline() error {
	return model.SyncChannelAvailabilityState()
}

func EvaluateChannelAvailability(source string, related []ChannelAvailabilityRelatedChannel) (ChannelAvailabilityEvaluation, error) {
	setting := operation_setting.GetMonitorSettingSnapshot()
	recipients := []string{}
	if setting.ChannelAvailabilityNotifyEnabled || setting.ChannelGroupAvailabilityNotifyEnabled {
		var err error
		recipients, err = operation_setting.NormalizeChannelAvailabilityNotifyRecipients(setting.ChannelAvailabilityNotifyRecipients)
		if err != nil {
			return ChannelAvailabilityEvaluation{}, err
		}
	}
	recipientsJSON, err := common.Marshal(recipients)
	if err != nil {
		return ChannelAvailabilityEvaluation{}, err
	}
	legacyRelated := related
	if len(legacyRelated) > maxAvailabilityRelatedChannels {
		legacyRelated = append([]ChannelAvailabilityRelatedChannel(nil), legacyRelated[:maxAvailabilityRelatedChannels]...)
	}

	// Databases created before the per-channel table was introduced still need
	// to be readable while the normal migration is pending. Keep the old
	// aggregate evaluator as a compatibility path; all migrated databases use
	// the channel-by-channel path below.
	if !model.ChannelAvailabilityNotificationStorageAvailable() {
		relatedJSON, marshalErr := common.Marshal(legacyRelated)
		if marshalErr != nil {
			return ChannelAvailabilityEvaluation{}, marshalErr
		}
		event, reconcileErr := model.ReconcileChannelAvailabilityNotification(model.ChannelAvailabilityNotificationInput{
			Notify:              setting.ChannelAvailabilityNotifyEnabled,
			Source:              source,
			RelatedChannelsJSON: string(relatedJSON),
			RecipientsJSON:      string(recipientsJSON),
		})
		if reconcileErr != nil {
			return ChannelAvailabilityEvaluation{}, reconcileErr
		}
		result := ChannelAvailabilityEvaluation{}
		if event != nil {
			result.Transition = transitionFromAvailabilityEvent(event)
			result.Transitions = []*model.ChannelAvailabilityTransition{result.Transition}
			wakeChannelAvailabilityNotificationWorker()
		}
		deliveries, drainErr := DrainChannelAvailabilityNotificationEvents()
		if drainErr != nil {
			return result, drainErr
		}
		if event != nil {
			result.Deliveries = deliveries[event.ID]
		}
		return result, nil
	}

	scanAll := len(related) == 0
	channels := availabilityEvaluationChannels(related)
	if scanAll {
		ids, idsErr := model.GetChannelAvailabilityChannelIDs()
		if idsErr != nil {
			return ChannelAvailabilityEvaluation{}, idsErr
		}
		channels = make([]ChannelAvailabilityRelatedChannel, 0, len(ids))
		for _, id := range ids {
			channels = append(channels, ChannelAvailabilityRelatedChannel{ID: id})
		}
	}

	result := ChannelAvailabilityEvaluation{}
	events := make([]*model.ChannelAvailabilityNotificationEvent, 0, len(channels))
	var firstErr error
	for _, channel := range channels {
		if channel.ID <= 0 {
			continue
		}
		relatedJSON, marshalErr := common.Marshal([]ChannelAvailabilityRelatedChannel{channel})
		if marshalErr != nil {
			if firstErr == nil {
				firstErr = marshalErr
			}
			continue
		}
		event, reconcileErr := model.ReconcileChannelAvailabilityNotification(model.ChannelAvailabilityNotificationInput{
			ChannelID:           channel.ID,
			ChannelName:         channel.Name,
			Notify:              setting.ChannelAvailabilityNotifyEnabled,
			Source:              source,
			RelatedChannelsJSON: string(relatedJSON),
			RecipientsJSON:      string(recipientsJSON),
		})
		if reconcileErr != nil {
			// A concurrently running migration can briefly make the new table
			// unavailable. Fall back to the legacy evaluator rather than losing a
			// state change; other errors are returned after already queued events
			// have been drained.
			if errors.Is(reconcileErr, model.ErrChannelAvailabilityChannelStateUnavailable) {
				legacyJSON, legacyErr := common.Marshal(legacyRelated)
				if legacyErr == nil {
					legacyEvent, legacyReconcileErr := model.ReconcileChannelAvailabilityNotification(model.ChannelAvailabilityNotificationInput{
						Notify:              setting.ChannelAvailabilityNotifyEnabled,
						Source:              source,
						RelatedChannelsJSON: string(legacyJSON),
						RecipientsJSON:      string(recipientsJSON),
					})
					if legacyReconcileErr == nil {
						if legacyEvent != nil {
							events = append(events, legacyEvent)
							transition := transitionFromAvailabilityEvent(legacyEvent)
							result.Transitions = append(result.Transitions, transition)
							if result.Transition == nil {
								result.Transition = transition
							}
						}
						continue
					}
					reconcileErr = legacyReconcileErr
				}
			}
			if firstErr == nil {
				firstErr = reconcileErr
			}
			continue
		}
		if event != nil {
			events = append(events, event)
			transition := transitionFromAvailabilityEvent(event)
			result.Transitions = append(result.Transitions, transition)
			if result.Transition == nil {
				result.Transition = transition
			}
		}
	}
	if model.ChannelAvailabilityGroupNotificationStorageAvailable() {
		triggeredIDs := make([]int, 0, len(related))
		for _, channel := range related {
			if channel.ID > 0 {
				triggeredIDs = append(triggeredIDs, channel.ID)
			}
		}
		groupEvents, groupErr := model.ReconcileChannelAvailabilityGroupNotifications(model.ChannelAvailabilityGroupNotificationInput{
			Notify:              setting.ChannelGroupAvailabilityNotifyEnabled,
			Source:              source,
			TriggeredChannelIDs: triggeredIDs,
			RecipientsJSON:      string(recipientsJSON),
		})
		if groupErr != nil {
			if firstErr == nil {
				firstErr = groupErr
			}
		} else {
			for _, event := range groupEvents {
				events = append(events, event)
				transition := transitionFromAvailabilityEvent(event)
				result.Transitions = append(result.Transitions, transition)
				if result.Transition == nil {
					result.Transition = transition
				}
			}
		}
	} else if setting.ChannelGroupAvailabilityNotifyEnabled && firstErr == nil {
		firstErr = model.ErrChannelAvailabilityGroupStateUnavailable
	}
	if len(events) > 0 {
		wakeChannelAvailabilityNotificationWorker()
	}
	deliveries, err := DrainChannelAvailabilityNotificationEvents()
	if err != nil {
		return result, err
	}
	for _, event := range events {
		result.Deliveries = append(result.Deliveries, deliveries[event.ID]...)
	}
	if firstErr != nil {
		return result, firstErr
	}
	return result, nil
}

func availabilityEvaluationChannels(related []ChannelAvailabilityRelatedChannel) []ChannelAvailabilityRelatedChannel {
	if len(related) == 0 {
		return nil
	}
	channels := make([]ChannelAvailabilityRelatedChannel, 0, len(related))
	seen := make(map[int]int, len(related))
	for _, channel := range related {
		if channel.ID <= 0 {
			continue
		}
		if index, ok := seen[channel.ID]; ok {
			if channels[index].Name == "" && channel.Name != "" {
				channels[index].Name = channel.Name
			}
			continue
		}
		seen[channel.ID] = len(channels)
		channels = append(channels, channel)
	}
	return channels
}

func transitionFromAvailabilityEvent(event *model.ChannelAvailabilityNotificationEvent) *model.ChannelAvailabilityTransition {
	return &model.ChannelAvailabilityTransition{
		FromAvailable: event.FromAvailable,
		ToAvailable:   event.ToAvailable,
		Snapshot: model.ChannelAvailabilitySnapshot{
			ChannelID:    event.ChannelID,
			ChannelName:  event.ChannelName,
			GroupName:    event.GroupName,
			Available:    event.ToAvailable,
			EnabledCount: event.EnabledCount,
			TotalCount:   event.TotalCount,
		},
	}
}

func DrainChannelAvailabilityNotificationEvents() (map[int64][]ChannelAvailabilityEmailResult, error) {
	owner := common.GetRandomString(32)
	allResults := make(map[int64][]ChannelAvailabilityEmailResult)
	for {
		setting := operation_setting.GetMonitorSettingSnapshot()
		if !setting.ChannelAvailabilityNotifyEnabled && !setting.ChannelGroupAvailabilityNotifyEnabled {
			return allResults, nil
		}
		event, err := model.ClaimNextChannelAvailabilityNotificationEvent(owner, time.Now().Unix())
		if err != nil {
			return allResults, err
		}
		if event == nil {
			return allResults, nil
		}
		scope := event.Scope
		if scope == "" {
			scope = model.ChannelAvailabilityEventScopeChannel
		}
		scopeEnabled := setting.ChannelAvailabilityNotifyEnabled
		if scope == model.ChannelAvailabilityEventScopeGroup {
			scopeEnabled = setting.ChannelGroupAvailabilityNotifyEnabled
		}
		if !scopeEnabled {
			if err := model.CancelClaimedChannelAvailabilityNotificationEvent(event.ID, owner, "notification scope disabled"); err != nil {
				return allResults, err
			}
			continue
		}
		var recipients []string
		var related []ChannelAvailabilityRelatedChannel
		if err := common.UnmarshalJsonStr(event.RecipientsJSON, &recipients); err != nil {
			if err := completeMalformedAvailabilityEvent(event, owner); err != nil {
				return allResults, err
			}
			continue
		}
		if event.RelatedChannelsJSON != "" {
			if err := common.UnmarshalJsonStr(event.RelatedChannelsJSON, &related); err != nil {
				if err := completeMalformedAvailabilityEvent(event, owner); err != nil {
					return allResults, err
				}
				continue
			}
		}
		transition := transitionFromAvailabilityEvent(event)
		subject, content := buildChannelAvailabilityEmail(transition, event.Source, related, false, time.Unix(event.CreatedAt, 0))
		if scope == model.ChannelAvailabilityEventScopeGroup {
			subject, content = buildChannelGroupAvailabilityEmail(event, related, time.Unix(event.CreatedAt, 0))
		}
		results := deliverChannelAvailabilityEmails(recipients, subject, content)
		resultJSON, err := common.Marshal(results)
		if err != nil {
			return allResults, err
		}
		if err := model.CompleteChannelAvailabilityNotificationEvent(event.ID, owner, string(resultJSON)); err != nil {
			return allResults, err
		}
		allResults[event.ID] = results
	}
}

func completeMalformedAvailabilityEvent(event *model.ChannelAvailabilityNotificationEvent, owner string) error {
	common.SysLog(fmt.Sprintf("channel availability notification event %d has invalid persisted payload", event.ID))
	return model.CompleteChannelAvailabilityNotificationEvent(event.ID, owner, `[{"success":false,"error":"invalid persisted payload"}]`)
}

func ResumeChannelAvailabilityNotificationEvents() {
	availabilityNotificationWorkerOnce.Do(func() {
		go channelAvailabilityNotificationWorker()
	})
	wakeChannelAvailabilityNotificationWorker()
}

func wakeChannelAvailabilityNotificationWorker() {
	select {
	case availabilityNotificationWake <- struct{}{}:
	default:
	}
}

func channelAvailabilityNotificationWorker() {
	ticker := time.NewTicker(availabilityNotificationPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-availabilityNotificationWake:
		case <-ticker.C:
		}
		resumeChannelAvailabilityNotificationEvents()
	}
}

func resumeChannelAvailabilityNotificationEvents() {
	for {
		setting := operation_setting.GetMonitorSettingSnapshot()
		if !setting.ChannelAvailabilityNotifyEnabled && !setting.ChannelGroupAvailabilityNotifyEnabled {
			return
		}
		if _, err := DrainChannelAvailabilityNotificationEvents(); err != nil {
			common.SysLog("failed to resume channel availability notifications: " + err.Error())
			return
		}
		setting = operation_setting.GetMonitorSettingSnapshot()
		if !setting.ChannelAvailabilityNotifyEnabled && !setting.ChannelGroupAvailabilityNotifyEnabled {
			return
		}
		now := time.Now()
		retryAt, err := model.GetChannelAvailabilityNotificationRetryAt(now.Unix())
		if err != nil {
			common.SysLog("failed to schedule channel availability notification recovery: " + err.Error())
			return
		}
		if retryAt == 0 {
			return
		}
		delay := time.Until(time.Unix(retryAt, 0))
		if delay <= 0 {
			delay = 100 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		<-timer.C
	}
}

func SendChannelAvailabilityTestEmails(values []string) ([]ChannelAvailabilityEmailResult, error) {
	recipients, err := operation_setting.NormalizeChannelAvailabilityNotifyRecipients(values)
	if err != nil {
		return nil, err
	}
	snapshot, err := model.GetChannelAvailabilitySnapshot()
	if err != nil {
		return nil, err
	}
	transition := &model.ChannelAvailabilityTransition{
		FromAvailable: !snapshot.Available,
		ToAvailable:   snapshot.Available,
		Snapshot:      snapshot,
	}
	subject, content := buildChannelAvailabilityEmail(transition, "test email", nil, true, time.Now())
	return deliverChannelAvailabilityEmails(recipients, subject, content), nil
}

func deliverChannelAvailabilityEmails(recipients []string, subject, content string) []ChannelAvailabilityEmailResult {
	results := make([]ChannelAvailabilityEmailResult, 0, len(recipients))
	for _, recipient := range recipients {
		delivery := ChannelAvailabilityEmailResult{Recipient: recipient}
		if err := sendChannelAvailabilityEmail(subject, recipient, content); err != nil {
			delivery.Error = "email delivery failed"
			common.SysLog(fmt.Sprintf("channel availability email delivery failed for %s", maskNotificationEmail(recipient)))
		} else {
			delivery.Success = true
			common.SysLog(fmt.Sprintf("channel availability email delivered to %s", maskNotificationEmail(recipient)))
		}
		results = append(results, delivery)
	}
	return results
}

func buildChannelAvailabilityEmail(transition *model.ChannelAvailabilityTransition, source string, related []ChannelAvailabilityRelatedChannel, test bool, occurredAt time.Time) (string, string) {
	channelScoped := transition != nil && transition.Snapshot.ChannelID > 0
	stateLabel := "所有路由不可用"
	stateDescription := "系统当前没有处于启用状态的渠道，请尽快检查渠道配置和上游服务。"
	if channelScoped {
		channelName := transition.Snapshot.ChannelName
		if transition.ToAvailable {
			stateLabel = fmt.Sprintf("渠道「%s」已恢复可用", channelName)
			stateDescription = fmt.Sprintf("渠道「%s」（#%d）已恢复至少一个可用下游。", channelName, transition.Snapshot.ChannelID)
		} else {
			stateLabel = fmt.Sprintf("渠道「%s」全部下游不可用", channelName)
			stateDescription = fmt.Sprintf("渠道「%s」（#%d）的所有下游均不可用，请尽快检查。", channelName, transition.Snapshot.ChannelID)
		}
	} else if transition.ToAvailable {
		stateLabel = "路由已恢复"
		stateDescription = "系统已恢复至少一个处于启用状态的渠道。"
	}
	if test {
		stateLabel = "可用性通知测试"
		stateDescription = "这是一封测试邮件，用于验证渠道可用性通知的收件人与 SMTP 配置。"
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now()
	}

	subject := fmt.Sprintf("[%s] %s", common.SystemName, stateLabel)
	if test {
		subject = fmt.Sprintf("[%s] [测试] 渠道可用性通知", common.SystemName)
	}

	var channelList strings.Builder
	if len(related) > 0 {
		channelList.WriteString("<h3>相关渠道</h3><ul>")
		limit := len(related)
		if limit > maxAvailabilityRelatedChannels {
			limit = maxAvailabilityRelatedChannels
		}
		for _, channel := range related[:limit] {
			channelList.WriteString(fmt.Sprintf("<li>#%d %s</li>", channel.ID, html.EscapeString(channel.Name)))
		}
		if len(related) > limit {
			channelList.WriteString(fmt.Sprintf("<li>另有 %d 个渠道</li>", len(related)-limit))
		}
		channelList.WriteString("</ul>")
	}

	var content string
	if channelScoped {
		content = fmt.Sprintf(
			"<h2>%s</h2><p>%s</p><table><tr><td>系统</td><td>%s</td></tr><tr><td>渠道</td><td>#%d %s</td></tr><tr><td>发生时间</td><td>%s</td></tr><tr><td>当前可用下游</td><td>%d</td></tr><tr><td>下游总数</td><td>%d</td></tr><tr><td>触发来源</td><td>%s</td></tr></table>",
			html.EscapeString(stateLabel),
			html.EscapeString(stateDescription),
			html.EscapeString(common.SystemName),
			transition.Snapshot.ChannelID,
			html.EscapeString(transition.Snapshot.ChannelName),
			html.EscapeString(occurredAt.Format(time.RFC1123Z)),
			transition.Snapshot.EnabledCount,
			transition.Snapshot.TotalCount,
			html.EscapeString(channelAvailabilitySourceLabel(source)),
		)
	} else {
		content = fmt.Sprintf(
			"<h2>%s</h2><p>%s</p><table><tr><td>系统</td><td>%s</td></tr><tr><td>发生时间</td><td>%s</td></tr><tr><td>当前启用渠道</td><td>%d</td></tr><tr><td>渠道总数</td><td>%d</td></tr><tr><td>触发来源</td><td>%s</td></tr></table>%s",
			html.EscapeString(stateLabel),
			html.EscapeString(stateDescription),
			html.EscapeString(common.SystemName),
			html.EscapeString(occurredAt.Format(time.RFC1123Z)),
			transition.Snapshot.EnabledCount,
			transition.Snapshot.TotalCount,
			html.EscapeString(channelAvailabilitySourceLabel(source)),
			channelList.String(),
		)
	}
	return subject, content
}

func buildChannelGroupAvailabilityEmail(event *model.ChannelAvailabilityNotificationEvent, related []ChannelAvailabilityRelatedChannel, occurredAt time.Time) (string, string) {
	stateLabel := fmt.Sprintf("分组「%s」全部渠道不可用", event.GroupName)
	stateDescription := fmt.Sprintf("分组「%s」当前没有可用渠道，请尽快检查组内渠道和上游服务。", event.GroupName)
	if event.ToAvailable {
		stateLabel = fmt.Sprintf("分组「%s」已恢复可用", event.GroupName)
		stateDescription = fmt.Sprintf("分组「%s」已恢复至少一个可用渠道。", event.GroupName)
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now()
	}

	var channelList strings.Builder
	if len(related) > 0 {
		channelList.WriteString("<h3>组内渠道</h3><ul>")
		limit := len(related)
		if limit > maxAvailabilityRelatedChannels {
			limit = maxAvailabilityRelatedChannels
		}
		for _, channel := range related[:limit] {
			status := "不可用"
			if channel.Removed {
				status = "已移出分组"
			} else if channel.Available {
				status = "可用"
			}
			trigger := ""
			if channel.Triggered {
				trigger = "<strong style=\"color:#b91c1c\">【触发项】</strong> "
			}
			channelList.WriteString(fmt.Sprintf(
				"<li>%s#%d %s — %s</li>",
				trigger,
				channel.ID,
				html.EscapeString(channel.Name),
				html.EscapeString(status),
			))
		}
		if len(related) > limit {
			channelList.WriteString(fmt.Sprintf("<li>另有 %d 个渠道</li>", len(related)-limit))
		}
		channelList.WriteString("</ul>")
	}

	subject := fmt.Sprintf("[%s] %s", common.SystemName, stateLabel)
	content := fmt.Sprintf(
		"<h2>%s</h2><p>%s</p><table><tr><td>系统</td><td>%s</td></tr><tr><td>渠道分组</td><td>%s</td></tr><tr><td>发生时间</td><td>%s</td></tr><tr><td>当前可用渠道</td><td>%d</td></tr><tr><td>分组渠道总数</td><td>%d</td></tr><tr><td>触发来源</td><td>%s</td></tr></table>%s",
		html.EscapeString(stateLabel),
		html.EscapeString(stateDescription),
		html.EscapeString(common.SystemName),
		html.EscapeString(event.GroupName),
		html.EscapeString(occurredAt.Format(time.RFC1123Z)),
		event.EnabledCount,
		event.TotalCount,
		html.EscapeString(channelAvailabilitySourceLabel(event.Source)),
		channelList.String(),
	)
	return subject, content
}

func channelAvailabilitySourceLabel(source string) string {
	switch source {
	case ChannelAvailabilitySourceAutomaticDisable:
		return "真实请求自动禁用"
	case ChannelAvailabilitySourceHealthCheck:
		return "渠道健康检查"
	case ChannelAvailabilitySourceHealthCheckPartial:
		return "已取消或部分完成的渠道健康检查"
	case ChannelAvailabilitySourceManualStatus:
		return "人工渠道状态变更"
	case ChannelAvailabilitySourceManualBatch:
		return "人工批量渠道状态变更"
	case ChannelAvailabilitySourceTag:
		return "渠道标签状态变更"
	case ChannelAvailabilitySourceCreate:
		return "新增渠道"
	case ChannelAvailabilitySourceCopy:
		return "复制渠道"
	case ChannelAvailabilitySourceEdit:
		return "编辑渠道"
	case ChannelAvailabilitySourceDelete:
		return "删除渠道"
	case ChannelAvailabilitySourceMultiKey:
		return "多 Key 状态变更"
	case "test email":
		return "测试邮件"
	default:
		return "渠道状态变更"
	}
}

func maskNotificationEmail(address string) string {
	at := strings.LastIndex(address, "@")
	if at <= 0 {
		return "***"
	}
	local := address[:at]
	if len(local) > 1 {
		local = local[:1] + "***"
	} else {
		local = "***"
	}
	return local + address[at:]
}
