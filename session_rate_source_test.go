package main

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionRateSourceIsolation(t *testing.T) {
	dir := t.TempDir()
	ids := make(chan string, 8)
	for i := 0; i < cap(ids); i++ {
		go func() {
			id, err := loadSessionRateSource(dir, "db", "5432", "fleet")
			if err != nil {
				t.Error(err)
			}
			ids <- id
		}()
	}
	id := <-ids
	if _, err := hex.DecodeString(id); err != nil || len(id) != 64 {
		t.Fatal("bad digest")
	}
	for i := 1; i < cap(ids); i++ {
		if <-ids != id {
			t.Fatal("unstable identity")
		}
	}
	for _, input := range [][4]string{{dir, "db2", "5432", "fleet"}, {dir, "db", "5433", "fleet"}, {dir, "db", "5432", "other"}, {t.TempDir(), "db", "5432", "fleet"}} {
		other, err := loadSessionRateSource(input[0], input[1], input[2], input[3])
		if err != nil || other == id {
			t.Fatal("different sources must not match")
		}
	}
	path := filepath.Join(dir, "session-rate-source.v1")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("permissions")
	}
	if err = os.WriteFile(path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if v, e := loadSessionRateSource(dir, "db", "5432", "fleet"); v != "" || e == nil {
		t.Fatal("corrupt seed reused")
	}
}
func TestSessionRateSourceOwnerStatus(t *testing.T) {
	old, token, probe := sessionRateSource, apiToken, authProbeURL
	defer func() { sessionRateSource, apiToken, authProbeURL = old, token, probe }()
	sessionRateSource, apiToken, authProbeURL = strings.Repeat("a", 64), "fixture-owner", ""
	for _, authorized := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/cars/1/companion-status", nil)
		if authorized {
			r.Header.Set("Authorization", "Bearer fixture-owner")
		}
		w := httptest.NewRecorder()
		handleCompanionStatus(w, r, "1")
		if !authorized {
			if w.Code != 401 || strings.Contains(w.Body.String(), sessionRateSource) {
				t.Fatal("exposed to unauthenticated request")
			}
			continue
		}
		var body struct {
			Data struct {
				Source string `json:"session_rate_source"`
				Car    int    `json:"car_id"`
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Data.Source != sessionRateSource || body.Data.Car != 1 {
			t.Fatal("missing authenticated source")
		}
	}
}
