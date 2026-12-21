package helper

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"comicfun/internal/config"
)

const subtitleManifestFilename = "manifest.json"

type SubtitleTrack struct {
	ID        string `json:"id"`
	Language  string `json:"language"`
	Label     string `json:"label"`
	URL       string `json:"url"`
	IsDefault bool   `json:"isDefault"`
}

type subtitleManifest struct {
	Tracks []SubtitleTrack `json:"tracks"`
}

type subtitleProbe struct {
	Streams []struct {
		Index       int    `json:"index"`
		CodecName   string `json:"codec_name"`
		Disposition struct {
			Default int `json:"default"`
		} `json:"disposition"`
		Tags struct {
			Language string `json:"language"`
			Title    string `json:"title"`
		} `json:"tags"`
	} `json:"streams"`
}

var subtitleExtractionLocks sync.Map

func CheckFFmpeg(ctx context.Context) error {
	for _, command := range []string{"ffmpeg", "ffprobe"} {
		path, err := exec.LookPath(command)
		if err != nil {
			return fmt.Errorf("%s is not available", command)
		}
		if output, err := exec.CommandContext(ctx, path, "-version").CombinedOutput(); err != nil {
			return fmt.Errorf("%s is not executable: %s", command, strings.TrimSpace(string(output)))
		}
	}
	return nil
}

func VideoPathFromURL(videoURL string) (string, error) {
	if !strings.HasPrefix(videoURL, "/uploads/") {
		return "", fmt.Errorf("invalid video URL")
	}

	uploadRoot, err := filepath.Abs(config.Get().UploadPath())
	if err != nil {
		return "", err
	}
	videoPath, err := filepath.Abs(filepath.Join(uploadRoot, filepath.FromSlash(strings.TrimPrefix(videoURL, "/uploads/"))))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(uploadRoot, videoPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
		return "", fmt.Errorf("invalid video path")
	}
	return videoPath, nil
}

func ExtractSubtitles(ctx context.Context, videoPath string, videoURL string) ([]SubtitleTrack, error) {
	lock, _ := subtitleExtractionLocks.LoadOrStore(videoPath, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	defer mutex.Unlock()

	cacheDir := videoPath + ".subtitles"
	if tracks, ok := readSubtitleManifest(cacheDir); ok {
		return tracks, nil
	}

	if err := CheckFFmpeg(ctx); err != nil {
		return nil, err
	}

	probePath, err := exec.LookPath("ffprobe")
	if err != nil {
		return nil, err
	}
	output, err := exec.CommandContext(
		ctx,
		probePath,
		"-v", "error",
		"-select_streams", "s",
		"-show_entries", "stream=index,codec_name:stream_tags=language,title:stream_disposition=default",
		"-of", "json",
		videoPath,
	).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to inspect subtitles: %s", strings.TrimSpace(string(output)))
	}

	var probe subtitleProbe
	if err := json.Unmarshal(output, &probe); err != nil {
		return nil, fmt.Errorf("failed to parse subtitle metadata: %w", err)
	}

	tempDir, err := os.MkdirTemp(filepath.Dir(videoPath), ".subtitles-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tempDir)

	tracks := make([]SubtitleTrack, 0)
	defaultFound := false
	for _, stream := range probe.Streams {
		if !isTextSubtitleCodec(stream.CodecName) {
			continue
		}

		filename := "track-" + strconv.Itoa(stream.Index) + ".vtt"
		if err := extractSubtitleTrack(ctx, videoPath, stream.Index, filepath.Join(tempDir, filename)); err != nil {
			return nil, err
		}

		language := strings.TrimSpace(stream.Tags.Language)
		if language == "" {
			language = "und"
		}
		label := strings.TrimSpace(stream.Tags.Title)
		if label == "" && language != "und" {
			label = language
		}
		if label == "" {
			label = fmt.Sprintf("Subtitle %d", len(tracks)+1)
		}
		isDefault := stream.Disposition.Default == 1 && !defaultFound
		if isDefault {
			defaultFound = true
		}
		tracks = append(tracks, SubtitleTrack{
			ID:        strconv.Itoa(stream.Index),
			Language:  language,
			Label:     label,
			URL:       videoURL + ".subtitles/" + filename,
			IsDefault: isDefault,
		})
	}
	if len(tracks) > 0 && !defaultFound {
		tracks[0].IsDefault = true
	}

	manifestData, err := json.Marshal(subtitleManifest{Tracks: tracks})
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(tempDir, subtitleManifestFilename), manifestData, 0644); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(cacheDir); err != nil {
		return nil, err
	}
	if err := os.Rename(tempDir, cacheDir); err != nil {
		return nil, err
	}
	return tracks, nil
}

func DeleteSubtitleCache(videoURL string) {
	videoPath, err := VideoPathFromURL(videoURL)
	if err != nil {
		return
	}
	_ = os.RemoveAll(videoPath + ".subtitles")
}

func extractSubtitleTrack(ctx context.Context, videoPath string, streamIndex int, destination string) error {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return err
	}
	output, err := exec.CommandContext(
		ctx,
		ffmpegPath,
		"-v", "error",
		"-y",
		"-i", videoPath,
		"-map", "0:"+strconv.Itoa(streamIndex),
		"-c:s", "webvtt",
		destination,
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to extract subtitle stream %d: %s", streamIndex, strings.TrimSpace(string(output)))
	}
	return nil
}

func readSubtitleManifest(cacheDir string) ([]SubtitleTrack, bool) {
	data, err := os.ReadFile(filepath.Join(cacheDir, subtitleManifestFilename))
	if err != nil {
		return nil, false
	}
	var manifest subtitleManifest
	if err := json.Unmarshal(data, &manifest); err != nil || manifest.Tracks == nil {
		return nil, false
	}
	for _, track := range manifest.Tracks {
		filename := filepath.Base(track.URL)
		if filename == "." || filename == "" {
			return nil, false
		}
		if info, err := os.Stat(filepath.Join(cacheDir, filename)); err != nil || info.IsDir() {
			return nil, false
		}
	}
	return manifest.Tracks, true
}

func isTextSubtitleCodec(codec string) bool {
	switch strings.ToLower(codec) {
	case "mov_text", "subrip", "srt", "ass", "ssa", "webvtt", "text", "realtext", "sami":
		return true
	default:
		return false
	}
}

func FFmpegCheckContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}
