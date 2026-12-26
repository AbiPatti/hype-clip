package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AbiPatti/hype-clip/internal/dashboard"
)

func TestRoutes(t *testing.T) {
	dir := t.TempDir()
	h := routes(dashboard.NewServer(nil, nil, "2026-12-24"), dir)
	get := func(method, path, body string) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if code, body := get(http.MethodGet, "/", ""); code != http.StatusNotFound || !strings.Contains(body, "run build") {
		t.Errorf("without a built page: %d %s", code, body)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("the page"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, body := get(http.MethodGet, "/", ""); code != http.StatusOK || body != "the page" {
		t.Errorf("with a built page: %d %s", code, body)
	}
	const rpc = "/twirp/hypeclip.dashboard.v1.DashboardService/GetStatus"
	if code, body := get(http.MethodPost, rpc, "{}"); code != http.StatusOK || !strings.Contains(body, "2026-12-24") {
		t.Errorf("GetStatus: %d %s", code, body)
	}
}
