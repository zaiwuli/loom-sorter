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
}
