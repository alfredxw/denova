const filters = document.querySelector('[data-resource-filters]')
if (filters) {
  const query = filters.elements.namedItem('q')
  const category = filters.elements.namedItem('category')
  const cards = Array.from(document.querySelectorAll('[data-categories]'), card => ({
    card,
    categories: card.dataset.categories.split(' '),
    text: card.textContent.toLocaleLowerCase(),
  }))
  const empty = document.querySelector('[data-resource-empty]')
  const params = new URLSearchParams(window.location.search)
  query.value = (params.get('q') || params.get('tag') || '').slice(0, query.maxLength)
  if (Array.from(category.options).some(option => option.value === params.get('category'))) {
    category.value = params.get('category')
  }
  const filter = () => {
    const keyword = query.value.trim().toLocaleLowerCase()
    for (const { card, categories, text } of cards) {
      card.hidden = (category.value !== 'all' && !categories.includes(category.value)) || !text.includes(keyword)
    }
    empty.hidden = cards.some(({ card }) => !card.hidden)
  }
  filters.addEventListener('input', filter)
  filter()
  filters.hidden = false
}

const copy = document.querySelector('[data-copy]')
if (copy && navigator.clipboard) {
  const status = document.querySelector('[data-copy-status]')
  copy.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(copy.dataset.copy)
      status.textContent = copy.dataset.copied
    } catch {
      status.textContent = copy.dataset.copyFailed
    }
  })
  copy.hidden = false
}
