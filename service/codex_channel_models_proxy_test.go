package service

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/require"
)

func TestFetchCodexChannelModelsHonorsExplicitDirectProxyMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/backend-api/codex/models", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"slug":"gpt-test"}]}`))
	}))
	defer server.Close()

	baseURL := server.URL
	channel := &model.Channel{
		Type:    constant.ChannelTypeCodex,
		Key:     `{"access_token":"access-token","account_id":"account-id"}`,
		BaseURL: &baseURL,
	}
	channel.SetSetting(dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeDirect,
		// The retained address must be ignored in explicit direct mode.
		Proxy: "http://127.0.0.1:1",
	})

	latestCodexClientVersion.Lock()
	oldVersion, oldExpiry := latestCodexClientVersion.version, latestCodexClientVersion.expiresAt
	latestCodexClientVersion.version = "test-version"
	latestCodexClientVersion.expiresAt = time.Now().Add(time.Hour)
	latestCodexClientVersion.Unlock()
	t.Cleanup(func() {
		latestCodexClientVersion.Lock()
		latestCodexClientVersion.version = oldVersion
		latestCodexClientVersion.expiresAt = oldExpiry
		latestCodexClientVersion.Unlock()
	})

	models, err := FetchCodexChannelModels(channel)
	require.NoError(t, err)
	require.Contains(t, models, "gpt-test")
}
