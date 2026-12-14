package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSystemProxyURL(t *testing.T) {
	tests := []struct {
		name          string
		proxySpec     string
		requestScheme string
		wantURL       string
		wantNil       bool
		wantErr       string
	}{
		{
			name:          "generic proxy",
			proxySpec:     "proxy.example:8080",
			requestScheme: "https",
			wantURL:       "http://proxy.example:8080",
		},
		{
			name:          "scheme specific proxy",
			proxySpec:     "http=http-proxy.example:8080;https=https-proxy.example:8443",
			requestScheme: "https",
			wantURL:       "http://https-proxy.example:8443",
		},
		{
			name:          "scheme without configured proxy",
			proxySpec:     "http=http-proxy.example:8080",
			requestScheme: "https",
			wantNil:       true,
		},
		{
			name:          "unsupported proxy scheme",
			proxySpec:     "socks5://proxy.example:1080",
			requestScheme: "https",
			wantErr:       "unsupported system proxy scheme",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proxyURL, err := parseSystemProxyURL(tt.proxySpec, tt.requestScheme)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			if tt.wantNil {
				assert.Nil(t, proxyURL)
				return
			}
			require.NotNil(t, proxyURL)
			assert.Equal(t, tt.wantURL, proxyURL.String())
		})
	}
}

func TestSystemProxyBypassesHost(t *testing.T) {
	assert.True(t, systemProxyBypassesHost("localhost", "<local>;*.example.com"))
	assert.True(t, systemProxyBypassesHost("api.example.com", "<local>;*.example.com"))
	assert.True(t, systemProxyBypassesHost("10.0.1.7", "10.0.*"))
	assert.False(t, systemProxyBypassesHost("api.example.net", "<local>;*.example.com"))
	assert.False(t, systemProxyBypassesHost("localhost.example", "<local>"))
}
