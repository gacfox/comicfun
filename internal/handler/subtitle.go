package handler

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"comicfun/internal/database"
	"comicfun/internal/helper"
	"comicfun/internal/model"
)

const ConfKeyAnimationSubtitlesEnabled = "animation_subtitles_enabled"

type SubtitleSettingsResponse struct {
	Enabled   bool `json:"enabled"`
	Available bool `json:"available"`
}

type UpdateSubtitleSettingsRequest struct {
	Enabled *bool `json:"enabled" binding:"required"`
}

type AnimationSubtitlesResponse struct {
	Enabled   bool                   `json:"enabled"`
	Available bool                   `json:"available"`
	Items     []helper.SubtitleTrack `json:"items"`
}

func GetSubtitleSettings(c *gin.Context) {
	checkCtx, cancel := helper.FFmpegCheckContext()
	defer cancel()
	available := helper.CheckFFmpeg(checkCtx) == nil
	Success(c, SubtitleSettingsResponse{
		Enabled:   animationSubtitlesEnabled(),
		Available: available,
	})
}

func UpdateSubtitleSettings(c *gin.Context) {
	var req UpdateSubtitleSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, "invalid request body")
		return
	}

	available := false
	if *req.Enabled {
		checkCtx, cancel := helper.FFmpegCheckContext()
		err := helper.CheckFFmpeg(checkCtx)
		cancel()
		if err != nil {
			BadRequest(c, "ffmpeg and ffprobe are required to enable subtitles")
			return
		}
		available = true
	} else {
		checkCtx, cancel := helper.FFmpegCheckContext()
		available = helper.CheckFFmpeg(checkCtx) == nil
		cancel()
	}

	if err := setAnimationSubtitlesEnabled(*req.Enabled); err != nil {
		InternalError(c, "failed to save subtitle settings")
		return
	}
	Success(c, SubtitleSettingsResponse{Enabled: *req.Enabled, Available: available})
}

func GetAnimationChapterSubtitles(c *gin.Context) {
	chapterID := parseUint(c.Param("chapterId"))
	if chapterID == 0 {
		BadRequest(c, "chapter id is required")
		return
	}

	var chapter model.AnimationChapter
	if err := database.DB.First(&chapter, chapterID).Error; err != nil {
		NotFound(c, "chapter not found")
		return
	}
	var volume model.AnimationVolume
	if err := database.DB.First(&volume, chapter.AnimationVolumeID).Error; err != nil {
		NotFound(c, "animation not found")
		return
	}
	var artifact model.Artifact
	if err := database.DB.First(&artifact, volume.ArtifactID).Error; err != nil {
		NotFound(c, "animation not found")
		return
	}

	userID, _ := c.Get("user_id")
	isAdmin, _ := c.Get("is_admin")
	if isAdmin.(int) != 1 {
		hasAccess := false
		if artifact.AccessLevel >= 1 {
			hasAccess = true
		} else {
			var aclCount int64
			database.DB.Model(&model.UserArtifactACL{}).
				Where("artifact_id = ? AND user_id = ?", artifact.ID, userID.(uint)).
				Count(&aclCount)
			hasAccess = aclCount > 0
		}
		if !hasAccess {
			Forbidden(c, "access denied")
			return
		}
	}

	if !animationSubtitlesEnabled() {
		Success(c, AnimationSubtitlesResponse{Items: []helper.SubtitleTrack{}})
		return
	}

	checkCtx, cancelCheck := helper.FFmpegCheckContext()
	available := helper.CheckFFmpeg(checkCtx) == nil
	cancelCheck()
	if !available {
		Success(c, AnimationSubtitlesResponse{
			Enabled: true,
			Items:   []helper.SubtitleTrack{},
		})
		return
	}

	if chapter.VideoURL == "" {
		BadRequest(c, "no video for this chapter")
		return
	}
	videoPath, err := helper.VideoPathFromURL(chapter.VideoURL)
	if err != nil {
		BadRequest(c, "invalid video URL")
		return
	}
	if info, err := os.Stat(videoPath); err != nil || info.IsDir() {
		NotFound(c, "video file not found")
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
	defer cancel()
	tracks, err := helper.ExtractSubtitles(ctx, videoPath, chapter.VideoURL)
	if err != nil {
		log.Printf("failed to extract subtitles for chapter %d: %v", chapter.ID, err)
		InternalError(c, "failed to extract subtitles")
		return
	}
	Success(c, AnimationSubtitlesResponse{
		Enabled:   true,
		Available: true,
		Items:     tracks,
	})
}

func animationSubtitlesEnabled() bool {
	var conf model.Conf
	if err := database.DB.Where("conf_key = ?", ConfKeyAnimationSubtitlesEnabled).First(&conf).Error; err != nil {
		return false
	}
	return conf.ConfValue == "1"
}

func setAnimationSubtitlesEnabled(enabled bool) error {
	value := "0"
	if enabled {
		value = "1"
	}

	var conf model.Conf
	err := database.DB.Where("conf_key = ?", ConfKeyAnimationSubtitlesEnabled).First(&conf).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return database.DB.Create(&model.Conf{
			ConfKey:   ConfKeyAnimationSubtitlesEnabled,
			ConfValue: value,
		}).Error
	}
	if err != nil {
		return err
	}
	return database.DB.Model(&conf).Update("conf_value", value).Error
}
