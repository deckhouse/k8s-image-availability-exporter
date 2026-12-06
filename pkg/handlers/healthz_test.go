package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHealthz(t *testing.T) {
	for _, tt := range []struct {
		healthy bool
		code    int
		body    string
	}{
		{healthy: false, code: http.StatusInternalServerError, body: "Unhealthy"},
		{healthy: true, code: http.StatusOK, body: "OK"},
	} {
		UpdateHealth(tt.healthy)
		rec := httptest.NewRecorder()
		Healthz(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		require.Equal(t, tt.code, rec.Code)
		require.Equal(t, tt.body, rec.Body.String())
	}
}
