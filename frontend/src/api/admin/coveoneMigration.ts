/**
 * Admin settings for the CoveOne self-service migration
 */

import { apiClient } from '../client'

export interface CoveOneMigrationConfig {
  enabled: boolean
  /** The secret itself is never returned. */
  has_shared_secret: boolean
  callback_url: string
  api_base_url: string
  settle_seconds: number
}

export interface UpdateCoveOneMigrationConfigRequest {
  enabled: boolean
  /** Omit or leave blank to keep the stored secret. */
  shared_secret?: string
  callback_url: string
  api_base_url: string
  /** Omit to use the default. */
  settle_seconds?: number
}

export async function getConfig(): Promise<CoveOneMigrationConfig> {
  const { data } = await apiClient.get<CoveOneMigrationConfig>('/admin/coveone-migration/config')
  return data
}

export async function updateConfig(payload: UpdateCoveOneMigrationConfigRequest): Promise<CoveOneMigrationConfig> {
  const { data } = await apiClient.put<CoveOneMigrationConfig>('/admin/coveone-migration/config', payload)
  return data
}

export const adminCoveOneMigrationAPI = {
  getConfig,
  updateConfig
}

export default adminCoveOneMigrationAPI
