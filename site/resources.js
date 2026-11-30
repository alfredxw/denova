const filters = document.querySelector('[data-resource-filters]')
if (filters) {
  const query = filters.elements.namedItem('q')
  const category = filters.elements.namedItem('category')
  const tag = filters.elements.namedItem('tag')
  const categories = document.querySelector('.resource-categories')
  const categoryLinks = Array.from(categories.querySelectorAll('[data-category]'))
  const cards = Array.from(document.querySelectorAll('[data-categories]'), card => ({
    card,
    categories: card.dataset.categories.split(' '),
    text: card.dataset.search.toLocaleLowerCase(),
    tags: Array.from(card.querySelectorAll('[data-tag]')),
  }))
  const empty = document.querySelector('[data-resource-empty]')
  const count = document.querySelector('[data-resource-count]')
  const clear = document.querySelector('[data-clear-filters]')
  const removeTag = document.querySelector('[data-remove-tag]')
  const params = new URLSearchParams(window.location.search)
  query.value = (params.get('q') || '').slice(0, query.maxLength)
  category.value = categoryLinks.find(link => link.dataset.category === params.get('category'))?.dataset.category || 'all'
  category.disabled = category.value === 'all'
  tag.value = (params.get('tag') || '').slice(0, 64)
  tag.disabled = !tag.value

  const href = ({ selectedCategory = category.value, selectedTag = tag.value } = {}) => {
    const next = new URLSearchParams()
    if (selectedCategory !== 'all') next.set('category', selectedCategory)
    if (selectedTag) next.set('tag', selectedTag)
    if (query.value.trim()) next.set('q', query.value.trim())
    return next.size ? `?${next}` : filters.action
  }
  const filter = () => {
    const keyword = query.value.trim().toLocaleLowerCase()
    let matches = 0
    for (const { card, categories: kinds, text, tags } of cards) {
      card.hidden = (category.value !== 'all' && !kinds.includes(category.value)) ||
        (tag.value && !tags.some(link => link.dataset.tag === tag.value)) ||
        !text.includes(keyword)
      if (!card.hidden) matches++
      for (const link of tags) link.href = href({ selectedTag: link.dataset.tag })
    }
    for (const link of categoryLinks) {
      const selected = link.dataset.category
      link.href = href({ selectedCategory: selected })
      if (selected === category.value) link.setAttribute('aria-current', 'page')
      else link.removeAttribute('aria-current')
    }
    count.textContent = count.dataset.resourceCount.replace('{count}', matches)
    empty.hidden = matches !== 0
    clear.hidden = !(keyword || category.value !== 'all' || tag.value)
    removeTag.hidden = !tag.value
    removeTag.href = href({ selectedTag: '' })
    removeTag.textContent = tag.value ? `#${tag.value} ×` : ''
  }
  query.addEventListener('input', filter)
  filter()
  filters.hidden = false
  categories.hidden = false
}

const copy = document.querySelector('[data-copy]')
if (copy && navigator.clipboard) {
  const status = document.querySelector('[data-copy-status]')
  copy.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(copy.dataset.copy)
      status.textContent = copy.dataset.copied
      document.dispatchEvent(new CustomEvent('denova:analytics', {
        detail: { event: 'resource_copy', location: 'resource_detail', locale: document.documentElement.lang },
      }))
    } catch {
      status.textContent = copy.dataset.copyFailed
    }
  })
  copy.hidden = false
}
