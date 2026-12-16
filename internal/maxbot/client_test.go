package maxbot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeliver_OK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Fatalf("auth=%q", r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data": map[string]any{
				"delivered": true, "patient_id": 11, "patient_ids": []int64{11, 22}, "user_id": 42,
			},
		})
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	res, err := c.Deliver(context.Background(), "79990000000", "123456", 300, []int64{11, 22})
	if err != nil || res.PatientID != 11 || res.UserID != 42 || len(res.PatientIDs) != 2 || res.PatientIDs[1] != 22 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestDeliver_OKRequiresDelivered(t *testing.T) {
	for _, body := range []string{
		`{"success":true,"data":{"delivered":false,"patient_id":11,"user_id":42}}`,
		`{"success":false,"data":{"delivered":true,"patient_id":11,"user_id":42}}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		c := &Client{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
		_, err := c.Deliver(context.Background(), "79990000000", "123456", 300, []int64{11})
		srv.Close()
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("body %s err=%v", body, err)
		}
	}
}

func TestDeliver_NotLinked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success":       false,
			"error":         "MAX_NOT_LINKED",
			"error_details": map[string]string{"code": "MAX_NOT_LINKED", "message": "no"},
		})
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	if _, err := c.Deliver(context.Background(), "7999", "1", 60, []int64{1}); err != ErrNotLinked {
		t.Fatalf("err=%v", err)
	}
}

func TestDeliver_Unknown404IsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	_, err := c.Deliver(context.Background(), "7999", "1", 60, []int64{1})
	if err == nil || !errorsIsUnavailable(err) {
		t.Fatalf("err=%v", err)
	}
}

func TestDeliver_EmptyConfig(t *testing.T) {
	c := &Client{}
	if _, err := c.Deliver(context.Background(), "7999", "1", 60, []int64{1}); err != ErrUnavailable {
		t.Fatalf("err=%v", err)
	}
}

func errorsIsUnavailable(err error) bool {
	return errors.Is(err, ErrUnavailable)
}
