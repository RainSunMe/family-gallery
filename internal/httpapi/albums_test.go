package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// Renaming is a family action, not an administrative one: whoever may create an
// album has to be able to fix a name they just got wrong. The route is mounted
// without requireAdmin, so these tests call the handler directly with a family
// principal in the context.
func TestUpdateAlbumRenamesAsFamily(t *testing.T) {
	api := newIntegrationAPI(t)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/albums/a", strings.NewReader(`{"name":"  Summer 2026  ","description":"  beach  "}`))
	request.Header.Set("Content-Type", "application/json")
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("albumID", "a")
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	request = request.WithContext(context.WithValue(request.Context(), principalKey, Principal{Role: "family"}))

	api.updateAlbum(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var name, description string
	if err := api.db.QueryRow(`SELECT name,description FROM albums WHERE id='a'`).Scan(&name, &description); err != nil {
		t.Fatalf("read album: %v", err)
	}
	if name != "Summer 2026" {
		t.Fatalf("name = %q, want the trimmed value", name)
	}
	if description != "beach" {
		t.Fatalf("description = %q, want the trimmed value", description)
	}
}

func TestUpdateAlbumRejectsEmptyOrOverlongName(t *testing.T) {
	api := newIntegrationAPI(t)
	for _, body := range []string{
		`{"name":"   "}`,
		`{"name":"` + strings.Repeat("长", 41) + `"}`,
	} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPatch, "/api/v1/albums/a", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		routeContext := chi.NewRouteContext()
		routeContext.URLParams.Add("albumID", "a")
		request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
		api.updateAlbum(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d, want 400", body, recorder.Code)
		}
	}
}
