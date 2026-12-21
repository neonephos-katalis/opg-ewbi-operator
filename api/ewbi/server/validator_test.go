package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
)

// The GSMA partnerStatusLink callback requires federationContextId in the body, although the
// FederationContextId schema is readOnly: the validator must accept it.
func TestValidatorAcceptsFederationContextIdInCallback(t *testing.T) {
	e := echo.New()
	e.Use(Validator())
	e.POST("/:federationCallbackId/partnerStatusLink", func(c echo.Context) error {
		return c.NoContent(http.StatusNoContent)
	})

	body := `{
		"federationContextId": "16576885-ad7d-5520-84ad-e548f5836d86",
		"objectType": "ZONES",
		"operationType": "ADD",
		"modificationDate": "2026-12-19T10:00:00Z",
		"addZones": [{"zoneId": "hospital-01", "geolocation": "45.1116,7.6708", "geographyDetails": "Zone Test"}]
	}`
	req := httptest.NewRequest(http.MethodPost, "/16576885-ad7d-5520-84ad-e548f5836d86/partnerStatusLink", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body: %s", rec.Code, rec.Body.String())
	}
}
