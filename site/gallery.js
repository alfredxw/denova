const gallery = document.querySelector('.narrative-gallery')
if (gallery) {
  const stage = gallery.querySelector('.gallery-stage')
  const cards = Array.from(stage.querySelectorAll('.gallery-card'))
  const captions = gallery.querySelectorAll('.gallery-caption-content')
  const controls = gallery.querySelector('.gallery-navigation')
  let active = 0
  let drag = null
  let suppressClick = false

  function select(index) {
    active = (index + cards.length) % cards.length
    for (const [cardIndex, card] of cards.entries()) {
      const offset = (cardIndex - active + cards.length) % cards.length
      const position = offset > cards.length / 2 ? offset - cards.length : offset
      const selected = position === 0
      card.parentElement.style.setProperty('--position', position)
      card.parentElement.dataset.active = String(selected)
      card.setAttribute('aria-pressed', String(selected))
      captions[cardIndex].hidden = !selected
    }
  }

  for (const [index, card] of cards.entries()) {
    card.disabled = false
    card.addEventListener('click', event => {
      if (!suppressClick || event.detail === 0) select(index)
    })
  }
  for (const button of controls.querySelectorAll('button')) {
    button.addEventListener('click', () => select(active + Number(button.dataset.galleryStep)))
  }
  controls.hidden = false
  gallery.addEventListener('keydown', event => {
    if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return
    event.preventDefault()
    select(active + (event.key === 'ArrowRight' ? 1 : -1))
    cards[active].focus({ preventScroll: true })
  })
  stage.addEventListener('pointerdown', event => {
    suppressClick = false
    const card = cards[active]
    if (event.target !== card || !event.isPrimary || event.button !== 0) return
    card.setPointerCapture(event.pointerId)
    drag = { id: event.pointerId, start: event.clientX, card }
  })
  stage.addEventListener('pointermove', event => {
    if (drag?.id !== event.pointerId) return
    drag.card.style.setProperty('--drag-offset', `${(event.clientX - drag.start) * 0.35}px`)
  })
  function endDrag(event) {
    if (drag?.id !== event.pointerId) return
    const distance = event.clientX - drag.start
    drag.card.style.removeProperty('--drag-offset')
    drag = null
    if (event.type === 'pointerup' && Math.abs(distance) > 45) {
      suppressClick = true
      select(active + (distance < 0 ? 1 : -1))
    }
  }
  stage.addEventListener('pointerup', endDrag)
  stage.addEventListener('pointercancel', endDrag)
  stage.addEventListener('lostpointercapture', endDrag)
}
