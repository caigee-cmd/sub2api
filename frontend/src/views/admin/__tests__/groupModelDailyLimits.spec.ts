import { describe, expect, it } from 'vitest'
import {
  buildModelDailyLimitsConfig,
  createModelDailyLimitRow,
  modelDailyLimitRowsFromConfig,
  validateModelDailyLimitRows,
  type ModelDailyLimitRow,
} from '../groupModelDailyLimits'

const row = (patch: Partial<ModelDailyLimitRow>): ModelDailyLimitRow => ({
  ...createModelDailyLimitRow(),
  ...patch,
})

describe('groupModelDailyLimits', () => {
  it('hydrates rows from config and treats missing limits as empty', () => {
    const rows = modelDailyLimitRowsFromConfig([
      { model: 'hy4-preview', requests: 50, message: 'upgrade' },
      { model: 'claude-*', tokens: 1000000 },
    ])
    expect(rows).toEqual([
      { model: 'hy4-preview', requests: 50, tokens: null, message: 'upgrade' },
      { model: 'claude-*', requests: null, tokens: 1000000, message: '' },
    ])
    expect(modelDailyLimitRowsFromConfig(null)).toEqual([])
  })

  it('builds config with trimmed fields and omits empty limits', () => {
    const config = buildModelDailyLimitsConfig([
      row({ model: ' hy4-preview ', requests: '50', tokens: '', message: ' go pro ' }),
      row({ model: 'claude-*', requests: null, tokens: 2000 }),
    ])
    expect(config).toEqual([
      { model: 'hy4-preview', requests: 50, message: 'go pro' },
      { model: 'claude-*', tokens: 2000 },
    ])
  })

  it('builds an empty array to clear all limits', () => {
    expect(buildModelDailyLimitsConfig([])).toEqual([])
  })

  it('validates required model, duplicates, limits and message length', () => {
    expect(validateModelDailyLimitRows([])).toBeNull()
    expect(validateModelDailyLimitRows([row({ model: ' ', requests: 1 })])).toBe('modelRequired')
    expect(
      validateModelDailyLimitRows([
        row({ model: 'GPT-5', requests: 1 }),
        row({ model: 'gpt-5', tokens: 1 }),
      ]),
    ).toBe('modelDuplicate')
    expect(validateModelDailyLimitRows([row({ model: 'a' })])).toBe('limitRequired')
    expect(validateModelDailyLimitRows([row({ model: 'a', requests: -1 })])).toBe('limitNegative')
    expect(validateModelDailyLimitRows([row({ model: 'a', requests: 'abc' })])).toBe('limitNegative')
    expect(
      validateModelDailyLimitRows([row({ model: 'a', requests: 1, message: 'x'.repeat(201) })]),
    ).toBe('messageTooLong')
    expect(validateModelDailyLimitRows([row({ model: 'a', requests: 1, message: 'x'.repeat(200) })])).toBeNull()
  })

  it('rejects more than 64 rules', () => {
    const rows = Array.from({ length: 65 }, (_, i) => row({ model: `m${i}`, requests: 1 }))
    expect(validateModelDailyLimitRows(rows)).toBe('tooMany')
  })
})
