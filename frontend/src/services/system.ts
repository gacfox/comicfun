import { request } from "@/services/request";
import type { SystemData, StatisticsData } from "@/services/types";

export interface SubtitleSettings {
  enabled: boolean;
  available: boolean;
}

export async function checkSystemInitialized() {
  return request<SystemData>("/api/system/check");
}

export async function getStatistics() {
  return request<StatisticsData>("/api/system/statistics");
}

export async function getSubtitleSettings() {
  return request<SubtitleSettings>("/api/settings/subtitles");
}

export async function updateSubtitleSettings(enabled: boolean) {
  return request<SubtitleSettings>("/api/settings/subtitles", {
    method: "PUT",
    body: JSON.stringify({ enabled }),
  });
}
