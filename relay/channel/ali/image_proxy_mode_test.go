package ali

import (
	"net/http/httptest"
	"testing"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestResponseAli2OpenAIImageRejectsInvalidProxyMode(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	info := &relaycommon.RelayInfo{
		StartTime: time.Unix(1, 0),
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelSetting: dto.ChannelSettings{ProxyMode: dto.ChannelProxyMode("invalid")},
		},
	}

	_, err := responseAli2OpenAIImage(c, &AliResponse{}, nil, info, "b64_json")
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid channel proxy mode")
}
