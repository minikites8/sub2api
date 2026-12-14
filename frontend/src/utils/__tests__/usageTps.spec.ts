import { describe, expect, it } from 'vitest'

import { formatUsageOutputTps, usageOutputTps } from '../usageTps'

describe('usageTps', () => {
  it('subtracts first_token_ms and uses (output_tokens - 1) for streaming decode TPS', () => {
    expect(usageOutputTps({ output_tokens: 872, duration_ms: 31_260, first_token_ms: 2_910 })).toBeCloseTo(30.723, 3)
    expect(formatUsageOutputTps({ output_tokens: 872, duration_ms: 31_260, first_token_ms: 2_910 })).toBe('30.7 t/s')
    expect(usageOutputTps({ output_tokens: 501, duration_ms: 12_000, first_token_ms: 2_000 })).toBe(50)
    expect(formatUsageOutputTps({ output_tokens: 501, duration_ms: 12_000, first_token_ms: 2_000 })).toBe('50.0 t/s')
  })

  it('handles zero first_token_ms as a valid streaming TTFT', () => {
    expect(usageOutputTps({ output_tokens: 1_000, duration_ms: 10_000, first_token_ms: 0 })).toBeCloseTo(99.9, 6)
    expect(formatUsageOutputTps({ output_tokens: 1_000, duration_ms: 10_000, first_token_ms: 0 })).toBe('99.9 t/s')
  })

  it.each([null, undefined])(
    'falls back to output_tokens / duration_ms for non-streaming records (first_token_ms=%s)',
    (firstTokenMs) => {
      const row = { output_tokens: 500, duration_ms: 10_000, first_token_ms: firstTokenMs }
      expect(usageOutputTps(row)).toBe(50)
      expect(formatUsageOutputTps(row)).toBe('50.0 t/s')
    },
  )

  it.each([10_000, 10_001, -1, NaN, Infinity, -Infinity])(
    'returns null when first_token_ms=%s produces a non-positive or invalid decode window',
    (firstTokenMs) => {
      const row = { output_tokens: 500, duration_ms: 10_000, first_token_ms: firstTokenMs }
      expect(usageOutputTps(row)).toBeNull()
      expect(formatUsageOutputTps(row)).toBeNull()
    },
  )

  it('rounds to an integer from 100 t/s upwards', () => {
    expect(formatUsageOutputTps({ output_tokens: 3_001, duration_ms: 11_000, first_token_ms: 1_000 })).toBe('300 t/s')
    expect(formatUsageOutputTps({ output_tokens: 999, duration_ms: 10_000, first_token_ms: null })).toBe('99.9 t/s')
  })

  it('returns null when there is nothing meaningful to measure', () => {
    expect(usageOutputTps(null)).toBeNull()
    expect(usageOutputTps(undefined)).toBeNull()
    expect(usageOutputTps({ output_tokens: 0, duration_ms: 5_000, first_token_ms: 1_000 })).toBeNull()
    expect(usageOutputTps({ output_tokens: 100, duration_ms: null, first_token_ms: null })).toBeNull()
    expect(usageOutputTps({ output_tokens: 100, duration_ms: 0, first_token_ms: null })).toBeNull()
    expect(formatUsageOutputTps({ output_tokens: 0, duration_ms: 5_000 })).toBeNull()
  })

  it('does not treat a single token as measurable decode throughput', () => {
    const interrupted = { output_tokens: 1, duration_ms: 21_135, first_token_ms: 973 }
    expect(usageOutputTps(interrupted)).toBeNull()
    expect(formatUsageOutputTps(interrupted)).toBeNull()
    expect(usageOutputTps({ output_tokens: 1, duration_ms: 5_000, first_token_ms: null })).toBeNull()
  })

  it.each([-1, NaN, Infinity, -Infinity])('rejects invalid output or duration %s', (invalid) => {
    expect(usageOutputTps({ output_tokens: invalid, duration_ms: 10_000 })).toBeNull()
    expect(formatUsageOutputTps({ output_tokens: 500, duration_ms: invalid })).toBeNull()
  })

  it('skips image and video requests', () => {
    expect(usageOutputTps({ output_tokens: 4_160, duration_ms: 40_000, image_count: 1 })).toBeNull()
    expect(usageOutputTps({ output_tokens: 4_160, duration_ms: 40_000, image_output_tokens: 4_160 })).toBeNull()
    expect(usageOutputTps({ output_tokens: 100, duration_ms: 40_000, billing_mode: 'image' })).toBeNull()
    expect(usageOutputTps({ output_tokens: 100, duration_ms: 40_000, billing_mode: 'video' })).toBeNull()
  })
})
