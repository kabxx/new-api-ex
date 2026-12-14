package service

import (
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/require"
)

func TestGetHttpClientForChannelSettingsSelectsProxyMode(t *testing.T) {
	oldHTTPClient := httpClient
	oldDirectHTTPClient := directHTTPClient
	oldSSRFProtectedHTTPClient := ssrfProtectedHTTPClient
	oldDirectSSRFProtectedHTTPClient := directSSRFProtectedHTTPClient
	t.Cleanup(func() {
		InvalidateProxyClient("http://proxy.example:8080")
		httpClient = oldHTTPClient
		directHTTPClient = oldDirectHTTPClient
		ssrfProtectedHTTPClient = oldSSRFProtectedHTTPClient
		directSSRFProtectedHTTPClient = oldDirectSSRFProtectedHTTPClient
	})
	InitHttpClient()

	systemClient, err := GetHttpClientForChannelSettings(dto.ChannelSettings{ProxyMode: dto.ChannelProxyModeSystem})
	require.NoError(t, err)
	require.Same(t, httpClient, systemClient)
	systemTransport, ok := systemClient.Transport.(*http.Transport)
	require.True(t, ok)
	require.NotNil(t, systemTransport.Proxy)

	legacyClient, err := GetHttpClientForChannelSettings(dto.ChannelSettings{})
	require.NoError(t, err)
	require.Same(t, httpClient, legacyClient)

	customClient, err := GetHttpClientForChannelSettings(dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeCustom,
		Proxy:     "http://proxy.example:8080",
	})
	require.NoError(t, err)
	customTransport, ok := customClient.Transport.(*http.Transport)
	require.True(t, ok)
	require.NotNil(t, customTransport.Proxy)

	directClient, err := GetHttpClientForChannelSettings(dto.ChannelSettings{ProxyMode: dto.ChannelProxyModeDirect})
	require.NoError(t, err)
	directTransport, ok := directClient.Transport.(*http.Transport)
	require.True(t, ok)
	require.Nil(t, directTransport.Proxy)
}

func TestGetHttpClientForChannelSettingsRejectsInvalidExplicitMode(t *testing.T) {
	_, err := GetHttpClientForChannelSettings(dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeCustom,
	})
	require.Error(t, err)
}

func TestGetHttpClientWithProxySettingsRejectsInvalidExplicitMode(t *testing.T) {
	_, err := GetHttpClientWithProxySettings("http://retained.example:8080", dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeCustom,
	})
	require.Error(t, err)

	_, err = GetHttpClientWithProxySettings("", dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyMode("unknown"),
	})
	require.Error(t, err)
}

func TestGetHttpClientWithProxySettingsHonorsExplicitModeOverRetainedAddress(t *testing.T) {
	oldHTTPClient := httpClient
	oldDirectHTTPClient := directHTTPClient
	t.Cleanup(func() {
		ResetProxyClientCache()
		httpClient = oldHTTPClient
		directHTTPClient = oldDirectHTTPClient
	})
	InitHttpClient()

	retainedProxy := "http://proxy.example:8080"
	systemClient, err := GetHttpClientWithProxySettings(retainedProxy, dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeSystem,
		Proxy:     retainedProxy,
	})
	require.NoError(t, err)
	require.Same(t, httpClient, systemClient)

	directClient, err := GetHttpClientWithProxySettings(retainedProxy, dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeDirect,
		Proxy:     retainedProxy,
	})
	require.NoError(t, err)
	directTransport, ok := directClient.Transport.(*http.Transport)
	require.True(t, ok)
	require.Nil(t, directTransport.Proxy)

	customClient, err := GetHttpClientWithProxySettings("http://ignored.example:8080", dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeCustom,
		Proxy:     retainedProxy,
	})
	require.NoError(t, err)
	customTransport, ok := customClient.Transport.(*http.Transport)
	require.True(t, ok)
	require.NotNil(t, customTransport.Proxy)
}

func TestGetHttpClientForChannelSettingsRetainsTransportPolicyForDirectMode(t *testing.T) {
	oldHTTPClient := httpClient
	oldDirectHTTPClient := directHTTPClient
	t.Cleanup(func() {
		ResetProxyClientCache()
		httpClient = oldHTTPClient
		directHTTPClient = oldDirectHTTPClient
	})
	InitHttpClient()

	client, err := GetHttpClientForChannelSettings(dto.ChannelSettings{
		ProxyMode:             dto.ChannelProxyModeDirect,
		HTTPProtocol:          dto.HTTPProtocolHTTP1,
		HTTP2ConnectionShards: 4,
	})
	require.NoError(t, err)
	transport, ok := client.Transport.(*http.Transport)
	require.True(t, ok, "HTTP/1 mode must use a plain transport")
	require.Nil(t, transport.Proxy)
	require.False(t, transport.ForceAttemptHTTP2)
}

func TestGetHttpClientForChannelFetchUsesProtectedClientForSystemAndDirect(t *testing.T) {
	oldHTTPClient := httpClient
	oldDirectHTTPClient := directHTTPClient
	oldSSRFProtectedHTTPClient := ssrfProtectedHTTPClient
	oldDirectSSRFProtectedHTTPClient := directSSRFProtectedHTTPClient
	t.Cleanup(func() {
		ResetProxyClientCache()
		httpClient = oldHTTPClient
		directHTTPClient = oldDirectHTTPClient
		ssrfProtectedHTTPClient = oldSSRFProtectedHTTPClient
		directSSRFProtectedHTTPClient = oldDirectSSRFProtectedHTTPClient
	})
	InitHttpClient()

	systemClient, err := GetHttpClientForChannelFetch(dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeSystem,
		Proxy:     "http://retained.invalid:8080",
	})
	require.NoError(t, err)
	require.Same(t, ssrfProtectedHTTPClient, systemClient)

	directClient, err := GetHttpClientForChannelFetch(dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeDirect,
		Proxy:     "http://retained.invalid:8080",
	})
	require.NoError(t, err)
	require.Same(t, directSSRFProtectedHTTPClient, directClient)

	customClient, err := GetHttpClientForChannelFetch(dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeCustom,
		Proxy:     "http://proxy.example:8080",
	})
	require.NoError(t, err)
	require.NotSame(t, ssrfProtectedHTTPClient, customClient)
	customTransport, ok := customClient.Transport.(*http.Transport)
	require.True(t, ok)
	require.NotNil(t, customTransport.Proxy)
}

func TestGetHttpClientForChannelFetchRejectsInvalidExplicitMode(t *testing.T) {
	_, err := GetHttpClientForChannelFetch(dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyMode("invalid"),
		Proxy:     "http://retained.invalid:8080",
	})
	require.Error(t, err)
}

func TestResolveChannelProxyUsesDirectMarkerForLegacyTaskAdaptors(t *testing.T) {
	require.Empty(t, ResolveChannelProxy(dto.ChannelSettings{ProxyMode: dto.ChannelProxyModeSystem}))
	require.Empty(t, ResolveChannelProxy(dto.ChannelSettings{}))
	require.Equal(t, "http://proxy.example:8080", ResolveChannelProxy(dto.ChannelSettings{
		ProxyMode: dto.ChannelProxyModeCustom,
		Proxy:     " http://proxy.example:8080 ",
	}))
	direct := ResolveChannelProxy(dto.ChannelSettings{ProxyMode: dto.ChannelProxyModeDirect})
	require.Equal(t, DirectProxyURL, direct)
	require.True(t, IsDirectProxy(direct))
}
