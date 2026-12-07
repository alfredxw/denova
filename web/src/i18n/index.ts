import i18next from 'i18next'
import { initReactI18next } from 'react-i18next'

export type LocaleCode = 'auto' | 'zh-CN' | 'en-US'
export type ResolvedLocale = Exclude<LocaleCode, 'auto'>

export const LOCALE_OPTIONS: Array<{ value: LocaleCode; labelKey: string }> = [
  { value: 'auto', labelKey: 'locale.auto' },
  { value: 'zh-CN', labelKey: 'locale.zh-CN' },
  { value: 'en-US', labelKey: 'locale.en-US' },
]

const CONFIGURED_LOCALE_STORAGE_KEY = 'nova.locale.configured'

let configuredLocale: LocaleCode = readStoredConfiguredLocale()
let fetchHeadersInstalled = false
let localeSwitchSeq = 0

const localeMessagesCache: Partial<Record<ResolvedLocale, Record<string, string>>> = {}
const localeLoadPromises: Partial<Record<ResolvedLocale, Promise<Record<string, string>>>> = {}
const dateTimeFormatters: Partial<Record<ResolvedLocale, Intl.DateTimeFormat>> = {}
const numberFormatters: Partial<Record<ResolvedLocale, Intl.NumberFormat>> = {}

function loadLocaleMessages(locale: ResolvedLocale): Promise<Record<string, string>> {
  const cached = localeMessagesCache[locale]
  if (cached) return Promise.resolve(cached)
  const pending = localeLoadPromises[locale]
  if (pending) return pending
  const request = (locale === 'zh-CN' ? import('./locales/zh-CN') : import('./locales/en-US'))
    .then((mod) => {
      const messages = mod.default as Record<string, string>
      localeMessagesCache[locale] = messages
      return messages
    })
    .catch((error) => {
      delete localeLoadPromises[locale]
      throw error
    })
  localeLoadPromises[locale] = request
  return request
}

/** Loads a single locale catalog chunk on demand and registers it with i18next. */
export async function ensureLocaleLoaded(locale: ResolvedLocale = getResolvedLocale()): Promise<void> {
  if (i18next.hasResourceBundle(locale, 'translation')) return
  const messages = await loadLocaleMessages(locale)
  if (!i18next.hasResourceBundle(locale, 'translation')) {
    i18next.addResourceBundle(locale, 'translation', messages, true, true)
  }
}

const lazyLocaleBackend = {
  type: 'backend' as const,
  init() {},
  read(language: string, _namespace: string, callback: (error: unknown, resource?: Record<string, string>) => void) {
    loadLocaleMessages(resolveLocale(language))
      .then((messages) => callback(null, messages))
      .catch((error) => callback(error))
  },
}

export function resolveLocale(locale: string | undefined | null, browserLanguage = browserLocaleSource()): ResolvedLocale {
  const value = (locale || 'auto').trim()
  if (value === 'zh-CN' || value.toLowerCase().startsWith('zh')) return 'zh-CN'
  if (value === 'en-US' || value.toLowerCase().startsWith('en')) return 'en-US'
  return browserLanguage.toLowerCase().startsWith('zh') ? 'zh-CN' : 'en-US'
}

export function setConfiguredLocale(locale: string | undefined | null) {
  configuredLocale = normalizeLocaleCode(locale)
  writeStoredConfiguredLocale(configuredLocale)
  const resolved = resolveLocale(configuredLocale)
  const seq = ++localeSwitchSeq
  applyDocumentLocale(resolved)
  if (i18next.hasResourceBundle(resolved, 'translation')) {
    if (i18next.language !== resolved) {
      void i18next.changeLanguage(resolved)
    }
    return
  }
  void ensureLocaleLoaded(resolved)
    .then(() => {
      if (seq === localeSwitchSeq && i18next.language !== resolved) {
        return i18next.changeLanguage(resolved)
      }
      return undefined
    })
    .catch((error) => {
      console.error(`[i18n] Failed to load locale ${resolved}`, error)
    })
}

export function getConfiguredLocale(): LocaleCode {
  return configuredLocale
}

export function getResolvedLocale(): ResolvedLocale {
  return resolveLocale(configuredLocale)
}

function localeRequestHeader(): string {
  return getResolvedLocale()
}

export function formatDateTime(value: string | Date | number | undefined | null): string {
  if (!value) return ''
  const date = value instanceof Date ? value : new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  const locale = getResolvedLocale()
  let formatter = dateTimeFormatters[locale]
  if (!formatter) {
    formatter = new Intl.DateTimeFormat(locale, {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      hourCycle: 'h23',
    })
    dateTimeFormatters[locale] = formatter
  }
  return formatter.format(date)
}

export function formatLocaleNumber(value: number): string {
  const locale = getResolvedLocale()
  let formatter = numberFormatters[locale]
  if (!formatter) {
    formatter = new Intl.NumberFormat(locale)
    numberFormatters[locale] = formatter
  }
  return formatter.format(value)
}

function installLocaleFetchHeaders() {
  if (fetchHeadersInstalled || typeof window === 'undefined') return
  const nativeFetch = window.fetch.bind(window)
  window.fetch = (input: RequestInfo | URL, init?: RequestInit) => {
    if (!shouldAttachLocaleHeader(input)) {
      return nativeFetch(input, init)
    }
    const nextInit: RequestInit = { ...init }
    const headers = new Headers(init?.headers)
    if (!headers.has('X-Denova-Locale') && !headers.has('X-Nova-Locale')) {
      headers.set('X-Denova-Locale', localeRequestHeader())
    }
    nextInit.headers = headers
    return nativeFetch(input, nextInit)
  }
  fetchHeadersInstalled = true
}

function normalizeLocaleCode(locale: string | undefined | null): LocaleCode {
  if (locale === 'zh-CN' || locale === 'en-US') return locale
  return 'auto'
}

function readStoredConfiguredLocale(): LocaleCode {
  if (typeof window === 'undefined') return 'auto'
  try {
    return normalizeLocaleCode(window.localStorage.getItem(CONFIGURED_LOCALE_STORAGE_KEY))
  } catch (error) {
    console.warn('[i18n] Failed to read the stored locale', error)
    return 'auto'
  }
}

function writeStoredConfiguredLocale(locale: LocaleCode) {
  if (typeof window === 'undefined') return
  try {
    window.localStorage.setItem(CONFIGURED_LOCALE_STORAGE_KEY, locale)
  } catch (error) {
    console.warn('[i18n] Failed to store the locale', error)
  }
}

function applyDocumentLocale(locale: ResolvedLocale) {
  if (typeof document !== 'undefined') {
    document.documentElement.lang = locale
  }
}

function browserLocaleSource(): string {
  if (typeof navigator === 'undefined') return 'zh-CN'
  return navigator.languages?.[0] || navigator.language || 'zh-CN'
}

function shouldAttachLocaleHeader(input: RequestInfo | URL): boolean {
  if (typeof input === 'string') return input.startsWith('/') || input.startsWith(window.location.origin)
  if (input instanceof URL) return input.origin === window.location.origin
  return input.url.startsWith('/') || input.url.startsWith(window.location.origin)
}

const initialLocale = getResolvedLocale()

i18next
  .use(lazyLocaleBackend)
  .use(initReactI18next)
  .init({
    lng: initialLocale,
    // Locale catalogs maintain strict key parity via check:i18n, so loading an
    // unused fallback locale eagerly would double initial translation bytes.
    fallbackLng: false,
    supportedLngs: ['zh-CN', 'en-US'],
    load: 'currentOnly',
    partialBundledLanguages: true,
    initAsync: false,
    keySeparator: false,
    interpolation: { escapeValue: false },
    react: { useSuspense: false },
  })
  .catch((error) => {
    console.error('[i18n] Initialization failed', error)
  })

applyDocumentLocale(initialLocale)
installLocaleFetchHeaders()

export default i18next
