package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetChannelSameChannelRetryKeyPolicy(t *testing.T) {
	tests := []struct {
		name         string
		tryOtherKeys bool
		wantSameKey  bool
	}{
		{name: "preserve current key", wantSameKey: true},
		{name: "rotate untried key", tryOtherKeys: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			channel := &model.Channel{
				Id:   7,
				Name: "multi-key",
				Key:  "key-a\nkey-b",
				ChannelInfo: model.ChannelInfo{
					IsMultiKey: true,
				},
			}
			require.Nil(t, middleware.SetupContextForSelectedChannel(c, channel, "model"))
			firstKey := common.GetContextKeyString(c, constant.ContextKeyChannelKey)
			firstKeyIndex := common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex)

			retryParam := service.NewRetryParam(c, "default", "model", "/v1/responses")
			retryParam.Setting.SameChannelRetryTimes = 1
			retryParam.Setting.TryOtherKeys = test.tryOtherKeys
			delete(c.Keys, string(constant.ContextKeyChannelPriority))
			retryParam.RecordSelection(channel.Id, firstKeyIndex, true)
			retryParam.AdvanceRetry(channel, false)

			selected, newAPIError := getChannel(c, &relaycommon.RelayInfo{
				OriginModelName: "model",
				ChannelMeta:     &relaycommon.ChannelMeta{},
			}, retryParam)

			require.Nil(t, newAPIError)
			require.Same(t, channel, selected)
			selectedKey := common.GetContextKeyString(c, constant.ContextKeyChannelKey)
			if test.wantSameKey {
				assert.Equal(t, firstKey, selectedKey)
				assert.Equal(t, firstKeyIndex, common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex))
			} else {
				assert.NotEqual(t, firstKey, selectedKey)
				assert.NotEqual(t, firstKeyIndex, common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex))
			}
		})
	}
}
