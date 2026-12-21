import type { ApiResponse } from "@/services/types";
import { useAuthStore } from "@/stores";

interface UploadResponse {
  url: string;
}

async function uploadFile(
  file: File,
  endpoint: string,
): Promise<ApiResponse<UploadResponse>> {
  const formData = new FormData();
  formData.append("file", file);

  const token = useAuthStore.getState().token;
  const response = await fetch(endpoint, {
    method: "POST",
    headers: {
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
    },
    body: formData,
  });

  return response.json();
}

export async function uploadTagImage(file: File) {
  return uploadFile(file, "/api/upload/tag-image");
}

export async function uploadAvatar(file: File) {
  return uploadFile(file, "/api/upload/avatar");
}

export async function uploadCover(file: File) {
  return uploadFile(file, "/api/upload/cover");
}

export async function uploadComicPage(
  file: File,
  artifactId: number,
  volumeId: number,
  chapterId: number,
) {
  return uploadFile(
    file,
    `/api/upload/comic-page/${artifactId}/${volumeId}/${chapterId}`,
  );
}

const INITIAL_VIDEO_CHUNK_SIZE = 4 * 1024 * 1024;
const MIN_VIDEO_CHUNK_SIZE = 512 * 1024;
const VIDEO_UPLOAD_ATTEMPTS = 3;

export interface VideoUploadProgress {
  status: "uploading" | "merging";
  uploadedBytes: number;
  totalBytes: number;
  completedChunks: number;
  totalChunks: number;
}

interface VideoUploadTaskOptions {
  file: File;
  artifactId: number;
  volumeId: number;
  chapterId: number;
  onProgress: (progress: VideoUploadProgress) => void;
}

interface InitVideoUploadResponse {
  uploadId: string;
}

class VideoUploadRequestError extends Error {
  status: number;

  constructor(message: string, status: number) {
    super(message);
    this.name = "VideoUploadRequestError";
    this.status = status;
  }
}

function authHeaders(): HeadersInit {
  const token = useAuthStore.getState().token;
  return token ? { Authorization: `Bearer ${token}` } : {};
}

async function videoUploadRequest<T>(
  endpoint: string,
  options: RequestInit,
): Promise<ApiResponse<T>> {
  const response = await fetch(endpoint, {
    ...options,
    headers: {
      ...authHeaders(),
      ...options.headers,
    },
  });

  if (response.status === 401) {
    useAuthStore.getState().clearAuth();
    if (typeof window !== "undefined") {
      window.location.href = "/login";
    }
    throw new VideoUploadRequestError("Unauthorized", 401);
  }

  let data: ApiResponse<T> | undefined;
  try {
    data = (await response.json()) as ApiResponse<T>;
  } catch {
    // Reverse proxies can return an HTML error page, especially for 413.
  }

  if (!response.ok) {
    throw new VideoUploadRequestError(
      data?.message || `Upload request failed (${response.status})`,
      response.status,
    );
  }
  if (!data) {
    throw new Error("Invalid upload response");
  }
  return data;
}

function abortError(): DOMException {
  return new DOMException("The upload was aborted", "AbortError");
}

function throwIfAborted(signal: AbortSignal) {
  if (signal.aborted) {
    throw signal.reason || abortError();
  }
}

async function delayBeforeRetry(ms: number, signal: AbortSignal) {
  throwIfAborted(signal);
  await new Promise<void>((resolve, reject) => {
    const timer = window.setTimeout(() => {
      signal.removeEventListener("abort", handleAbort);
      resolve();
    }, ms);
    const handleAbort = () => {
      window.clearTimeout(timer);
      signal.removeEventListener("abort", handleAbort);
      reject(signal.reason || abortError());
    };
    signal.addEventListener("abort", handleAbort, { once: true });
  });
}

async function withUploadRetries<T>(
  operation: () => Promise<ApiResponse<T>>,
  signal: AbortSignal,
): Promise<ApiResponse<T>> {
  let lastError: unknown;
  for (let attempt = 0; attempt < VIDEO_UPLOAD_ATTEMPTS; attempt++) {
    throwIfAborted(signal);
    try {
      const response = await operation();
      if (response.code !== 0) {
        throw new Error(response.message || "Upload request failed");
      }
      return response;
    } catch (error) {
      lastError = error;
      const status =
        error instanceof VideoUploadRequestError ? error.status : undefined;
      const isClientError =
        status !== undefined && status >= 400 && status < 500 && status !== 429;
      if (
        signal.aborted ||
        isClientError ||
        attempt === VIDEO_UPLOAD_ATTEMPTS - 1
      ) {
        throw error;
      }
      await delayBeforeRetry(500 * 2 ** attempt, signal);
    }
  }
  throw lastError;
}

async function initializeVideoUpload(
  options: VideoUploadTaskOptions,
  chunkSize: number,
  signal: AbortSignal,
) {
  const totalChunks = Math.ceil(options.file.size / chunkSize);
  const response = await withUploadRetries<InitVideoUploadResponse>(
    () =>
      videoUploadRequest(
        `/api/upload/video/init/${options.artifactId}/${options.volumeId}/${options.chapterId}`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            fileName: options.file.name,
            fileSize: options.file.size,
            chunkSize,
            totalChunks,
          }),
          signal,
        },
      ),
    signal,
  );
  if (!response.data?.uploadId) {
    throw new Error("Missing upload session id");
  }
  return response.data.uploadId;
}

async function cancelVideoUploadSession(uploadId: string) {
  try {
    await fetch(`/api/upload/video/${uploadId}`, {
      method: "DELETE",
      headers: authHeaders(),
    });
  } catch {
    // Abandoned sessions are removed by the server after they become stale.
  }
}

export class VideoUploadTask {
  private readonly options: VideoUploadTaskOptions;
  private uploadId?: string;
  private chunkSize = INITIAL_VIDEO_CHUNK_SIZE;
  private completedChunks = 0;
  private uploadedBytes = 0;
  private totalChunks: number;
  private abortController?: AbortController;
  private running = false;

  constructor(options: VideoUploadTaskOptions) {
    this.options = options;
    this.totalChunks = Math.ceil(
      options.file.size / INITIAL_VIDEO_CHUNK_SIZE,
    );
  }

  async start(): Promise<UploadResponse> {
    if (this.running) {
      throw new Error("Upload is already running");
    }
    this.running = true;
    const controller = new AbortController();
    this.abortController = controller;

    try {
      while (true) {
        throwIfAborted(controller.signal);
        if (!this.uploadId) {
          this.totalChunks = Math.ceil(
            this.options.file.size / this.chunkSize,
          );
          this.completedChunks = 0;
          this.uploadedBytes = 0;
          this.reportProgress("uploading");
          this.uploadId = await initializeVideoUpload(
            this.options,
            this.chunkSize,
            controller.signal,
          );
        }

        let shouldReinitialize = false;
        while (this.completedChunks < this.totalChunks) {
          const chunkIndex = this.completedChunks;
          const start = chunkIndex * this.chunkSize;
          const chunk = this.options.file.slice(
            start,
            Math.min(start + this.chunkSize, this.options.file.size),
          );

          try {
            await withUploadRetries(
              () =>
                videoUploadRequest(
                  `/api/upload/video/${this.uploadId}/chunk/${chunkIndex}`,
                  {
                    method: "PUT",
                    headers: { "Content-Type": "application/octet-stream" },
                    body: chunk,
                    signal: controller.signal,
                  },
                ),
              controller.signal,
            );
          } catch (error) {
            const status =
              error instanceof VideoUploadRequestError
                ? error.status
                : undefined;
            if (
              status === 413 &&
              this.chunkSize > MIN_VIDEO_CHUNK_SIZE &&
              !controller.signal.aborted
            ) {
              const previousUploadId = this.uploadId;
              this.uploadId = undefined;
              this.chunkSize = Math.max(
                MIN_VIDEO_CHUNK_SIZE,
                Math.floor(this.chunkSize / 2),
              );
              if (previousUploadId) {
                await cancelVideoUploadSession(previousUploadId);
              }
              shouldReinitialize = true;
              break;
            }
            throw error;
          }

          this.completedChunks++;
          this.uploadedBytes += chunk.size;
          this.reportProgress("uploading");
        }

        if (shouldReinitialize) {
          continue;
        }

        this.reportProgress("merging");
        const response = await withUploadRetries<UploadResponse>(
          () =>
            videoUploadRequest(
              `/api/upload/video/${this.uploadId}/complete`,
              { method: "POST", signal: controller.signal },
            ),
          controller.signal,
        );
        if (!response.data?.url) {
          throw new Error("Missing uploaded video URL");
        }
        this.uploadId = undefined;
        return response.data;
      }
    } finally {
      this.running = false;
      if (this.abortController === controller) {
        this.abortController = undefined;
      }
    }
  }

  cancel() {
    this.abortController?.abort(abortError());
    const uploadId = this.uploadId;
    this.uploadId = undefined;
    this.completedChunks = 0;
    this.uploadedBytes = 0;
    if (uploadId) {
      void cancelVideoUploadSession(uploadId);
    }
  }

  private reportProgress(status: VideoUploadProgress["status"]) {
    this.options.onProgress({
      status,
      uploadedBytes: this.uploadedBytes,
      totalBytes: this.options.file.size,
      completedChunks: this.completedChunks,
      totalChunks: this.totalChunks,
    });
  }
}
