package maxbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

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
	Phone      string `json:"phone"`
	Code       string `json:"code"`
	TTLSeconds int    `json:"ttl_seconds"`
}

type errorEnvelope struct {
	ErrorDetails *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error_details"`
}

// Deliver sends the OTP to a confirmed MAX binding for phone.
// Returns ErrNotLinked, ErrUnavailable, or a wrapped error.
func (c *Client) Deliver(ctx context.Context, phone, code string, ttlSeconds int) error {
	if c == nil || strings.TrimSpace(c.BaseURL) == "" || strings.TrimSpace(c.Token) == "" {
		return ErrUnavailable
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 8 * time.Second}
	}
	body, err := json.Marshal(deliverBody{Phone: phone, Code: code, TTLSeconds: ttlSeconds})
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	url := strings.TrimRight(c.BaseURL, "/") + "/internal/otp/deliver"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		var env errorEnvelope
		_ = json.Unmarshal(raw, &env)
		if env.ErrorDetails != nil && env.ErrorDetails.Code == "MAX_NOT_LINKED" {
			return ErrNotLinked
		}
		return ErrNotLinked
	default:
		return fmt.Errorf("%w: status=%d", ErrUnavailable, resp.StatusCode)
	}
}
