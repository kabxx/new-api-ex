package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaydto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type midjourneyRoundTripper func(*http.Request) (*http.Response, error)

func (f midjourneyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestDoMidjourneyHttpRequestHonorsExplicitDirectMode(t *testing.T) {
	oldHTTPClient := httpClient
	oldDirectHTTPClient := directHTTPClient
	t.Cleanup(func() {
		httpClient = oldHTTPClient
		directHTTPClient = oldDirectHTTPClient
	})

	usedDirect := false
	directHTTPClient = &http.Client{Transport: midjourneyRoundTripper(func(req *http.Request) (*http.Response, error) {
		usedDirect = true
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"code":1,"result":"direct-ok"}`)),
			Request:    req,
		}, nil
	})}
	httpClient = &http.Client{Transport: midjourneyRoundTripper(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("system client should not be used")
	})}

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "http://upstream.invalid/mj/submit", strings.NewReader(`{"prompt":"test"}`))
	request.Header.Set("Content-Type", "application/json")
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = request
	common.SetContextKey(ctx, constant.ContextKeyChannelSetting, relaydto.ChannelSettings{
		ProxyMode: relaydto.ChannelProxyModeDirect,
		Proxy:     "http://retained.invalid:8080",
	})

	response, _, err := DoMidjourneyHttpRequest(ctx, time.Second, request.URL.String())
	require.NoError(t, err)
	require.True(t, usedDirect)
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "direct-ok", response.Response.Result)
}
