package cloud

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// MissionHeartbeat updates a live session's Mission Control progress in GrayCode Cloud.
type MissionHeartbeat struct {
	SessionID           string `json:"-"`
	ProjectID           string `json:"projectId"`
	MissionTitle        string `json:"missionTitle,omitempty"`
	CurrentPhase        string `json:"currentPhase,omitempty"`
	ProgressPercent     *int   `json:"progressPercent,omitempty"`
	WaitingForAttention *bool  `json:"waitingForAttention,omitempty"`
	OccurredAt          string `json:"occurredAt,omitempty"`
}

// AttentionUpsert pushes a superagent or session attention item to GrayCode Cloud.
type AttentionUpsert struct {
	ItemID     string                 `json:"itemId"`
	ProjectID  string                 `json:"projectId"`
	SessionID  string                 `json:"sessionId"`
	Kind       string                 `json:"kind"`
	Severity   string                 `json:"severity,omitempty"`
	Title      string                 `json:"title"`
	Summary    string                 `json:"summary"`
	Question   string                 `json:"question,omitempty"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
	OccurredAt string                 `json:"occurredAt,omitempty"`
}

// CloudAttentionItem represents an attention item (and any operator resolution)
// returned by GET /v1/sessions/{sessionId}/attention.
type CloudAttentionItem struct {
	ID               string `json:"id"`
	ProjectID        string `json:"projectId"`
	SessionID        string `json:"sessionId"`
	Kind             string `json:"kind"`
	Severity         string `json:"severity"`
	Title            string `json:"title"`
	Summary          string `json:"summary"`
	Question         string `json:"question,omitempty"`
	Status           string `json:"status"`
	ResolutionAction string `json:"resolutionAction,omitempty"`
	ResolutionNote   string `json:"resolutionNote,omitempty"`
	ResolvedBy       string `json:"resolvedBy,omitempty"`
}

// MockupSnapshotUpload uploads a read-only interactive HTML mockup snapshot to
// GrayCode Cloud (`POST /v1/mockup-snapshots`).
type MockupSnapshotUpload struct {
	SnapshotID        string                 `json:"snapshotId"`
	ProjectID         string                 `json:"projectId"`
	SessionID         string                 `json:"sessionId,omitempty"`
	SpecSlug          string                 `json:"specSlug"`
	Name              string                 `json:"name"`
	Variant           string                 `json:"variant,omitempty"`
	HTMLContent       string                 `json:"htmlContent"`
	PreviewPNGDataURI string                 `json:"previewPngDataUri,omitempty"`
	VerifyReport      map[string]interface{} `json:"verifyReport,omitempty"`
}

// PublishedMockupSnapshot describes the published review link returned by Cloud.
type PublishedMockupSnapshot struct {
	ID         string `json:"id"`
	ProjectID  string `json:"projectId"`
	SpecSlug   string `json:"specSlug"`
	Name       string `json:"name"`
	HTMLSHA256 string `json:"htmlSha256"`
	Status     string `json:"status"`
	ReviewPath string `json:"reviewPath"`
}

func (c *Client) newGetRequest(ctx context.Context, path string, authenticated bool) (*http.Request, error) {
	if err := c.checkEndpoint(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+path, nil)
	if err != nil {
		return nil, err
	}
	if authenticated {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

// SendMissionHeartbeat pushes session mission progress to POST /v1/sessions/{id}/heartbeat.
func (c *Client) SendMissionHeartbeat(ctx context.Context, hb MissionHeartbeat) error {
	if !c.Enabled() {
		return ErrNotConnected
	}
	if strings.TrimSpace(hb.SessionID) == "" {
		return fmt.Errorf("mission heartbeat requires session id")
	}
	if hb.OccurredAt == "" {
		hb.OccurredAt = time.Now().UTC().Format(time.RFC3339)
	}
	body, err := json.Marshal(hb)
	if err != nil {
		return fmt.Errorf("marshal mission heartbeat: %w", err)
	}
	req, err := c.newJSONRequest(ctx, "/v1/sessions/"+url.PathEscape(hb.SessionID)+"/heartbeat", body, true)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("send mission heartbeat: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return readAPIError("mission heartbeat", resp)
	}
	return nil
}

// UpsertAttentionItem syncs a pending operator attention item to POST /v1/attention.
func (c *Client) UpsertAttentionItem(ctx context.Context, item AttentionUpsert) error {
	if !c.Enabled() {
		return ErrNotConnected
	}
	if item.Severity == "" {
		item.Severity = "warning"
	}
	if item.OccurredAt == "" {
		item.OccurredAt = time.Now().UTC().Format(time.RFC3339)
	}
	body, err := json.Marshal(item)
	if err != nil {
		return fmt.Errorf("marshal attention item: %w", err)
	}
	req, err := c.newJSONRequest(ctx, "/v1/attention", body, true)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("sync attention item: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return readAPIError("attention sync", resp)
	}
	return nil
}

// PollSessionAttention fetches operator resolutions for sessionID from GrayCode Cloud.
func (c *Client) PollSessionAttention(ctx context.Context, sessionID string) ([]CloudAttentionItem, error) {
	if !c.Enabled() {
		return nil, ErrNotConnected
	}
	if strings.TrimSpace(sessionID) == "" {
		return nil, fmt.Errorf("session id is required")
	}
	req, err := c.newGetRequest(ctx, "/v1/sessions/"+url.PathEscape(sessionID)+"/attention", true)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("poll session attention: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readAPIError("poll session attention", resp)
	}
	var payload struct {
		Items []CloudAttentionItem `json:"items"`
	}
	if err := decodeResponse("poll session attention", resp, &payload); err != nil {
		return nil, err
	}
	return payload.Items, nil
}

// PublishMockupSnapshot publishes a read-only interactive mockup review snapshot
// to POST /v1/mockup-snapshots and returns the review link path.
func (c *Client) PublishMockupSnapshot(ctx context.Context, upload MockupSnapshotUpload) (PublishedMockupSnapshot, error) {
	if !c.Enabled() {
		return PublishedMockupSnapshot{}, ErrNotConnected
	}
	body, err := json.Marshal(upload)
	if err != nil {
		return PublishedMockupSnapshot{}, fmt.Errorf("marshal mockup snapshot: %w", err)
	}
	req, err := c.newJSONRequest(ctx, "/v1/mockup-snapshots", body, true)
	if err != nil {
		return PublishedMockupSnapshot{}, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return PublishedMockupSnapshot{}, fmt.Errorf("publish mockup snapshot: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return PublishedMockupSnapshot{}, readAPIError("publish mockup snapshot", resp)
	}
	var payload struct {
		Snapshot PublishedMockupSnapshot `json:"snapshot"`
	}
	if err := decodeResponse("publish mockup snapshot", resp, &payload); err != nil {
		return PublishedMockupSnapshot{}, err
	}
	return payload.Snapshot, nil
}
