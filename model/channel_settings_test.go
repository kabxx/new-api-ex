package model

import (
	"testing"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChannelValidateSettingsRejectsInvalidHTTPTransport(t *testing.T) {
	tests := []struct {
		name    string
		setting dto.ChannelSettings
		wantErr string
	}{
		{
			name:    "auto with shards is valid",
			setting: dto.ChannelSettings{HTTPProtocol: "auto", HTTP2ConnectionShards: 4},
		},
		{
			name:    "http1 with shards greater than one rejected",
			setting: dto.ChannelSettings{HTTPProtocol: "http1", HTTP2ConnectionShards: 2},
			wantErr: "http2_connection_shards",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &Channel{}
			channel.SetSetting(tt.setting)
			err := channel.ValidateSettings()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestChannelSetSettingClearsProxyOutsideCustomMode(t *testing.T) {
	for _, mode := range []dto.ChannelProxyMode{dto.ChannelProxyModeSystem, dto.ChannelProxyModeDirect} {
		t.Run(string(mode), func(t *testing.T) {
			channel := &Channel{}
			channel.SetSetting(dto.ChannelSettings{
				ProxyMode: mode,
				Proxy:     "http://proxy.example:8080",
			})
			assert.Empty(t, channel.GetSetting().Proxy)
			require.NoError(t, channel.ValidateSettings())
		})
	}
}

func TestChannelNormalizeSettingsClearsCraftedRetainedProxy(t *testing.T) {
	channel := &Channel{
		Setting: func() *string {
			value := `{"proxy_mode":"direct","proxy":"http://proxy.example:8080"}`
			return &value
		}(),
	}

	require.NoError(t, channel.NormalizeSettings())
	settings := channel.GetSetting()
	assert.Equal(t, dto.ChannelProxyModeDirect, settings.ProxyMode)
	assert.Empty(t, settings.Proxy)
}

func TestChannelValidateSettingsRequiresValidCustomProxy(t *testing.T) {
	channel := &Channel{}
	channel.SetSetting(dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeCustom,
		Proxy:     "not a proxy URL",
	})
	require.ErrorContains(t, channel.ValidateSettings(), "invalid channel proxy")
}

func TestAdvancedCustomChannelRequiresModelListRouteOnlyWhenUpdateChecksEnabled(t *testing.T) {
	inferenceRoute := dto.AdvancedCustomRoute{
		IncomingPath: "/v1/chat/completions",
		UpstreamPath: "/v1/chat/completions",
		Converter:    "none",
	}

	tests := []struct {
		name          string
		checksEnabled bool
		routes        []dto.AdvancedCustomRoute
		wantErr       string
	}{
		{
			name:   "legacy channel without discovery route remains valid",
			routes: []dto.AdvancedCustomRoute{inferenceRoute},
		},
		{
			name:          "enabled checks require discovery route",
			checksEnabled: true,
			routes:        []dto.AdvancedCustomRoute{inferenceRoute},
			wantErr:       dto.AdvancedCustomModelListPath,
		},
		{
			name:          "enabled checks accept discovery route",
			checksEnabled: true,
			routes: []dto.AdvancedCustomRoute{
				inferenceRoute,
				{
					IncomingPath: dto.AdvancedCustomModelListPath,
					UpstreamPath: dto.AdvancedCustomModelListPath,
					Converter:    "none",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &Channel{Type: constant.ChannelTypeAdvancedCustom}
			channel.SetOtherSettings(dto.ChannelOtherSettings{
				UpstreamModelUpdateCheckEnabled: tt.checksEnabled,
				AdvancedCustom: &dto.AdvancedCustomConfig{
					Routes: tt.routes,
				},
			})

			err := channel.ValidateSettings()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}
