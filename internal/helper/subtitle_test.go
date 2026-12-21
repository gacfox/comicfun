package helper

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestIsTextSubtitleCodec(t *testing.T) {
	for _, codec := range []string{"mov_text", "subrip", "ass", "webvtt"} {
		if !isTextSubtitleCodec(codec) {
			t.Errorf("%s should be supported", codec)
		}
	}
	for _, codec := range []string{"hdmv_pgs_subtitle", "dvd_subtitle", "dvb_subtitle", "h264"} {
		if isTextSubtitleCodec(codec) {
			t.Errorf("%s should not be treated as a text subtitle", codec)
		}
	}
}

func TestReadSubtitleManifest(t *testing.T) {
	cacheDir := t.TempDir()
	manifestPath := filepath.Join(cacheDir, subtitleManifestFilename)
	if err := os.WriteFile(manifestPath, []byte(`{"tracks":[]}`), 0644); err != nil {
		t.Fatal(err)
	}
	if tracks, ok := readSubtitleManifest(cacheDir); !ok || len(tracks) != 0 {
		t.Fatal("an empty subtitle manifest should be valid")
	}

	manifest := `{"tracks":[{"id":"2","language":"und","label":"Subtitle 1","url":"/uploads/video.mp4.subtitles/track-2.vtt","isDefault":true}]}`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok := readSubtitleManifest(cacheDir); ok {
		t.Fatal("a manifest with a missing VTT file should be regenerated")
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "track-2.vtt"), []byte("WEBVTT\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if tracks, ok := readSubtitleManifest(cacheDir); !ok || len(tracks) != 1 {
		t.Fatal("a complete subtitle manifest should be loaded from cache")
	}
}

func TestExtractSubtitlesFromVideo(t *testing.T) {
	videoPath := os.Getenv("COMICFUN_TEST_VIDEO")
	if videoPath == "" {
		t.Skip("set COMICFUN_TEST_VIDEO to run the FFmpeg integration test")
	}
	t.Cleanup(func() { _ = os.RemoveAll(videoPath + ".subtitles") })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	tracks, err := ExtractSubtitles(ctx, videoPath, "/uploads/test-video.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) == 0 {
		t.Fatal("expected at least one text subtitle track")
	}
	if !tracks[0].IsDefault {
		t.Fatal("the first subtitle track should be the default")
	}

	filename := filepath.Base(tracks[0].URL)
	content, err := os.ReadFile(filepath.Join(videoPath+".subtitles", filename))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(content), "WEBVTT") {
		t.Fatal("extracted subtitle is not WebVTT")
	}

	cachedTracks, err := ExtractSubtitles(ctx, videoPath, "/uploads/test-video.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tracks, cachedTracks) {
		t.Fatal("cached subtitle tracks differ from the initial result")
	}
}
