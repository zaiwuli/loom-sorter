package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestHandshakeAdoptsFirstSecret verifies one-click pairing from the Loom
// side when Sorter has no secret configured yet: the first handshake is
// accepted and adopts the presented secret, after which link notify is
// fail-closed with that secret.
func TestHandshakeAdoptsFirstSecret(t *testing.T) {
	_, h, _, _ := setupTestServer(t)
	ts := httptest.NewServer(h)
	defer ts.Close()

	body, _ := json.Marshal(map[string]any{
		"loom_url": "http://loom.example:5656",
		"secret":   "first-pair-code",
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/link/handshake", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Link-Secret", "first-pair-code")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected first handshake adopted, got HTTP %d", resp.StatusCode)
	}

	notify := `{"event":"task_done","task_id":555,"kind":"extract","title":"x.zip","target_cid":"200"}`
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/link/notify", bytes.NewBufferString(notify))
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without adopted secret, got %d", resp2.StatusCode)
	}

	req3, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/link/notify", bytes.NewBufferString(notify))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("X-Link-Secret", "first-pair-code")
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with adopted secret, got %d", resp3.StatusCode)
	}

	// Adoption must be persisted (enabled + loom_url).
	resp4, err := http.Get(ts.URL + "/api/v1/link")
	if err != nil {
		t.Fatal(err)
	}
	defer resp4.Body.Close()
	var linkState struct {
		Enabled bool   `json:"enabled"`
		LoomURL string `json:"loom_url"`
	}
	if err := json.NewDecoder(resp4.Body).Decode(&linkState); err != nil {
		t.Fatal(err)
	}
	if !linkState.Enabled || linkState.LoomURL != "http://loom.example:5656" {
		t.Fatalf("adoption not persisted: %+v", linkState)
	}

	// A second handshake with a different secret must be rejected.
	body2, _ := json.Marshal(map[string]any{"loom_url": "http://evil.example:5656", "secret": "other-secret-1"})
	req5, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/link/handshake", bytes.NewReader(body2))
	req5.Header.Set("Content-Type", "application/json")
	req5.Header.Set("X-Link-Secret", "other-secret-1")
	resp5, err := http.DefaultClient.Do(req5)
	if err != nil {
		t.Fatal(err)
	}
	resp5.Body.Close()
	if resp5.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for second differing secret, got %d", resp5.StatusCode)
	}
}
