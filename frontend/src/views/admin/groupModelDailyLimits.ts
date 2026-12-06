// 分组「每用户每日模型限额」表单辅助：行状态 <-> API 配置互转与校验。
// 表单里的数字输入可能为空字符串/null，提交前统一归一化。

export interface ModelDailyLimitConfig {
  model: string
  requests?: number
  tokens?: number
  message?: string
}

export interface ModelDailyLimitRow {
  model: string
  requests: number | string | null
  tokens: number | string | null
  message: string
}

// 与后端 NormalizeGroupModelDailyLimits 对齐的上限。
export const MODEL_DAILY_LIMIT_MAX_RULES = 64
export const MODEL_DAILY_LIMIT_MAX_MESSAGE_LEN = 200

export type ModelDailyLimitError =
  | 'modelRequired'
  | 'modelDuplicate'
  | 'limitRequired'
  | 'limitNegative'
  | 'messageTooLong'
  | 'tooMany'

export const createModelDailyLimitRow = (): ModelDailyLimitRow => ({
  model: '',
  requests: null,
  tokens: null,
  message: '',
})

export const modelDailyLimitRowsFromConfig = (
  config: ModelDailyLimitConfig[] | null | undefined,
): ModelDailyLimitRow[] =>
  (config ?? []).map(rule => ({
    model: rule.model ?? '',
    requests: rule.requests ? rule.requests : null,
    tokens: rule.tokens ? rule.tokens : null,
    message: rule.message ?? '',
  }))

const toCount = (value: number | string | null | undefined): number => {
  if (value === null || value === undefined || value === '') return 0
  const n = typeof value === 'number' ? value : Number(value)
  return Number.isFinite(n) ? Math.trunc(n) : Number.NaN
}

// 返回第一处错误；全部合法返回 null。
export const validateModelDailyLimitRows = (
  rows: ModelDailyLimitRow[],
): ModelDailyLimitError | null => {
  if (rows.length > MODEL_DAILY_LIMIT_MAX_RULES) return 'tooMany'
  const seen = new Set<string>()
  for (const row of rows) {
    const model = row.model.trim()
    if (!model) return 'modelRequired'
    const key = model.toLowerCase()
    if (seen.has(key)) return 'modelDuplicate'
    seen.add(key)
    const requests = toCount(row.requests)
    const tokens = toCount(row.tokens)
    if (Number.isNaN(requests) || Number.isNaN(tokens) || requests < 0 || tokens < 0) {
      return 'limitNegative'
    }
    if (requests === 0 && tokens === 0) return 'limitRequired'
    if ([...row.message.trim()].length > MODEL_DAILY_LIMIT_MAX_MESSAGE_LEN) {
      return 'messageTooLong'
    }
  }
  return null
}

// 空数组表示清除全部限额（编辑时必须显式发送，否则后端视为不变）。
export const buildModelDailyLimitsConfig = (
  rows: ModelDailyLimitRow[],
): ModelDailyLimitConfig[] =>
  rows.map(row => {
    const rule: ModelDailyLimitConfig = { model: row.model.trim() }
    const requests = toCount(row.requests)
    const tokens = toCount(row.tokens)
    if (requests > 0) rule.requests = requests
    if (tokens > 0) rule.tokens = tokens
    const message = row.message.trim()
    if (message) rule.message = message
    return rule
  })
