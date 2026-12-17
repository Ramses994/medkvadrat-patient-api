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
	UserID            int64   `json:"user_id"`
	AllowedPatientIDs []int64 `json:"allowed_patient_ids"`
}

type bindingsBody struct {
	Phone             string  `json:"phone"`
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

// DeliverResult is who received the OTP in MAX for one recipient.
// PatientIDs lists that recipient's confirmed bindings only (chooser when len>1).
// PatientID remains the primary binding for backward compatibility.
type DeliverResult struct {
	PatientID  int64
	PatientIDs []int64
	UserID     int64
}

// OTPBinding is one MAX user and the allowlisted cards confirmed for that user.
type OTPBinding struct {
	UserID     int64
	PatientIDs []int64
}

// ListBindings returns verified MAX recipients for phone ∩ allowed, grouped by user_id.
func (c *Client) ListBindings(ctx context.Context, phone string, allowedPatientIDs []int64) ([]OTPBinding, error) {
	if c == nil || strings.TrimSpace(c.BaseURL) == "" || strings.TrimSpace(c.Token) == "" {
		return nil, ErrUnavailable
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = maxHTTP
	}
	body, err := json.Marshal(bindingsBody{Phone: phone, AllowedPatientIDs: allowedPatientIDs})
	if err != nil {
		return nil, fmt.Errorf("marshal: %w", err)
	}
	url := strings.TrimRight(c.BaseURL, "/") + "/internal/otp/bindings"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return nil, ErrUnavailable
	}
	switch resp.StatusCode {
	case http.StatusOK:
		var env struct {
			Success bool `json:"success"`
			Data    *struct {
				Bindings []struct {
					UserID     int64   `json:"user_id"`
					PatientIDs []int64 `json:"patient_ids"`
				} `json:"bindings"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil || !env.Success || env.Data == nil || len(env.Data.Bindings) == 0 {
			return nil, ErrUnavailable
		}
		out := make([]OTPBinding, 0, len(env.Data.Bindings))
		for _, b := range env.Data.Bindings {
			ids := normalizeDeliverPatientIDs(0, b.PatientIDs)
			if b.UserID <= 0 || len(ids) == 0 {
				continue
			}
			out = append(out, OTPBinding{UserID: b.UserID, PatientIDs: ids})
		}
		if len(out) == 0 {
			return nil, ErrNotLinked
		}
		return out, nil
	case http.StatusNotFound:
		if isMaxNotLinkedBody(raw) {
			return nil, ErrNotLinked
		}
		return nil, fmt.Errorf("%w: status=404", ErrUnavailable)
	default:
		return nil, fmt.Errorf("%w: status=%d", ErrUnavailable, resp.StatusCode)
	}
}

// Deliver sends the OTP to one confirmed MAX user among allowed patients.
// userID is mandatory and must match a verified binding for phone ∩ allowedPatientIDs.
func (c *Client) Deliver(ctx context.Context, phone, code string, ttlSeconds int, userID int64, allowedPatientIDs []int64) (DeliverResult, error) {
	if c == nil || strings.TrimSpace(c.BaseURL) == "" || strings.TrimSpace(c.Token) == "" {
		return DeliverResult{}, ErrUnavailable
	}
	if userID <= 0 {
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
		UserID:            userID,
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
		if env.Data.UserID != userID {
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
