import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { claimAudioFocus, releaseAudioFocus } from '@/features/speech/audio-focus'
import { speechPlayer } from '@/features/speech/player'
import { MaterialAudio } from './LoreMediaDialogs'

afterEach(() => vi.restoreAllMocks())

it('coordinates previews with each other and speech, and stops when the view unmounts', () => {
  const pause = vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
  const stopSpeech = vi.spyOn(speechPlayer, 'stop').mockImplementation(() => {})
  const { unmount } = render(<><MaterialAudio src="/one.wav" name="One" /><MaterialAudio src="/two.wav" name="Two" /></>)
  const [one, two] = [screen.getByLabelText('One'), screen.getByLabelText('Two')]
  fireEvent.play(one)
  expect(stopSpeech).toHaveBeenCalledTimes(1)
  fireEvent.play(two)
  expect(pause.mock.contexts).toEqual([one])
  expect(stopSpeech).toHaveBeenCalledTimes(2)
  const pauseSpeech = vi.fn()
  act(() => claimAudioFocus(pauseSpeech))
  expect(pause.mock.contexts).toContain(two)
  pause.mockClear(); unmount()
  expect(pause.mock.contexts).toEqual([one, two])
  releaseAudioFocus(pauseSpeech)
})
