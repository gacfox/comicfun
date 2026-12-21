package handler

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateVideoUploadRequest(t *testing.T) {
	tests := []struct {
		name    string
		request InitVideoUploadRequest
		wantErr bool
	}{
		{
			name: "valid upload",
			request: InitVideoUploadRequest{
				FileName: "episode.MP4", FileSize: 10 * 1024 * 1024,
				ChunkSize: 4 * 1024 * 1024, TotalChunks: 3,
			},
		},
		{
			name: "unsupported extension",
			request: InitVideoUploadRequest{
				FileName: "episode.txt", FileSize: 1024 * 1024,
				ChunkSize: 512 * 1024, TotalChunks: 2,
			},
			wantErr: true,
		},
		{
			name: "empty file",
			request: InitVideoUploadRequest{
				FileName: "episode.mp4", FileSize: 0,
				ChunkSize: 512 * 1024, TotalChunks: 0,
			},
			wantErr: true,
		},
		{
			name: "chunk too small",
			request: InitVideoUploadRequest{
				FileName: "episode.mp4", FileSize: 1024 * 1024,
				ChunkSize: 1024, TotalChunks: 1024,
			},
			wantErr: true,
		},
		{
			name: "chunk too large",
			request: InitVideoUploadRequest{
				FileName: "episode.mp4", FileSize: 16 * 1024 * 1024,
				ChunkSize: 16 * 1024 * 1024, TotalChunks: 1,
			},
			wantErr: true,
		},
		{
			name: "incorrect chunk count",
			request: InitVideoUploadRequest{
				FileName: "episode.mp4", FileSize: 10 * 1024 * 1024,
				ChunkSize: 4 * 1024 * 1024, TotalChunks: 2,
			},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateVideoUploadRequest(&test.request)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateVideoUploadRequest() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestMergeVideoChunks(t *testing.T) {
	sessionDir := t.TempDir()
	metadata := &videoUploadMetadata{
		FileSize:    10,
		ChunkSize:   4,
		TotalChunks: 3,
	}
	chunks := []string{"abcd", "efgh", "ij"}
	for index, content := range chunks {
		if err := os.WriteFile(videoChunkPath(sessionDir, index), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}

	destinationPath := filepath.Join(t.TempDir(), "video.mp4")
	destination, err := os.Create(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	written, mergeErr := mergeVideoChunks(destination, sessionDir, metadata)
	if closeErr := destination.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if mergeErr != nil {
		t.Fatalf("mergeVideoChunks() error = %v", mergeErr)
	}
	if written != metadata.FileSize {
		t.Fatalf("mergeVideoChunks() written = %d, want %d", written, metadata.FileSize)
	}

	content, err := os.ReadFile(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "abcdefghij" {
		t.Fatalf("merged content = %q, want %q", content, "abcdefghij")
	}
}

func TestMergeVideoChunksRejectsMissingOrIncompleteChunk(t *testing.T) {
	tests := []struct {
		name       string
		chunkSize  int64
		chunkData  []byte
		writeChunk bool
	}{
		{name: "missing chunk", chunkSize: 4, writeChunk: false},
		{name: "incomplete chunk", chunkSize: 4, chunkData: []byte("ab"), writeChunk: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sessionDir := t.TempDir()
			metadata := &videoUploadMetadata{FileSize: 4, ChunkSize: 4, TotalChunks: 1}
			if test.writeChunk {
				if err := os.WriteFile(videoChunkPath(sessionDir, 0), test.chunkData, 0600); err != nil {
					t.Fatal(err)
				}
			}

			destination, err := os.Create(filepath.Join(t.TempDir(), "video.mp4"))
			if err != nil {
				t.Fatal(err)
			}
			defer destination.Close()
			if _, err := mergeVideoChunks(destination, sessionDir, metadata); err == nil {
				t.Fatal("mergeVideoChunks() expected an error")
			}
		})
	}
}

func TestVideoChunkSize(t *testing.T) {
	metadata := &videoUploadMetadata{FileSize: 10, ChunkSize: 4, TotalChunks: 3}
	for index, want := range []int64{4, 4, 2} {
		if got := videoChunkSize(metadata, index); got != want {
			t.Errorf("videoChunkSize(%d) = %d, want %d", index, got, want)
		}
	}
}
