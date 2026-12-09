//go:build linux

package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestStudyPDF_FileModeFIFODoesNotHang(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "trap.pdf")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow("trap.pdf", int64(12), int64(0), int64(1)),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: dir}}

	done := make(chan error, 1)
	go func() {
		_, err := r.StudyPDF(context.Background(), 7, 4)
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, ErrStudyNotFound) {
			t.Fatalf("FIFO must be rejected as not found without hanging, err=%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("opening a FIFO under the study root blocked")
	}
}

func TestStudyPDF_FileModePermissionIsUnavailable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root bypasses permission bits")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "report.pdf")
	if err := os.WriteFile(path, []byte("%PDF-1.4\nok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow("report.pdf", int64(12), int64(0), int64(1)),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: dir}}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyUnavailable) {
		t.Fatalf("permission must be 503 class, err=%v", err)
	}
}

func TestStudyPDF_FileModeMissingIsNotFound(t *testing.T) {
	dir := t.TempDir()
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow("missing.pdf", int64(12), int64(0), int64(1)),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: dir}}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyNotFound) {
		t.Fatalf("missing file must stay 404, err=%v", err)
	}
}
