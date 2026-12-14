package controller

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAutomaticChannelProbeBedrockNovaMode(t *testing.T) {
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
		ChannelType:       constant.ChannelTypeAws,
		UpstreamModelName: "nova-lite-v1:0",
	}}
	require.True(t, automaticTestUsesSynchronousModel(info))
	info.UpstreamModelName = "claude-sonnet-4-6"
	require.False(t, automaticTestUsesSynchronousModel(info))
}

func TestChannelHealthProbeRequestMode(t *testing.T) {
	const (
		chatChunk  = "data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n"
		chatStream = chatChunk +
			"data: {\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1,\"total_tokens\":4}}\n\n" +
			"data: [DONE]\n\n"
		chatJSON      = `{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
		embeddingJSON = `{"object":"list","data":[{"index":0,"object":"embedding","embedding":[0.5]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`
		compactJSON   = `{"object":"response.compaction","output":[],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`
		cohereStream  = "{\"event_type\":\"text-generation\",\"text\":\"ok\"}\n" +
			"{\"event_type\":\"stream-end\",\"is_finished\":true,\"finish_reason\":\"COMPLETE\",\"response\":{\"meta\":{\"billed_units\":{\"input_tokens\":3,\"output_tokens\":1}}}}\n"
		responseJSON = `{"object":"response","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`
		codexStream  = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
			`data: {"type":"response.completed","response":` + responseJSON + "}\n\n"
	)
	for _, tt := range []struct {
		name         string
		channelType  int
		model        string
		setting      string
		mode         string
		manual       bool
		manualStream *bool
		wantPath     string
		wantStream   *bool
		upstream     string
		truncated    bool
	}{
		{name: "scheduled default for legacy settings", model: "gpt-4o-mini", mode: operation_setting.ChannelTestModeScheduledAll, wantPath: "/v1/chat/completions", wantStream: common.GetPointer(true), upstream: chatStream},
		{name: "active scheduling respects false", model: "gpt-4o-mini", setting: `{"auto_test_stream":false}`, mode: operation_setting.ChannelTestModeScheduledAll, wantPath: "/v1/chat/completions", wantStream: common.GetPointer(false), upstream: chatJSON},
		{name: "passive recovery defaults to stream", model: "gpt-4o-mini", mode: operation_setting.ChannelTestModePassiveRecovery, wantPath: "/v1/chat/completions", wantStream: common.GetPointer(true), upstream: chatStream},
		{name: "passive recovery respects false", model: "gpt-4o-mini", setting: `{"auto_test_stream":false}`, mode: operation_setting.ChannelTestModePassiveRecovery, wantPath: "/v1/chat/completions", wantStream: common.GetPointer(false), upstream: chatJSON},
		{name: "partial stream cannot recover channel", model: "gpt-4o-mini", mode: operation_setting.ChannelTestModePassiveRecovery, wantPath: "/v1/chat/completions", wantStream: common.GetPointer(true), upstream: chatChunk, truncated: true},
		{name: "partial Ollama stream cannot recover channel", channelType: constant.ChannelTypeOllama, model: "llama3.2", mode: operation_setting.ChannelTestModePassiveRecovery, wantPath: "/api/chat", wantStream: common.GetPointer(true), upstream: "{\"message\":{\"role\":\"assistant\",\"content\":\"ok\"},\"done\":false}\n", truncated: true},
		{name: "complete Ollama stream recovers channel", channelType: constant.ChannelTypeOllama, model: "llama3.2", mode: operation_setting.ChannelTestModePassiveRecovery, wantPath: "/api/chat", wantStream: common.GetPointer(true), upstream: "{\"message\":{\"role\":\"assistant\",\"content\":\"ok\"},\"done\":false}\n{\"done\":true,\"prompt_eval_count\":3,\"eval_count\":1}\n"},
		{name: "legacy Azure rejects stream options", channelType: constant.ChannelTypeAzure, model: "gpt-4o-mini", mode: operation_setting.ChannelTestModeScheduledAll, wantPath: "/openai/deployments/gpt-4o-mini/chat/completions", wantStream: common.GetPointer(true), upstream: chatStream},
		{name: "embedding ignores true", model: "test-embed", setting: `{"auto_test_stream":true}`, mode: operation_setting.ChannelTestModeScheduledAll, wantPath: "/v1/embeddings", upstream: embeddingJSON},
		{name: "compact uses synchronous requests", model: "gpt-4o-mini" + ratio_setting.CompactModelSuffix, mode: operation_setting.ChannelTestModeScheduledAll, wantPath: "/v1/responses/compact", upstream: compactJSON},
		{name: "codex maintains default streaming", channelType: constant.ChannelTypeCodex, model: "gpt-5.3-codex", mode: operation_setting.ChannelTestModeScheduledAll, wantPath: "/backend-api/codex/responses", wantStream: common.GetPointer(true), upstream: codexStream},
		{name: "codex requires streaming even with false", channelType: constant.ChannelTypeCodex, model: "gpt-5.3-codex", setting: `{"auto_test_stream":false}`, mode: operation_setting.ChannelTestModePassiveRecovery, wantPath: "/backend-api/codex/responses", wantStream: common.GetPointer(true), upstream: codexStream},
		{name: "codex compact uses synchronous requests", channelType: constant.ChannelTypeCodex, model: "gpt-5.3-codex" + ratio_setting.CompactModelSuffix, mode: operation_setting.ChannelTestModeScheduledAll, wantPath: "/backend-api/codex/responses/compact", upstream: compactJSON},
		{name: "cohere streams through Gin response writer", channelType: constant.ChannelTypeCohere, model: "command-r", mode: operation_setting.ChannelTestModeScheduledAll, wantPath: "/v1/chat", wantStream: common.GetPointer(true), upstream: cohereStream},
		{name: "vertex imagen uses synchronous prediction", channelType: constant.ChannelTypeVertexAi, model: "image-alias", mode: operation_setting.ChannelTestModeScheduledAll, wantPath: "/v1/publishers/google/models/imagen-4.0-generate-001:predict", upstream: `{"predictions":[{"bytesBase64Encoded":"aW1hZ2U="}]}`},
		{name: "manual single probe stays synchronous", model: "gpt-4o-mini", setting: `{"auto_test_stream":true}`, manualStream: common.GetPointer(false), wantPath: "/v1/chat/completions", wantStream: common.GetPointer(false), upstream: chatJSON},
		{name: "manual single probe honors streaming", model: "gpt-4o-mini", setting: `{"auto_test_stream":false}`, manualStream: common.GetPointer(true), wantPath: "/v1/chat/completions", wantStream: common.GetPointer(true), upstream: chatStream},
		{name: "manual batch retains synchronous request", model: "gpt-4o-mini", setting: `{"auto_test_stream":true}`, mode: operation_setting.ChannelTestModeScheduledAll, manual: true, wantPath: "/v1/chat/completions", wantStream: common.GetPointer(false), upstream: chatJSON},
	} {
		t.Run(tt.name, func(t *testing.T) {
			previousDB, previousLogDB := model.DB, model.LOG_DB
			previousMainType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
			previousRedis := common.RedisEnabled
			previousAutomaticEnable := common.AutomaticEnableChannelEnabled
			previousStreamingTimeout := constant.StreamingTimeout
			common.AutomaticEnableChannelEnabled = true
			constant.StreamingTimeout = 30
			t.Cleanup(func() {
				model.DB, model.LOG_DB = previousDB, previousLogDB
				common.SetDatabaseTypes(previousMainType, previousLogType)
				common.RedisEnabled = previousRedis
				common.AutomaticEnableChannelEnabled = previousAutomaticEnable
				constant.StreamingTimeout = previousStreamingTimeout
			})
			db := setupChannelAvailabilityMutationControllerTest(t)
			require.NoError(t, db.AutoMigrate(&model.Log{}, &model.ChannelFailureState{}))

			rootUser := model.User{Username: "probe-operator", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default"}
			rootUser.SetSetting(dto.UserSetting{AcceptUnsetRatioModel: true})
			require.NoError(t, db.Create(&rootUser).Error)

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				body, err := io.ReadAll(req.Body)
				if !assert.NoError(t, err) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var payload struct {
					Stream        *bool              `json:"stream"`
					StreamOptions *dto.StreamOptions `json:"stream_options"`
				}
				if !assert.NoError(t, common.Unmarshal(body, &payload)) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if req.URL.Path == "/backend-api/codex/responses" && (payload.Stream == nil || !*payload.Stream) {
					http.Error(w, "Stream must be set to true", http.StatusBadRequest)
					return
				}
				if !assert.Equal(t, http.MethodPost, req.Method) ||
					!assert.Equal(t, tt.wantPath, req.URL.Path) ||
					!assert.Equal(t, tt.wantStream, payload.Stream) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tt.wantStream != nil && *tt.wantStream {
					assert.Equal(t, "text/event-stream", req.Header.Get("Accept"))
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					assert.NotEqual(t, "text/event-stream", req.Header.Get("Accept"))
					w.Header().Set("Content-Type", "application/json")
				}
				if req.URL.Query().Get("api-version") == "2024-06-01" && payload.StreamOptions != nil {
					http.Error(w, "Unrecognized request argument supplied: stream_options", http.StatusBadRequest)
					return
				}
				if tt.truncated {
					w.Header().Set("Content-Length", strconv.Itoa(len(tt.upstream)+1024))
				}
				_, _ = io.WriteString(w, tt.upstream)
			}))
			defer upstream.Close()

			channel := model.Channel{
				Name: "probe", Type: constant.ChannelTypeOpenAI, Key: "test-key",
				Status: common.ChannelStatusEnabled, Models: tt.model,
				Group: "default", BaseURL: common.GetPointer(upstream.URL),
			}
			if tt.channelType != 0 {
				channel.Type = tt.channelType
			}
			if tt.channelType == constant.ChannelTypeCodex {
				channel.Key = `{"access_token":"test-token","account_id":"test-account"}`
			}
			if tt.channelType == constant.ChannelTypeAzure {
				channel.Other = "2024-06-01"
			}
			if tt.channelType == constant.ChannelTypeVertexAi {
				channel.OtherSettings = `{"vertex_key_type":"api_key"}`
				channel.ModelMapping = common.GetPointer(`{"image-alias":"imagen-4.0-generate-001"}`)
			}
			if tt.mode == operation_setting.ChannelTestModePassiveRecovery {
				channel.Status = common.ChannelStatusAutoDisabled
			}
			if tt.setting != "" {
				channel.Setting = common.GetPointer(tt.setting)
				require.NoError(t, channel.NormalizeSettings())
			}
			require.NoError(t, db.Create(&channel).Error)

			if tt.manualStream != nil {
				result := testChannel(context.Background(), &channel, rootUser.Id, tt.model, "", *tt.manualStream)
				require.NoError(t, result.localErr)
				require.Nil(t, result.newAPIError)
				return
			}

			summary, err := runChannelTestTask(context.Background(), tt.mode, tt.manual, nil)
			require.NoError(t, err)
			assert.Equal(t, 1, summary.Tested)
			if tt.truncated {
				assert.Equal(t, 1, summary.Failed)
				assert.Zero(t, summary.Enabled)
				var updated model.Channel
				require.NoError(t, db.First(&updated, channel.Id).Error)
				assert.Equal(t, common.ChannelStatusAutoDisabled, updated.Status)
				return
			}
			assert.Equal(t, 1, summary.Succeeded)
			if tt.mode == operation_setting.ChannelTestModePassiveRecovery {
				assert.Equal(t, 1, summary.Enabled)
				var updated model.Channel
				require.NoError(t, db.First(&updated, channel.Id).Error)
				assert.Equal(t, common.ChannelStatusEnabled, updated.Status)
			}
		})
	}
}
