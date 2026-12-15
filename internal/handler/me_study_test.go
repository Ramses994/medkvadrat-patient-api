package handler

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
)

type studyErrSvc struct{ fakeMeSvc }

func (studyErrSvc) MeStudyPDF(ctx context.Context, patientID, studyID int64) ([]byte, error) {
	return nil, errors.New("dial tcp 10.1.1.9:1433 login failed for user sa password secret")
}

type studyUnavailableSvc struct{ fakeMeSvc }

func (studyUnavailableSvc) MeStudyPDF(ctx context.Context, patientID, studyID int64) ([]byte, error) {
	return nil, repo.ErrStudyUnavailable
}

func TestStudyFile_InlineNoStore(t *testing.T) {
	h := MeHandler{Svc: fakeMeSvc{}}
	r := httptest.NewRequest(http.MethodGet, "/api/me/studies/7/file?path=/etc/passwd", nil)
	r.SetPathValue("study_id", "7")
	r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
	w := httptest.NewRecorder()
	h.StudyFile(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Fatalf("content-type %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("cache %q", cc)
	}
	if xcto := w.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("xcto %q", xcto)
	}
	if w.Header().Get("X-Frame-Options") != "" {
		t.Fatal("XFO must be owned by web edge, not API")
	}
	// Auto-check: exactly one of each PDF security header owned by API (no duplicates).
	if n := len(w.Header().Values("Content-Type")); n != 1 {
		t.Fatalf("Content-Type count=%d", n)
	}
	if n := len(w.Header().Values("Cache-Control")); n != 1 {
		t.Fatalf("Cache-Control count=%d", n)
	}
	if n := len(w.Header().Values("Content-Disposition")); n != 1 {
		t.Fatalf("Content-Disposition count=%d", n)
	}
	if n := len(w.Header().Values("X-Content-Type-Options")); n != 1 {
		t.Fatalf("XCTO count=%d", n)
	}
	if n := len(w.Header().Values("X-Frame-Options")); n != 0 {
		t.Fatalf("XFO count=%d", n)
	}
	disp := strings.ToLower(w.Header().Get("Content-Disposition"))
	if strings.Contains(disp, "attachment") || strings.Contains(disp, "filename") {
		t.Fatalf("disposition %q", disp)
	}
	if !bytes.HasPrefix(w.Body.Bytes(), []byte("%PDF")) {
		t.Fatalf("body %q", w.Body.Bytes())
	}
	if strings.Contains(w.Body.String(), "/etc/passwd") {
		t.Fatal("client path leaked into body")
	}
}

func TestStudyFile_ForeignAndMissing(t *testing.T) {
	h := MeHandler{Svc: fakeMeSvc{}}
	r := httptest.NewRequest(http.MethodGet, "/api/me/studies/9/file", nil)
	r.SetPathValue("study_id", "9")
	r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
	w := httptest.NewRecorder()
	h.StudyFile(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("code=%d", w.Code)
	}
	if strings.Contains(w.Body.String(), "IMAGES") || strings.Contains(w.Body.String(), ".pdf") {
		t.Fatalf("body %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "Файл обследования недоступен.") {
		t.Fatalf("body %s", w.Body.String())
	}
	if strings.Contains(strings.ToLower(w.Header().Get("Content-Type")), "application/pdf") {
		t.Fatal("missing file must not be served as pdf")
	}
}

func TestStudyFile_DBErrorLogHasNoRaw(t *testing.T) {
	var buf bytes.Buffer
	h := MeHandler{Svc: studyErrSvc{}, Logger: slog.New(slog.NewTextHandler(&buf, nil))}
	r := httptest.NewRequest(http.MethodGet, "/api/me/studies/7/file", nil)
	r.SetPathValue("study_id", "7")
	r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
	w := httptest.NewRecorder()
	h.StudyFile(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("code=%d", w.Code)
	}
	logText := buf.String()
	for _, leak := range []string{"secret", "10.1.1.9", "password", "%v", "dial tcp"} {
		if strings.Contains(logText, leak) || strings.Contains(w.Body.String(), leak) {
			t.Fatalf("leak %q log=%s body=%s", leak, logText, w.Body.String())
		}
	}
	if !strings.Contains(logText, "study_read") || !strings.Contains(logText, "patient_id=1548055") {
		t.Fatalf("log %s", logText)
	}
}

func TestStudyFile_UnavailableWithoutDisk(t *testing.T) {
	var buf bytes.Buffer
	h := MeHandler{Svc: studyUnavailableSvc{}, Logger: slog.New(slog.NewTextHandler(&buf, nil))}
	r := httptest.NewRequest(http.MethodGet, "/api/me/studies/7/file", nil)
	r.SetPathValue("study_id", "7")
	r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
	w := httptest.NewRecorder()
	h.StudyFile(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "STUDY_UNAVAILABLE") {
		t.Fatalf("body %s", w.Body.String())
	}
	logText := buf.String()
	if strings.Contains(logText, "FileName") || strings.Contains(logText, "/data") || strings.Contains(w.Body.String(), "/data") {
		t.Fatalf("path leak log=%s body=%s", logText, w.Body.String())
	}
	if !strings.Contains(logText, "study_read") || !strings.Contains(logText, "study_id=7") {
		t.Fatalf("log %s", logText)
	}
}

func TestStudyFile_NotFoundVsUnavailable(t *testing.T) {
	t.Run("not_found", func(t *testing.T) {
		h := MeHandler{Svc: fakeMeSvc{}}
		r := httptest.NewRequest(http.MethodGet, "/api/me/studies/9/file", nil)
		r.SetPathValue("study_id", "9")
		r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
		w := httptest.NewRecorder()
		h.StudyFile(w, r)
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "STUDY_UNAVAILABLE") {
			t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
		}
	})
	t.Run("unavailable", func(t *testing.T) {
		var buf bytes.Buffer
		h := MeHandler{Svc: studyUnavailableSvc{}, Logger: slog.New(slog.NewTextHandler(&buf, nil))}
		r := httptest.NewRequest(http.MethodGet, "/api/me/studies/7/file", nil)
		r.SetPathValue("study_id", "7")
		r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
		w := httptest.NewRecorder()
		h.StudyFile(w, r)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "STUDY_UNAVAILABLE") {
			t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
		}
		if !strings.Contains(buf.String(), "study_read") {
			t.Fatalf("log %s", buf.String())
		}
		if strings.Contains(buf.String(), "%v") || strings.Contains(w.Body.String(), "permission") {
			t.Fatal("raw error leaked")
		}
	})
}
