package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
)

const MaxImageBytes = 10 * 1024 * 1024 // 10 MB per S-EXT-06

// Client calls the optional RapidOCR sidecar container.
// Per S-EXT-06, OCR results ONLY populate ocr_summary facts and NEVER directly trigger destructive actions.
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
}

// NewClient creates an OCR client. When baseURL is empty, calls gracefully degrade.
func NewClient(baseURL string) *Client {
	return &Client{
		BaseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		HTTPClient: &http.Client{Timeout: 25 * time.Second},
	}
}

func (c *Client) Enabled() bool {
	return c != nil && c.BaseURL != ""
}

// Health checks GET /health on the OCR sidecar.
func (c *Client) Health(ctx context.Context) (bool, error) {
	if !c.Enabled() {
		return false, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/health", nil)
	if err != nil {
		return false, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK, nil
}

// Recognize sends image bytes (<= 10 MB) to POST /ocr and returns extracted text summary.
func (c *Client) Recognize(ctx context.Context, filename string, imgBytes []byte) (string, error) {
	if !c.Enabled() {
		return "", nil
	}
	if len(imgBytes) == 0 {
		return "", nil
	}
	if len(imgBytes) > MaxImageBytes {
		return "", errors.New("OCR_IMAGE_EXCEEDS_10MB")
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(imgBytes); err != nil {
		return "", err
	}
	_ = mw.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/ocr", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("OCR_HTTP_%d", resp.StatusCode)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	var parsed struct {
		Text  string   `json:"text"`
		Lines []string `json:"lines"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	if strings.TrimSpace(parsed.Text) != "" {
		return strings.TrimSpace(parsed.Text), nil
	}
	return strings.TrimSpace(strings.Join(parsed.Lines, " ")), nil
}
