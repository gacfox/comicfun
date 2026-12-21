package handler

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"comicfun/internal/database"
	"comicfun/internal/model"
)

func setupSubtitleTestDB(t *testing.T) {
	t.Helper()
	oldDB := database.DB
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "subtitle-test.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conf{}); err != nil {
		t.Fatal(err)
	}
	database.DB = db
	t.Cleanup(func() {
		database.DB = oldDB
		sqlDB, err := db.DB()
		if err == nil {
			_ = sqlDB.Close()
		}
	})
}

func TestAnimationSubtitlesSettingsDefaultsOffAndPersists(t *testing.T) {
	setupSubtitleTestDB(t)

	if animationSubtitlesEnabled() {
		t.Fatal("subtitles should be disabled when the setting is absent")
	}
	if err := setAnimationSubtitlesEnabled(true); err != nil {
		t.Fatal(err)
	}
	if !animationSubtitlesEnabled() {
		t.Fatal("subtitles should be enabled after saving")
	}
	if err := setAnimationSubtitlesEnabled(false); err != nil {
		t.Fatal(err)
	}
	if animationSubtitlesEnabled() {
		t.Fatal("subtitles should be disabled after saving")
	}
}

func TestUpdateSubtitleSettingsRequiresFFmpeg(t *testing.T) {
	setupSubtitleTestDB(t)
	t.Setenv("PATH", t.TempDir())
	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(
		http.MethodPut,
		"/api/settings/subtitles",
		bytes.NewBufferString(`{"enabled":true}`),
	)
	ctx.Request.Header.Set("Content-Type", "application/json")
	UpdateSubtitleSettings(ctx)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
	if animationSubtitlesEnabled() {
		t.Fatal("subtitles must remain disabled when FFmpeg is unavailable")
	}
}

func TestSubtitleSettingsCanBeDisabledWithoutFFmpeg(t *testing.T) {
	setupSubtitleTestDB(t)
	if err := setAnimationSubtitlesEnabled(true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(
		http.MethodPut,
		"/api/settings/subtitles",
		bytes.NewBufferString(`{"enabled":false}`),
	)
	ctx.Request.Header.Set("Content-Type", "application/json")
	UpdateSubtitleSettings(ctx)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if animationSubtitlesEnabled() {
		t.Fatal("subtitles should be disabled even when FFmpeg is unavailable")
	}
}
