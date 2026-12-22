import { useEffect, useId } from 'react'
import { useTranslation } from 'react-i18next'
import { Volume2 } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { SpeechPlayback } from '@/features/speech/SpeechPlayback'
import { speechConfigError, speechPlayer } from '@/features/speech/player'
import { ApiKeyInput } from './ApiKeyInput'
import { speechModelDiscoveryFilter } from './bailian-model-discovery'
import { ProviderModelDiscoveryInput } from './ProviderModelDiscoveryInput'
import type { SpeechProvider, SpeechSettings } from './types'

export const EMPTY_SPEECH_SETTINGS: SpeechSettings = { provider: '', endpoint: '', api_key: '', model: '', voice: '' }

const BAILIAN_BASE_URL_PLACEHOLDER = 'https://token-plan.cn-beijing.maas.aliyuncs.com'

type NumericSpeechField = 'sample_rate' | 'rate' | 'volume' | 'pitch'

export function SpeechSettingsEditor({ value, onChange, visible }: { value: SpeechSettings; onChange: (settings: SpeechSettings) => void; visible: boolean }) {
  const { t } = useTranslation()
  const id = useId()
  useEffect(() => { if (!visible) speechPlayer.stopOwner('preview'); return () => speechPlayer.stopOwner('preview') }, [visible])
  const provider: SpeechProvider = value.provider === 'bailian' ? 'bailian' : 'openai'
  const changeText = (key: 'endpoint' | 'base_url' | 'api_key' | 'model' | 'voice' | 'format' | 'instruction', text: string) => {
    speechPlayer.stopOwner('preview')
    onChange({ ...value, [key]: text })
  }
  const changeProvider = (next: SpeechProvider) => {
    speechPlayer.stopOwner('preview')
    onChange({ ...value, provider: next })
  }
  const changeNumber = (key: NumericSpeechField, raw: string) => {
    speechPlayer.stopOwner('preview')
    const parsed = raw.trim() === '' ? undefined : Number(raw)
    onChange({ ...value, [key]: parsed !== undefined && Number.isFinite(parsed) ? parsed : undefined })
  }
  const configError = speechConfigError(value)
  const address = provider === 'bailian' ? value.base_url ?? '' : value.endpoint ?? ''
  return (
    <FieldGroup className="gap-4">
      <p className="text-sm text-muted-foreground">{t('speech.description')}</p>
      <Field><FieldLabel htmlFor={`${id}-provider`}>{t('speech.provider')}</FieldLabel>
        <Select value={provider} onValueChange={(next) => changeProvider(next as SpeechProvider)}>
          <SelectTrigger id={`${id}-provider`} className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent className="nova-panel border text-[var(--nova-text)]">
            <SelectGroup>
              <SelectItem value="openai">{t('speech.providerOpenAI')}</SelectItem>
              <SelectItem value="bailian">{t('speech.providerBailian')}</SelectItem>
            </SelectGroup>
          </SelectContent>
        </Select>
      </Field>
      {provider === 'bailian' ? (
        <Field><FieldLabel htmlFor={`${id}-base-url`}>{t('speech.baseUrl')}</FieldLabel><Input id={`${id}-base-url`} value={value.base_url ?? ''} placeholder={BAILIAN_BASE_URL_PLACEHOLDER} onChange={event => changeText('base_url', event.target.value)} /><FieldDescription>{t('speech.baseUrlHelp')}</FieldDescription></Field>
      ) : (
        <Field><FieldLabel htmlFor={`${id}-endpoint`}>{t('speech.endpoint')}</FieldLabel><Input id={`${id}-endpoint`} value={value.endpoint ?? ''} placeholder="https://api.openai.com/v1/audio/speech" onChange={event => changeText('endpoint', event.target.value)} /><FieldDescription>{t('speech.endpointHelp')}</FieldDescription></Field>
      )}
      <Field><FieldLabel>{t('speech.apiKey')}</FieldLabel><ApiKeyInput label={t('speech.apiKey')} value={value.api_key ?? ''} placeholder={t(provider === 'bailian' ? 'speech.keyRequired' : 'speech.keyOptional')} onChange={text => changeText('api_key', text)} /></Field>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field>
          <FieldLabel htmlFor={`${id}-model`}>{t('speech.model')}</FieldLabel>
          <ProviderModelDiscoveryInput
            id={`${id}-model`}
            value={value.model}
            placeholder={provider === 'bailian' ? 'qwen-audio-3.0-tts-plus' : 'tts-1'}
            onChange={model => changeText('model', model)}
            enabled={provider === 'bailian'}
            baseURL={value.base_url?.trim() || ''}
            apiKey={value.api_key}
            filter={speechModelDiscoveryFilter}
          />
        </Field>
        <Field><FieldLabel htmlFor={`${id}-voice`}>{t('speech.voice')}</FieldLabel><Input id={`${id}-voice`} value={value.voice} placeholder={provider === 'bailian' ? 'longanhuan_v3.6' : 'alloy'} onChange={event => changeText('voice', event.target.value)} /></Field>
      </div>
      <FieldDescription>{t('speech.voiceHelp')}</FieldDescription>
      {provider === 'bailian' ? (
        <>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field><FieldLabel htmlFor={`${id}-format`}>{t('speech.format')}</FieldLabel><Input id={`${id}-format`} value={value.format ?? ''} placeholder="mp3" onChange={event => changeText('format', event.target.value)} /><FieldDescription>{t('speech.formatHelp')}</FieldDescription></Field>
            <Field><FieldLabel htmlFor={`${id}-sample-rate`}>{t('speech.sampleRate')}</FieldLabel><Input id={`${id}-sample-rate`} type="number" min={8000} max={48000} step={1} value={value.sample_rate ?? ''} placeholder="22050" onChange={event => changeNumber('sample_rate', event.target.value)} /></Field>
          </div>
          <div className="grid gap-4 sm:grid-cols-3">
            <Field><FieldLabel htmlFor={`${id}-synthesis-rate`}>{t('speech.synthesisRate')}</FieldLabel><Input id={`${id}-synthesis-rate`} type="number" min={0.5} max={2} step={0.1} value={value.rate ?? ''} placeholder="1.0" onChange={event => changeNumber('rate', event.target.value)} /></Field>
            <Field><FieldLabel htmlFor={`${id}-synthesis-volume`}>{t('speech.synthesisVolume')}</FieldLabel><Input id={`${id}-synthesis-volume`} type="number" min={0} max={100} step={1} value={value.volume ?? ''} placeholder="50" onChange={event => changeNumber('volume', event.target.value)} /></Field>
            <Field><FieldLabel htmlFor={`${id}-pitch`}>{t('speech.pitch')}</FieldLabel><Input id={`${id}-pitch`} type="number" min={0.5} max={2} step={0.1} value={value.pitch ?? ''} placeholder="1.0" onChange={event => changeNumber('pitch', event.target.value)} /></Field>
          </div>
          <Field><FieldLabel htmlFor={`${id}-instruction`}>{t('speech.instruction')}</FieldLabel><Input id={`${id}-instruction`} value={value.instruction ?? ''} onChange={event => changeText('instruction', event.target.value)} /><FieldDescription>{t('speech.instructionHelp')}</FieldDescription></Field>
        </>
      ) : null}
      <div><Button variant="outline" disabled={Boolean(configError)} onClick={() => speechPlayer.read({ owner: 'preview', turnId: 'preview', text: t('speech.sample'), settings: value, preview: true })}><Volume2 />{t('speech.preview')}</Button></div>
      {configError && configError !== 'speech.error.unconfigured' && (configError !== 'speech.error.url' || address.trim()) ? <p className="text-sm text-destructive" role="alert">{t(configError)}</p> : null}
      <SpeechPlayback owner="preview" />
    </FieldGroup>
  )
}
