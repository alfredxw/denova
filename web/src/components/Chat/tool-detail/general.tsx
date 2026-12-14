import {
  DetailBlock,
  DetailPre,
  DetailStack,
  ExternalLink,
  fieldMeta,
  formatMaybeJSON,
  MetaLine,
  numericMeta,
  parseRecord,
  recordArray,
  recordValue,
  stringValue,
  type ToolDetailAdapter,
  type ToolDetailRenderProps,
} from './shared'

export const generalToolDetailAdapters: Record<string, ToolDetailAdapter> = {
  web_search: { layout: 'output', renderInput: renderWebSearchInput, renderOutput: renderWebSearchOutput },
  web_fetch: { layout: 'output', renderInput: renderWebFetchInput, renderOutput: renderWebFetchOutput },
  list_agents: {
    layout: 'output',
    renderInput: ({ rawInput }) => <DetailPre>{formatMaybeJSON(rawInput)}</DetailPre>,
    renderOutput: ({ result }) => <DetailPre>{formatMaybeJSON(result)}</DetailPre>,
    summarize: ({ input, result, t }) => {
      const response = parseRecord(result)
      if (response?.error) return stringValue(recordValue(response.error).code) || t('chat.tool.status.error')
      const definitions = (response?.kind || input.kind) === 'definitions'
      const label = t(definitions ? 'chat.subagent.definitions' : 'chat.subagent.instances')
      return response ? `${label} · ${recordArray(definitions ? response.definitions : response.agents).length}` : label
    },
  },
}

function renderWebSearchInput({ input }: ToolDetailRenderProps) {
  return (
    <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
      <span className="min-w-0 break-words text-[var(--nova-text)]">{stringValue(input.query)}</span>
      <MetaLine items={[fieldMeta('time_range', input.time_range), numericMeta('max_results', input.max_results)]} />
    </div>
  )
}

function renderWebSearchOutput({ result, t }: ToolDetailRenderProps) {
  const response = parseRecord(result)
  if (!response || response.schema !== 'web_search.v1') return <DetailPre>{formatMaybeJSON(result)}</DetailPre>
  const results = recordArray(response.results)
  if (results.length === 0) return <DetailPre>{stringValue(response.message) || t('chat.tool.noReturn')}</DetailPre>
  return (
    <DetailStack>
      {results.map((item, index) => {
        const url = stringValue(item.url)
        return (
          <DetailBlock key={`${url}-${index}`}>
            <div className="font-sans text-xs font-medium leading-4"><ExternalLink href={url}>{stringValue(item.title) || url}</ExternalLink></div>
            <MetaLine items={[stringValue(item.provider) || sourceLabel(url), stringValue(item.published_at)]} />
            {stringValue(item.summary) ? <div className="font-sans text-[11px] leading-4 text-[var(--nova-text-muted)]">{stringValue(item.summary)}</div> : null}
          </DetailBlock>
        )
      })}
    </DetailStack>
  )
}

function renderWebFetchInput({ input }: ToolDetailRenderProps) {
  const url = stringValue(input.url)
  return (
    <DetailStack className="space-y-1.5">
      <DetailPre className="text-[var(--nova-text)]"><ExternalLink href={url}>{url}</ExternalLink></DetailPre>
      <MetaLine items={[numericMeta('start_index', input.start_index), numericMeta('max_chars', input.max_chars)]} />
    </DetailStack>
  )
}

function renderWebFetchOutput({ result, t }: ToolDetailRenderProps) {
  const response = parseRecord(result)
  if (!response || response.schema !== 'web_fetch.v1') return <DetailPre>{formatMaybeJSON(result)}</DetailPre>
  const finalURL = stringValue(response.final_url) || stringValue(response.url)
  const content = stringValue(response.content) || stringValue(response.excerpt)
  return (
    <DetailStack>
      {(stringValue(response.title) || finalURL) ? (
        <DetailBlock>
          <div className="font-sans text-xs font-medium leading-4"><ExternalLink href={finalURL}>{stringValue(response.title) || finalURL}</ExternalLink></div>
          <MetaLine items={[
            stringValue(response.byline),
            stringValue(response.fetch_method),
            stringValue(response.content_type),
            response.truncated === true ? t('chat.tool.detail.truncated') : '',
          ]} />
        </DetailBlock>
      ) : null}
      {content ? <DetailPre className="text-[var(--nova-text-muted)]">{content}</DetailPre> : <DetailPre>{stringValue(response.message) || t('chat.tool.noReturn')}</DetailPre>}
      {stringValue(response.warning) ? <div className="text-[var(--nova-warning)]">{stringValue(response.warning)}</div> : null}
    </DetailStack>
  )
}

function sourceLabel(rawURL: string) {
  try {
    return new URL(rawURL).hostname.replace(/^www\./, '')
  } catch {
    return ''
  }
}
