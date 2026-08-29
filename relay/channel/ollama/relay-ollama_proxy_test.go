package ollama

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/service"
	"github.com/stretchr/testify/require"
)

func TestFetchOllamaModelsWithProxyHonorsDirectMarker(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"name":"llama3"}]}`))
	}))
	t.Cleanup(server.Close)

	models, err := FetchOllamaModelsWithProxy(server.URL, "", service.DirectProxyURL)
	require.NoError(t, err)
	require.Len(t, models, 1)
	require.Equal(t, "llama3", models[0].Name)
}
