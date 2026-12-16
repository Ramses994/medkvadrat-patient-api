package maxbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// maxHTTP reuses connections. A new client per code would open a fresh socket every time.
var maxHTTP = &http.Client{
	Timeout: 5 * time.Second,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   3 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        8,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 3 * time.Second,
	},
}

var (
	ErrNotLinked   = errors.New("max not linked")
	ErrUnavailable = errors.New("max unavailable")
)

// Client delivers OTP codes through the max-bot internal HTTP API.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

type deliverBody struct {
	Phone             string  `json:"phone"`
	Code              string  `json:"code"`
	TTLSeconds        int     `json:"ttl_seconds"`
	AllowedPatientIDs []int64 `json:"allowed_patient_ids"`
}

type errorEnvelope struct {
	Error        string `json:"error"`
	ErrorDetails *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error_details"`
}

type okEnvelope struct {
	Success bool `json:"success"`
	Data    *struct {
		Delivered  bool    `json:"delivered"`
		PatientID  int64   `json:"patient_id"`
		PatientIDs []int64 `json:"patient_ids"`
		UserID     int64   `json:"user_id"`
	} `json:"data"`
}

// DeliverResult is who received the OTP in MAX.
// PatientIDs lists every confirmed binding in the allowlist (chooser when len>1).
// PatientID remains the primary (newest) binding for backward compatibility.
type DeliverResult struct {
	PatientID  int64
	PatientIDs []int64
	UserID     int64
}

// Deliver sends the OTP to a confirmed MAX binding for phone among allowed patients.
func (c *Client) Deliver(ctx context.Context, phone, code string, ttlSeconds int, allowedPatientIDs []int64) (DeliverResult, error) {
	if c == nil || strings.TrimSpace(c.BaseURL) == "" || strings.TrimSpace(c.Token) == "" {
		return DeliverResult{}, ErrUnavailable
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = maxHTTP
	}
	body, err := json.Marshal(deliverBody{
		Phone:             phone,
		Code:              code,
		TTLSeconds:        ttlSeconds,
		AllowedPatientIDs: allowedPatientIDs,
	})
	if err != nil {
		return DeliverResult{}, fmt.Errorf("marshal: %w", err)
	}
	url := strings.TrimRight(c.BaseURL, "/") + "/internal/otp/deliver"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return DeliverResult{}, ErrUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)

	resp, err := httpClient.Do(req)
	if err != nil {
		return DeliverResult{}, ErrUnavailable
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return DeliverResult{}, ErrUnavailable
	}

	switch resp.StatusCode {
	case http.StatusOK:
		var env okEnvelope
		if err := json.Unmarshal(raw, &env); err != nil || !env.Success || env.Data == nil || !env.Data.Delivered || env.Data.PatientID <= 0 {
			return DeliverResult{}, ErrUnavailable
		}
		ids := normalizeDeliverPatientIDs(env.Data.PatientID, env.Data.PatientIDs)
		return DeliverResult{PatientID: env.Data.PatientID, PatientIDs: ids, UserID: env.Data.UserID}, nil
	case http.StatusNotFound:
		if isMaxNotLinkedBody(raw) {
			return DeliverResult{}, ErrNotLinked
		}
		return DeliverResult{}, fmt.Errorf("%w: status=404", ErrUnavailable)
	default:
		return DeliverResult{}, fmt.Errorf("%w: status=%d", ErrUnavailable, resp.StatusCode)
	}
}

func normalizeDeliverPatientIDs(primary int64, ids []int64) []int64 {
	out := make([]int64, 0, 1+len(ids))
	seen := map[int64]struct{}{}
	add := func(id int64) {
		if id <= 0 {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	add(primary)
	for _, id := range ids {
		add(id)
	}
	return out
}

func isMaxNotLinkedBody(raw []byte) bool {
	var env errorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return false
	}
	if env.ErrorDetails != nil && env.ErrorDetails.Code == "MAX_NOT_LINKED" {
		return true
	}
	return env.Error == "MAX_NOT_LINKED"
}
