/**
 * CoveOne self-service migration API endpoints
 */

import { apiClient } from './client'

export interface MigrationInspectResult {
  coveone_email: string
  /** Non-empty when the account is already frozen: return to CoveOne directly. */
  callback_url: string
}

export type MigrationKeyDecision = 'import' | 'needs_limit_clear' | 'skip'

export interface MigrationPreviewKey {
  source_key_id: number
  name: string
  key_hint: string
  group_name: string
  platform: string
  decision: MigrationKeyDecision
  reason: string
  limits: {
    quota: string
    rate_limit_5h: string
    rate_limit_1d: string
    rate_limit_7d: string
  }
  dropped_settings: string[]
}

/** Amounts are fixed-point USD strings; never parse them into floats for display. */
export interface MigrationPreview {
  coveone_email: string
  apinode_email: string
  email_matches: boolean
  paid_usd: string
  gift_usd: string
  affiliate_usd: string
  debt_usd: string
  frozen_affiliate_usd: string
  credits_total: string
  blockers: string[]
  active_subscriptions: { group_name: string; expires_at: string }[]
  keys: MigrationPreviewKey[]
  preview_hash: string
}

export interface MigrationConfirmRequest {
  intent: string
  preview_hash: string
  clear_key_limits: boolean
  ack_irreversible: boolean
  ack_subscriptions: boolean
  confirm_email: string
}

export interface MigrationConfirmResult {
  export_id: string
  callback_url: string
}

export async function inspect(intent: string): Promise<MigrationInspectResult> {
  const { data } = await apiClient.post<MigrationInspectResult>('/migration/coveone/inspect', { intent })
  return data
}

export async function preview(intent: string): Promise<MigrationPreview> {
  const { data } = await apiClient.post<MigrationPreview>('/user/migration/coveone/preview', { intent })
  return data
}

export async function confirm(payload: MigrationConfirmRequest): Promise<MigrationConfirmResult> {
  const { data } = await apiClient.post<MigrationConfirmResult>('/user/migration/coveone/confirm', payload)
  return data
}

export const coveoneMigrationAPI = {
  inspect,
  preview,
  confirm
}

export default coveoneMigrationAPI
