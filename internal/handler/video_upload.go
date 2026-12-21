package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"comicfun/internal/config"
	"comicfun/internal/database"
	"comicfun/internal/model"
)

const (
	minVideoChunkSize     = int64(512 * 1024)
	maxVideoChunkSize     = int64(8 * 1024 * 1024)
	maxVideoUploadChunks  = int64(1_000_000)
	videoUploadSessionTTL = 24 * time.Hour
	videoMetadataFilename = "metadata.json"
)

type InitVideoUploadRequest struct {
	FileName    string `json:"fileName" binding:"required"`
	FileSize    int64  `json:"fileSize" binding:"required"`
	ChunkSize   int64  `json:"chunkSize" binding:"required"`
	TotalChunks int    `json:"totalChunks" binding:"required"`
}

type InitVideoUploadResponse struct {
	UploadID string `json:"uploadId"`
}

type videoUploadMetadata struct {
	UploadID    string    `json:"uploadId"`
	UserID      uint      `json:"userId"`
	ArtifactID  uint      `json:"artifactId"`
	VolumeID    uint      `json:"volumeId"`
	ChapterID   uint      `json:"chapterId"`
	FileName    string    `json:"fileName"`
	Extension   string    `json:"extension"`
	FileSize    int64     `json:"fileSize"`
	ChunkSize   int64     `json:"chunkSize"`
	TotalChunks int       `json:"totalChunks"`
	CreatedAt   time.Time `json:"createdAt"`
}

var videoUploadLocks sync.Map

func InitVideoUpload(c *gin.Context) {
	var req InitVideoUploadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, "invalid request body")
		return
	}

	if err := validateVideoUploadRequest(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	artifactID, err := parseVideoUploadID(c.Param("artifactId"))
	if err != nil {
		BadRequest(c, "invalid animation id")
		return
	}
	volumeID, err := parseVideoUploadID(c.Param("volumeId"))
	if err != nil {
		BadRequest(c, "invalid volume id")
		return
	}
	chapterID, err := parseVideoUploadID(c.Param("chapterId"))
	if err != nil {
		BadRequest(c, "invalid chapter id")
		return
	}

	var artifact model.Artifact
	if err := database.DB.First(&artifact, artifactID).Error; err != nil || artifact.ContentType != model.ContentTypeAnimation {
		NotFound(c, "animation not found")
		return
	}

	var chapter model.AnimationChapter
	if err := database.DB.First(&chapter, chapterID).Error; err != nil {
		NotFound(c, "chapter not found")
		return
	}

	var volume model.AnimationVolume
	if err := database.DB.First(&volume, volumeID).Error; err != nil {
		NotFound(c, "volume not found")
		return
	}
	if chapter.AnimationVolumeID != volume.ID || volume.ArtifactID != artifact.ID {
		BadRequest(c, "chapter does not belong to this animation")
		return
	}

	userID, _ := c.Get("user_id")
	metadata := videoUploadMetadata{
		UploadID:    uuid.New().String(),
		UserID:      userID.(uint),
		ArtifactID:  artifact.ID,
		VolumeID:    volume.ID,
		ChapterID:   chapter.ID,
		FileName:    filepath.Base(req.FileName),
		Extension:   strings.ToLower(filepath.Ext(req.FileName)),
		FileSize:    req.FileSize,
		ChunkSize:   req.ChunkSize,
		TotalChunks: req.TotalChunks,
		CreatedAt:   time.Now(),
	}

	if err := os.MkdirAll(videoUploadRoot(), 0755); err != nil {
		InternalError(c, "failed to create upload directory")
		return
	}
	cleanupStaleVideoUploads()

	sessionDir := videoUploadSessionDir(metadata.UploadID)
	if err := os.MkdirAll(sessionDir, 0755); err != nil {
		InternalError(c, "failed to create upload session")
		return
	}
	if err := saveVideoUploadMetadata(sessionDir, &metadata); err != nil {
		os.RemoveAll(sessionDir)
		InternalError(c, "failed to initialize upload")
		return
	}

	Success(c, InitVideoUploadResponse{UploadID: metadata.UploadID})
}

func UploadVideoChunk(c *gin.Context) {
	uploadID := c.Param("uploadId")
	if !validVideoUploadID(uploadID) {
		BadRequest(c, "invalid upload id")
		return
	}

	unlock := lockVideoUpload(uploadID)
	defer unlock()

	metadata, sessionDir, ok := loadAuthorizedVideoUpload(c, uploadID)
	if !ok {
		return
	}

	chunkIndex, err := strconv.Atoi(c.Param("chunkIndex"))
	if err != nil || chunkIndex < 0 || chunkIndex >= metadata.TotalChunks {
		BadRequest(c, "invalid chunk index")
		return
	}

	expectedSize := videoChunkSize(metadata, chunkIndex)
	if c.Request.ContentLength >= 0 && c.Request.ContentLength != expectedSize {
		BadRequest(c, "invalid chunk size")
		return
	}

	chunkPath := videoChunkPath(sessionDir, chunkIndex)
	if info, err := os.Stat(chunkPath); err == nil && info.Size() == expectedSize {
		touchVideoUploadMetadata(sessionDir)
		Success(c, nil)
		return
	} else if err == nil {
		if err := os.Remove(chunkPath); err != nil {
			InternalError(c, "failed to replace chunk")
			return
		}
	}

	tempPath := chunkPath + ".part"
	file, err := os.OpenFile(tempPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		InternalError(c, "failed to create chunk file")
		return
	}
	keepTemp := false
	defer func() {
		file.Close()
		if !keepTemp {
			os.Remove(tempPath)
		}
	}()

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, expectedSize+1)
	written, copyErr := io.Copy(file, c.Request.Body)
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || written != expectedSize {
		BadRequest(c, "invalid chunk data")
		return
	}
	if err := os.Rename(tempPath, chunkPath); err != nil {
		InternalError(c, "failed to save chunk")
		return
	}
	keepTemp = true

	touchVideoUploadMetadata(sessionDir)
	Success(c, nil)
}

func CompleteVideoUpload(c *gin.Context) {
	uploadID := c.Param("uploadId")
	if !validVideoUploadID(uploadID) {
		BadRequest(c, "invalid upload id")
		return
	}

	unlock := lockVideoUpload(uploadID)
	defer unlock()

	metadata, sessionDir, ok := loadAuthorizedVideoUpload(c, uploadID)
	if !ok {
		return
	}

	finalDir := filepath.Join(
		config.Get().UploadPath(),
		"animation",
		strconv.FormatUint(uint64(metadata.ArtifactID), 10),
		strconv.FormatUint(uint64(metadata.VolumeID), 10),
		strconv.FormatUint(uint64(metadata.ChapterID), 10),
	)
	if err := os.MkdirAll(finalDir, 0755); err != nil {
		InternalError(c, "failed to create video directory")
		return
	}

	filename := metadata.UploadID + metadata.Extension
	finalPath := filepath.Join(finalDir, filename)
	videoURL := fmt.Sprintf(
		"/uploads/animation/%d/%d/%d/%s",
		metadata.ArtifactID,
		metadata.VolumeID,
		metadata.ChapterID,
		filename,
	)

	if info, err := os.Stat(finalPath); err == nil && info.Size() == metadata.FileSize {
		cleanupVideoChunks(sessionDir, metadata)
		touchVideoUploadMetadata(sessionDir)
		Success(c, UploadResponse{URL: videoURL})
		return
	} else if err == nil {
		if err := os.Remove(finalPath); err != nil {
			InternalError(c, "failed to replace video")
			return
		}
	}

	tempFile, err := os.CreateTemp(finalDir, ".video-*.uploading")
	if err != nil {
		InternalError(c, "failed to create video file")
		return
	}
	tempPath := tempFile.Name()
	keepTemp := false
	defer func() {
		tempFile.Close()
		if !keepTemp {
			os.Remove(tempPath)
		}
	}()

	written, err := mergeVideoChunks(tempFile, sessionDir, metadata)
	closeErr := tempFile.Close()
	if err != nil || closeErr != nil || written != metadata.FileSize {
		InternalError(c, "failed to merge video chunks")
		return
	}
	if err := os.Rename(tempPath, finalPath); err != nil {
		InternalError(c, "failed to save video")
		return
	}
	keepTemp = true

	cleanupVideoChunks(sessionDir, metadata)
	touchVideoUploadMetadata(sessionDir)
	Success(c, UploadResponse{URL: videoURL})
}

func CancelVideoUpload(c *gin.Context) {
	uploadID := c.Param("uploadId")
	if !validVideoUploadID(uploadID) {
		BadRequest(c, "invalid upload id")
		return
	}

	unlock := lockVideoUpload(uploadID)
	defer unlock()

	_, sessionDir, ok := loadAuthorizedVideoUpload(c, uploadID)
	if !ok {
		return
	}
	if err := os.RemoveAll(sessionDir); err != nil {
		InternalError(c, "failed to cancel upload")
		return
	}

	Success(c, nil)
}

func validateVideoUploadRequest(req *InitVideoUploadRequest) error {
	extension := strings.ToLower(filepath.Ext(req.FileName))
	if !allowedVideoExtensions[extension] {
		return fmt.Errorf("unsupported video format")
	}
	if req.FileSize <= 0 {
		return fmt.Errorf("invalid file size")
	}
	if req.ChunkSize < minVideoChunkSize || req.ChunkSize > maxVideoChunkSize {
		return fmt.Errorf("invalid chunk size")
	}

	expectedChunks := int64(1) + (req.FileSize-1)/req.ChunkSize
	if expectedChunks > maxVideoUploadChunks || int64(req.TotalChunks) != expectedChunks {
		return fmt.Errorf("invalid chunk count")
	}
	return nil
}

func mergeVideoChunks(destination *os.File, sessionDir string, metadata *videoUploadMetadata) (int64, error) {
	var totalWritten int64
	buffer := make([]byte, 256*1024)
	for index := 0; index < metadata.TotalChunks; index++ {
		chunkPath := videoChunkPath(sessionDir, index)
		expectedSize := videoChunkSize(metadata, index)
		info, err := os.Stat(chunkPath)
		if err != nil || info.Size() != expectedSize {
			return totalWritten, fmt.Errorf("chunk %d is missing or incomplete", index)
		}

		chunk, err := os.Open(chunkPath)
		if err != nil {
			return totalWritten, err
		}
		written, copyErr := io.CopyBuffer(destination, chunk, buffer)
		closeErr := chunk.Close()
		totalWritten += written
		if copyErr != nil {
			return totalWritten, copyErr
		}
		if closeErr != nil {
			return totalWritten, closeErr
		}
		if written != expectedSize {
			return totalWritten, fmt.Errorf("chunk %d changed during merge", index)
		}
	}
	return totalWritten, nil
}

func loadAuthorizedVideoUpload(c *gin.Context, uploadID string) (*videoUploadMetadata, string, bool) {
	sessionDir := videoUploadSessionDir(uploadID)
	metadata, err := loadVideoUploadMetadata(sessionDir)
	if err != nil {
		NotFound(c, "upload session not found")
		return nil, "", false
	}
	userID, _ := c.Get("user_id")
	if metadata.UserID != userID.(uint) {
		Forbidden(c, "access denied")
		return nil, "", false
	}
	return metadata, sessionDir, true
}

func saveVideoUploadMetadata(sessionDir string, metadata *videoUploadMetadata) error {
	data, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(sessionDir, videoMetadataFilename), data, 0600)
}

func loadVideoUploadMetadata(sessionDir string) (*videoUploadMetadata, error) {
	data, err := os.ReadFile(filepath.Join(sessionDir, videoMetadataFilename))
	if err != nil {
		return nil, err
	}
	var metadata videoUploadMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, err
	}
	if !validVideoUploadID(metadata.UploadID) || metadata.FileSize <= 0 || metadata.ChunkSize <= 0 || metadata.TotalChunks <= 0 {
		return nil, fmt.Errorf("invalid upload metadata")
	}
	return &metadata, nil
}

func touchVideoUploadMetadata(sessionDir string) {
	path := filepath.Join(sessionDir, videoMetadataFilename)
	now := time.Now()
	_ = os.Chtimes(path, now, now)
}

func cleanupVideoChunks(sessionDir string, metadata *videoUploadMetadata) {
	for index := 0; index < metadata.TotalChunks; index++ {
		chunkPath := videoChunkPath(sessionDir, index)
		_ = os.Remove(chunkPath)
		_ = os.Remove(chunkPath + ".part")
	}
}

func cleanupStaleVideoUploads() {
	entries, err := os.ReadDir(videoUploadRoot())
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !validVideoUploadID(entry.Name()) {
			continue
		}
		metadataPath := filepath.Join(videoUploadSessionDir(entry.Name()), videoMetadataFilename)
		info, err := os.Stat(metadataPath)
		if err != nil || time.Since(info.ModTime()) <= videoUploadSessionTTL {
			continue
		}

		unlock := lockVideoUpload(entry.Name())
		if info, err := os.Stat(metadataPath); err == nil && time.Since(info.ModTime()) > videoUploadSessionTTL {
			_ = os.RemoveAll(videoUploadSessionDir(entry.Name()))
		}
		unlock()
	}
}

func lockVideoUpload(uploadID string) func() {
	value, _ := videoUploadLocks.LoadOrStore(uploadID, &sync.Mutex{})
	mutex := value.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
}

func videoUploadRoot() string {
	return filepath.Join(config.Get().DataPath(), "tmp", "video-uploads")
}

func videoUploadSessionDir(uploadID string) string {
	return filepath.Join(videoUploadRoot(), uploadID)
}

func videoChunkPath(sessionDir string, index int) string {
	return filepath.Join(sessionDir, fmt.Sprintf("%08d.chunk", index))
}

func videoChunkSize(metadata *videoUploadMetadata, index int) int64 {
	if index == metadata.TotalChunks-1 {
		return metadata.FileSize - int64(index)*metadata.ChunkSize
	}
	return metadata.ChunkSize
}

func validVideoUploadID(uploadID string) bool {
	parsed, err := uuid.Parse(uploadID)
	return err == nil && parsed.String() == uploadID
}

func parseVideoUploadID(value string) (uint, error) {
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil || parsed == 0 {
		return 0, fmt.Errorf("invalid id")
	}
	return uint(parsed), nil
}
