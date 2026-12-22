import { expect, it } from 'vitest'
import {
  fillModelProfileLimitsFromCatalog,
  modelCatalogEntryForModel,
  modelEndpointsWithDefault,
  modelLimitsForModel,
  modelProfilesWithDefault,
} from './model-profiles'
import { hasUsableLanguageModel } from '@/features/onboarding/model-status'

it('keeps unconfigured settings empty and requires model setup', () => {
  for (const settings of [undefined, {}, { model_endpoints: [], model_profiles: [] }]) {
    expect(modelEndpointsWithDefault(settings)).toEqual([])
    expect(modelProfilesWithDefault(settings)).toEqual([])
    expect(hasUsableLanguageModel(settings)).toBe(false)
  }
})

it('uses user connections and models without inserting a default preset', () => {
  const settings = {
    model_endpoints: [{ id: 'mine', api_key: 'test-key', base_url: 'https://models.example/v1' }],
    model_profiles: [{ id: 'my-model', endpoint_id: 'mine', model: 'my-model' }],
  }
  expect(modelEndpointsWithDefault(settings)).toEqual(settings.model_endpoints)
  expect(modelProfilesWithDefault(settings)).toEqual(settings.model_profiles)
  expect(hasUsableLanguageModel(settings)).toBe(true)
})

it('preserves explicitly configured legacy models', () => {
  const settings = { openai_api_key: 'test-key', openai_base_url: 'https://api.deepseek.com', openai_model: 'my-model' }
  expect(modelEndpointsWithDefault(settings)).toMatchObject([{ id: 'default', api_key: 'test-key' }])
  expect(modelProfilesWithDefault(settings)).toMatchObject([{ id: 'default', model: 'my-model' }])
  expect(hasUsableLanguageModel(settings)).toBe(true)
})

it('matches model catalog limits by longest separator-bound prefix', () => {
  const catalog = [
    { id: 'gpt-5', display_name: 'GPT-5', context_window_tokens: 400_000, max_output_tokens: 128_000 },
    { id: 'gpt-5-pro', display_name: 'GPT-5 Pro', context_window_tokens: 400_000, max_output_tokens: 272_000 },
    { id: 'gpt-5.4', display_name: 'GPT-5.4', context_window_tokens: 1_050_000, max_output_tokens: 128_000 },
    { id: 'gpt-5.4-mini', display_name: 'GPT-5.4 Mini', context_window_tokens: 400_000, max_output_tokens: 128_000 },
    { id: 'minimax-m2', display_name: 'MiniMax M2', context_window_tokens: 204_800, max_output_tokens: 131_072 },
    { id: 'deepseek-v4', display_name: 'DeepSeek V4', context_window_tokens: 1_048_576, max_output_tokens: 393_216 },
  ]

  expect(modelCatalogEntryForModel('GPT-5.4-Mini-2026', catalog)?.id).toBe('gpt-5.4-mini')
  expect(modelCatalogEntryForModel('gpt-5-pro', catalog)?.max_output_tokens).toBe(272_000)
  expect(modelCatalogEntryForModel('gpt-5.6-sol', catalog)?.max_output_tokens).toBe(128_000)
  expect(modelCatalogEntryForModel('minimax-m2.7-highspeed', catalog)?.id).toBe('minimax-m2')
  expect(modelCatalogEntryForModel('  deepseek-v4-pro  ', catalog)?.context_window_tokens).toBe(1_048_576)

  expect(modelCatalogEntryForModel('gpt-50', catalog)).toBeUndefined()
  expect(modelCatalogEntryForModel('custom-model', catalog)).toBeUndefined()
  expect(modelCatalogEntryForModel('', catalog)).toBeUndefined()
  expect(modelCatalogEntryForModel('gpt-5', undefined)).toBeUndefined()
})

it('fills both limits for a selected known model from discovery or catalog', () => {
  const catalog = [
    { id: 'gpt-5.4-mini', display_name: 'GPT-5.4 Mini', context_window_tokens: 400_000, max_output_tokens: 128_000 },
  ]

  expect(modelLimitsForModel('GPT-5.4-Mini-2026', undefined, catalog)).toEqual({
    context_window_tokens: 400_000,
    max_tokens: 128_000,
  })
  expect(modelLimitsForModel('gpt-5.4-mini', { context_window_tokens: 300_000, max_output_tokens: 64_000 }, catalog)).toEqual({
    context_window_tokens: 300_000,
    max_tokens: 64_000,
  })
  expect(modelLimitsForModel('gpt-5.4-mini', { max_output_tokens: 32_000 }, catalog)).toEqual({
    context_window_tokens: 400_000,
    max_tokens: 32_000,
  })
  expect(modelLimitsForModel('custom-model', undefined, catalog)).toEqual({})
  expect(modelLimitsForModel('custom-model', { context_window_tokens: 0, max_output_tokens: 0 }, catalog)).toEqual({})
})

it('backfills missing limits when the catalog loads after selection', () => {
  const catalog = [
    { id: 'gpt-5.4-mini', display_name: 'GPT-5.4 Mini', context_window_tokens: 400_000, max_output_tokens: 128_000 },
    { id: 'deepseek-v4', display_name: 'DeepSeek V4', context_window_tokens: 1_048_576, max_output_tokens: 393_216 },
  ]
  const profiles = [{ id: 'known', endpoint_id: 'shared', model: 'gpt-5.4-mini', max_tokens: null }]
  const processed = new Set<string>()

  const empty = fillModelProfileLimitsFromCatalog(profiles, [], processed)
  expect(empty.changed).toBe(false)
  expect(empty.profiles[0].max_tokens).toBeNull()

  const filled = fillModelProfileLimitsFromCatalog(profiles, catalog, processed)
  expect(filled.changed).toBe(true)
  expect(filled.profiles[0]).toMatchObject({ context_window_tokens: 400_000, max_tokens: 128_000 })

  const cleared = [{ ...filled.profiles[0], max_tokens: null }]
  const afterClear = fillModelProfileLimitsFromCatalog(cleared, catalog, processed)
  expect(afterClear.changed).toBe(false)
  expect(afterClear.profiles[0].max_tokens).toBeNull()
})

it('keeps explicit profile limits and leaves unknown models unconfigured', () => {
  const catalog = [
    { id: 'gpt-5.4-mini', display_name: 'GPT-5.4 Mini', context_window_tokens: 400_000, max_output_tokens: 128_000 },
  ]
  const profiles = [
    { id: 'explicit', endpoint_id: 'shared', model: 'gpt-5.4-mini', context_window_tokens: 200_000, max_tokens: 32_000 },
    { id: 'partial', endpoint_id: 'shared', model: 'gpt-5.4-mini', max_tokens: 48_000 },
    { id: 'unknown', endpoint_id: 'shared', model: 'custom-model', max_tokens: null },
  ]

  const result = fillModelProfileLimitsFromCatalog(profiles, catalog, new Set())
  expect(result.changed).toBe(true)
  expect(result.profiles[0]).toMatchObject({ context_window_tokens: 200_000, max_tokens: 32_000 })
  expect(result.profiles[1]).toMatchObject({ context_window_tokens: 400_000, max_tokens: 48_000 })
  expect(result.profiles[2].context_window_tokens).toBeUndefined()
  expect(result.profiles[2].max_tokens).toBeNull()
})
