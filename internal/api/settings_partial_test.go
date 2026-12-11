package api

import (
	"net/http"
	"testing"
)

// TestSettingsPartialUpdatePreservesSiblingFields pins the pointer-field
// semantics of PUT /settings: absent fields keep stored values, while an
// explicitly-sent empty string clears the field.
func TestSettingsPartialUpdatePreservesSiblingFields(t *testing.T) {
	srv, h, _, _ := setupTestServer(t)

	// Seed app + cd2 settings via a full save first.
	seed := doReq(t, h, http.MethodPut, "/api/v1/settings", map[string]any{
		"app": map[string]any{
			"local_media_root":      "/media",
			"p115_library_root_cid": "1001",
			"trash_retention_days":  30,
		},
		"cd2": map[string]any{
			"enabled":            true,
			"address":            "http://cd2:19798",
			"username":           "alice",
			"library_root":       "/115open/media",
			"loom_extract_path":  "/extract",
			"loom_offline_path":  "/offline",
			"root_path":          "/115open",
			"min_interval_ms":    350,
		},
	})
	if seed.Code != http.StatusOK {
		t.Fatalf("seed settings failed: %d %s", seed.Code, seed.Body.String())
	}

	// Partial app update (notify toggle only, as the UI now sends) must not
	// wipe sibling fields like p115_library_root_cid.
	partial := doReq(t, h, http.MethodPut, "/api/v1/settings", map[string]any{
		"app": map[string]any{"notify_via_loom": false},
	})
	if partial.Code != http.StatusOK {
		t.Fatalf("partial app save failed: %d %s", partial.Code, partial.Body.String())
	}
	st := srv.loadAppSettings()
	if st.P115LibraryRootCID != "1001" {
		t.Fatalf("p115_library_root_cid wiped by partial update: %q", st.P115LibraryRootCID)
	}
	if st.NotifyViaLoom == nil || *st.NotifyViaLoom {
		t.Fatalf("notify_via_loom should be false after explicit save")
	}

	// Partial CD2 save (as saveP115AndCD2 sends) must preserve username and
	// loom paths, and explicit empty library_root must clear the old value.
	cd2Partial := doReq(t, h, http.MethodPut, "/api/v1/settings", map[string]any{
		"cd2": map[string]any{
			"enabled":         true,
			"address":         "http://cd2:19798",
			"root_path":       "/115open",
			"library_root":    "",
			"min_interval_ms": 350,
			"clear_password":  true,
		},
	})
	if cd2Partial.Code != http.StatusOK {
		t.Fatalf("partial cd2 save failed: %d %s", cd2Partial.Code, cd2Partial.Body.String())
	}
	cd2St := srv.loadCD2Settings()
	if cd2St.Username != "alice" {
		t.Fatalf("cd2 username wiped by partial save: %q", cd2St.Username)
	}
	if cd2St.LoomExtractPath != "/extract" || cd2St.LoomOfflinePath != "/offline" {
		t.Fatalf("loom paths wiped by partial save: extract=%q offline=%q", cd2St.LoomExtractPath, cd2St.LoomOfflinePath)
	}
	// Stored value must be cleared by the explicit empty string; the
	// effective load falls back to RootPath when empty (existing semantics).
	var rawCD2 struct {
		LibraryRoot string `json:"library_root"`
	}
	if ok, _ := srv.store.GetJSON("cd2_settings", &rawCD2); !ok || rawCD2.LibraryRoot != "" {
		t.Fatalf("explicit empty library_root should clear stored value, got %q ok=%v", rawCD2.LibraryRoot, ok)
	}
	if cd2St.LibraryRoot != "/115open" {
		t.Fatalf("empty library_root should effectively fall back to root path, got %q", cd2St.LibraryRoot)
	}
}
