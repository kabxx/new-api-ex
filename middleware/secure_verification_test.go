package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSecureVerificationRequiredRespectsSelfUseMode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalSelfUseMode := operation_setting.SelfUseModeEnabled
	t.Cleanup(func() {
		operation_setting.SelfUseModeEnabled = originalSelfUseMode
	})

	tests := []struct {
		name              string
		selfUseMode       bool
		wantStatus        int
		wantHandlerCalled bool
		wantErrorCode     string
	}{
		{
			name:              "self-use mode bypasses security proof",
			selfUseMode:       true,
			wantStatus:        http.StatusNoContent,
			wantHandlerCalled: true,
		},
		{
			name:          "standard mode still requires security proof",
			selfUseMode:   false,
			wantStatus:    http.StatusForbidden,
			wantErrorCode: "SECURITY_PROOF_REQUIRED",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			operation_setting.SelfUseModeEnabled = test.selfUseMode
			handlerCalled := false
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Set("id", 1)
				c.Set("session_id", "session-1")
				c.Set("auth_version", int64(1))
				c.Set("session_version", int64(1))
				c.Next()
			})
			router.GET("/channel-key", SecureVerificationRequired(), func(c *gin.Context) {
				handlerCalled = true
				verified, exists := c.Get("secure_verified")
				require.True(t, exists)
				assert.Equal(t, true, verified)
				c.Status(http.StatusNoContent)
			})

			request := httptest.NewRequest(http.MethodGet, "/channel-key", nil)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			assert.Equal(t, test.wantStatus, response.Code)
			assert.Equal(t, test.wantHandlerCalled, handlerCalled)
			if test.wantErrorCode == "" {
				return
			}
			var body struct {
				Code string `json:"code"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &body))
			assert.Equal(t, test.wantErrorCode, body.Code)
		})
	}
}
