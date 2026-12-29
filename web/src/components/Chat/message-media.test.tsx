import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import i18next from '@/i18n'
import { InteractiveImageStrip } from './message-media'

describe('InteractiveImageStrip', () => {
  it('renders a cancelable generating indicator and supports regenerating beneath an existing image', async () => {
    await i18next.changeLanguage('en-US')
    const onCancel = vi.fn()
    const { rerender } = render(
      <InteractiveImageStrip
        projectId="proj-1"
        message={{ role: 'tool_result', content: '', interactive_image_status: 'running' }}
        onCancel={onCancel}
      />,
    )
    expect(screen.getByText('Generating interactive image...')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(onCancel).toHaveBeenCalledTimes(1)

    rerender(
      <InteractiveImageStrip
        projectId="proj-1"
        message={{
          role: 'tool_result',
          content: '',
          interactive_image_status: 'running',
          interactive_image: {
            schema: 'interactive_image.v1',
            story_id: 's1',
            branch_id: 'main',
            turn_id: 't1',
            image_path: 'assets/game/s1/existing.png',
            meta_path: '',
            alt_text: 'Existing scene',
          },
        }}
        onCancel={onCancel}
      />,
    )
    expect(screen.getByAltText('Existing scene')).toBeInTheDocument()
    expect(screen.getByText('Generating interactive image...')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(onCancel).toHaveBeenCalledTimes(2)
  })

  it('displays both canonical error.message and legacy error.error fields', async () => {
    await i18next.changeLanguage('en-US')
    const { rerender } = render(
      <InteractiveImageStrip
        projectId="proj-1"
        message={{
          role: 'tool_result',
          content: '',
          interactive_image_error: { schema: 'interactive_image_error.v1', error: 'Legacy upstream failure' },
        }}
      />,
    )
    expect(screen.getByText('Legacy upstream failure')).toBeInTheDocument()

    rerender(
      <InteractiveImageStrip
        projectId="proj-1"
        message={{
          role: 'tool_result',
          content: '',
          interactive_image_error: { schema: 'interactive_image_error.v1', message: 'Canonical error detail' },
        }}
      />,
    )
    expect(screen.getByText('Canonical error detail')).toBeInTheDocument()
  })
})
