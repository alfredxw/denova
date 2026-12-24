import fs from 'node:fs'
import path from 'node:path'
import process from 'node:process'

const root = path.resolve('src/i18n/locales')
const locales = ['zh-CN', 'en-US']

function readLocale(locale) {
  const dir = path.join(root, locale)
  const files = fs.readdirSync(dir).filter((file) => file.endsWith('.ts')).sort()
  const keys = new Map()
  const fileKeys = new Map()
  const errors = []

  for (const file of files) {
    const text = fs.readFileSync(path.join(dir, file), 'utf8')
    const matches = [...text.matchAll(/^  '([^']+)':(?:\s|$)/gm)]
    if (matches.length === 0) {
      errors.push(`${locale}/${file}: domain bundle has no translation keys`)
      continue
    }
    const perFile = new Set()
    for (const match of matches) {
      const key = match[1]
      if (!key.includes('.')) {
        errors.push(`${locale}/${file}: key ${key} must include a namespace prefix`)
      }
      if (keys.has(key)) {
        errors.push(`${locale}/${file}: duplicate key ${key}; first seen in ${keys.get(key)}`)
      }
      keys.set(key, file)
      perFile.add(key)
    }
    fileKeys.set(file, perFile)
  }

  return { files, keys: new Set(keys.keys()), fileKeys, errors }
}

const loaded = new Map(locales.map((locale) => [locale, readLocale(locale)]))
const errors = locales.flatMap((locale) => loaded.get(locale).errors)
const [baseLocale, ...otherLocales] = locales
const base = loaded.get(baseLocale)

for (const locale of otherLocales) {
  const other = loaded.get(locale)
  for (const file of base.files) {
    if (!other.fileKeys.has(file)) errors.push(`${locale}: missing locale file ${file}`)
  }
  for (const file of other.files) {
    if (!base.fileKeys.has(file)) errors.push(`${locale}: extra locale file ${file}`)
  }
  for (const key of base.keys) {
    if (!other.keys.has(key)) errors.push(`${locale}: missing key ${key}`)
  }
  for (const key of other.keys) {
    if (!base.keys.has(key)) errors.push(`${locale}: extra key ${key}`)
  }
}

if (errors.length > 0) {
  console.error(errors.join('\n'))
  process.exit(1)
}

console.log(`i18n keys aligned: ${base.keys.size} keys across ${base.files.length} domain files (${locales.join(', ')})`)
