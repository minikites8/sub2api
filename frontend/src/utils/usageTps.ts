import type { UsageLog } from '@/types'
import { BILLING_MODE_IMAGE, BILLING_MODE_VIDEO } from './billingMode'

type UsageTpsRow = Partial<
  Pick<UsageLog, 'output_tokens' | 'duration_ms' | 'first_token_ms' | 'image_count' | 'image_output_tokens' | 'billing_mode'>
>

/**
 * Per-request output speed (Decode TPS, tokens/s) for usage latency displays.
 *
 * - Streaming records with `first_token_ms` recorded:
 *   `(output_tokens - 1) / ((duration_ms - first_token_ms) / 1000)`,
 *   requiring `first_token_ms >= 0` and `duration_ms > first_token_ms`.
 *   Invalid or non-positive decode windows return `null`.
 * - Non-streaming records without `first_token_ms` (`null` / `undefined`):
 *   falls back to `output_tokens / (duration_ms / 1000)` over total duration.
 * - Image/video requests, records with fewer than 2 output tokens, and invalid
 *   durations return `null`.
 */
export const usageOutputTps = (row: UsageTpsRow | null | undefined): number | null => {
  const outputTokens = row?.output_tokens ?? 0
  const durationMs = row?.duration_ms ?? 0
  if (!Number.isFinite(outputTokens) || !Number.isFinite(durationMs) || outputTokens < 2 || durationMs <= 0) {
    return null
  }
  if (
    (row?.image_count ?? 0) > 0 ||
    (row?.image_output_tokens ?? 0) > 0 ||
    row?.billing_mode === BILLING_MODE_IMAGE ||
    row?.billing_mode === BILLING_MODE_VIDEO
  ) {
    return null
  }
  const firstTokenMs = row?.first_token_ms
  if (firstTokenMs != null) {
    if (!Number.isFinite(firstTokenMs) || firstTokenMs < 0) {
      return null
    }
    const decodeMs = durationMs - firstTokenMs
    if (decodeMs <= 0) {
      return null
    }
    const tps = (outputTokens - 1) / (decodeMs / 1000)
    return Number.isFinite(tps) ? tps : null
  }
  const tps = outputTokens / (durationMs / 1000)
  return Number.isFinite(tps) ? tps : null
}

/** "30.8 t/s"；100 t/s 及以上取整。不可计算时返回 null，由调用方显示占位符。 */
export const formatUsageOutputTps = (row: UsageTpsRow | null | undefined): string | null => {
  const tps = usageOutputTps(row)
  if (tps == null) return null
  return `${tps >= 100 ? Math.round(tps) : tps.toFixed(1)} t/s`
}
