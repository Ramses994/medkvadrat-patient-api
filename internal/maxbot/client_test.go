package maxbot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeliver_OK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Fatalf("auth=%q", r.Header.Get("Authorization"))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	if err := c.Deliver(context.Background(), "79990000000", "123456", 300); err != nil {
		t.Fatal(err)
	}
}

func TestDeliver_NotLinked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": false,
			"error_details": map[string]string{"code": "MAX_NOT_LINKED", "message": "no"},
		})
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	if err := c.Deliver(context.Background(), "7999", "1", 60); err != ErrNotLinked {
		t.Fatalf("err=%v", err)
	}
}

func TestDeliver_EmptyConfig(t *testing.T) {
	c := &Client{}
	if err := c.Deliver(context.Background(), "7999", "1", 60); err != ErrUnavailable {
		t.Fatalf("err=%v", err)
	}
}
