import { describe, expect, it } from 'vitest'
import type { ModelCatalog, Settings } from '@/features/settings/types'
import { runtimeProfileOptions } from './api-profiles'
import { resolveRuntimePreferences, runtimeModel, runtimeModelFromKey, runtimeModelKey, type RuntimePreferences } from './types'

describe('agent-runtime preferences & API profiles', () => {
  it('filters API profiles by effective protocol and routing support', () => {
    const catalog: ModelCatalog = { protocols: [], providers: [
      { id: 'openai', name: 'OpenAI', default_protocol: 'openai-responses', endpoints: {} },
      { id: 'anthropic', name: 'Anthropic', default_protocol: 'anthropic-messages', endpoints: {} },
    ] }
    const effective: Settings = {
      model_endpoints: [
        { id: 'responses', provider: 'openai' }, { id: 'messages', provider: 'anthropic' },
        { id: 'chat', provider: 'openai', protocol: 'openai-chat-completions' }, { id: 'override', provider: 'openai', protocol: 'anthropic-messages' },
        { id: 'options', provider: 'openai', protocol_options: { extra: true } }, { id: 'mapping', provider: 'anthropic', session_key_mapping: { location: 'header', name: 'X-Session' } },
      ],
      model_profiles: ['responses', 'messages', 'chat', 'override', 'options', 'mapping', 'missing'].map((id) => ({ id, endpoint_id: id, model: 'model', name: ` ${id} ` })),
    }
    expect(runtimeProfileOptions('codex', { effective }, catalog)).toEqual([{ id: 'profile:responses', label: 'responses', modelLabel: 'responses' }])
    expect(runtimeProfileOptions('claude', { effective }, catalog).map((i) => i.id)).toEqual(['profile:messages', 'profile:override'])
    for (const engine of ['native', 'grok', 'antigravity'] as const) expect(runtimeProfileOptions(engine, { effective }, catalog)).toEqual([])
  })

  it('inherits selectors independently, replaces model branches, and distinguishes profile vs CLI keys', () => {
    const parent: RuntimePreferences = { selected: 'codex', codex: { model: 'old', effort: 'high' }, claude: { model: 'opus', effort: 'max' } }
    expect(resolveRuntimePreferences(parent, { selected: 'claude', claude: { model: 'sonnet' } })).toEqual({ selected: 'claude', codex: parent.codex, claude: { model: 'sonnet' } })
    const draft: RuntimePreferences = { selected: 'native', codex: { model: 'child' } }
    expect(resolveRuntimePreferences(parent, draft)).toEqual({ selected: 'native', codex: { model: 'child' }, claude: parent.claude })
    delete draft.selected
    expect(resolveRuntimePreferences(parent, draft)).toEqual({ selected: 'codex', codex: { model: 'child' }, claude: parent.claude })
    for (const engine of ['grok', 'antigravity'] as const) {
      const p: RuntimePreferences = { selected: engine, [engine]: { model: 'p', effort: 'high' }, codex: { model: 'c' } }
      const eff = resolveRuntimePreferences(p, { [engine]: { model: 'child' } })
      expect(eff).toEqual({ ...p, [engine]: { model: 'child' } })
      expect(runtimeModel(engine === 'grok' ? { kind: engine, grok: eff.grok! } : { kind: engine, antigravity: eff.antigravity! })).toEqual({ model: 'child' })
    }
    const sel = resolveRuntimePreferences({ selected: 'codex', codex: { model: 'same', effort: 'high' } }, { codex: runtimeModelFromKey('profile:same') })
    expect(sel).toEqual({ selected: 'codex', codex: { profile_id: 'same' } })
    expect([runtimeModelKey(sel.codex), runtimeModelKey({ model: 'same', effort: 'high' })]).toEqual(['profile:same', 'cli:same'])
    expect(resolveRuntimePreferences(sel, { codex: runtimeModelFromKey('cli:same') })).toEqual({ selected: 'codex', codex: { model: 'same' } })
  })
})
