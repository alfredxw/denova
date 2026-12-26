import assert from 'node:assert/strict'
import { execFileSync, spawn } from 'node:child_process'
import { cpSync, existsSync, mkdirSync, readFileSync, rmSync } from 'node:fs'
import path from 'node:path'
import { binary, root, workspace, until } from './driver.mjs'

// Run the exact production bundle with its inspector and automation disabled.
const directory = workspace('denova-package-')
// Exercise a new installation: the product defaults to language = "auto".
// The smoke fixture's explicit language would hide native startup failures.
rmSync(path.join(directory, 'data/config.toml'))
const env = { ...process.env, DENOVA_DIR: path.join(directory, 'data'), DENOVA_DESKTOP_USER_DATA: path.join(directory, 'shell') }
const logFile = path.join(directory, 'shell/log/desktop.log')
const readLog = () => (existsSync(logFile) ? readFileSync(logFile, 'utf8') : '')
const child = spawn(binary, [], { env, stdio: ['ignore', 'ignore', 'pipe'] })
let diagnostics = ''
child.stderr.on('data', data => { diagnostics += data })
async function stop() {
  if (child.exitCode === null && child.signalCode === null) {
    // Windows child.kill skips the shell's backend drain and leaves it writing.
    if (process.platform === 'win32') {
      const sendQuit = () => execFileSync(binary, [`--quit-pid=${child.pid}`], { env, stdio: 'ignore', timeout: 30000 })
      sendQuit()
      // On loaded Windows runners (e.g. cold Defender scan right after NSIS packaging),
      // the single-instance Unix-socket handoff can hit its 2s deadline without delivering
      // the message. Retry the handoff once only if the target never logged receipt.
      let retried = false
      const sentAt = Date.now()
      await until(() => {
        if (child.exitCode !== null || child.signalCode !== null) return true
        if (!retried && Date.now() - sentAt >= 5000 && !readLog().includes('Desktop restart quit requested')) {
          retried = true
          console.warn('Retrying --quit-pid handoff after target did not log receipt within 5s')
          sendQuit()
        }
        return false
      }, 30000)
    } else {
      child.kill('SIGTERM')
      await until(() => child.exitCode !== null || child.signalCode !== null, 30000)
    }
  }
}
try {
  await until(() => child.exitCode !== null || child.signalCode !== null || readLog().includes('Desktop page loaded'), 120000)
  assert.equal(child.exitCode, null, `Desktop exited before rendering a new installation\n${diagnostics}`)
  assert.equal(child.signalCode, null, `Desktop was terminated before rendering a new installation\n${diagnostics}`)
  await stop()
  assert.equal(child.exitCode, 0, diagnostics)
  assert.match(readLog(), /Desktop shutdown completed/)
  console.log('Production application launched and rendered with automation disabled')
} catch (error) {
  const desktopLog = readLog()
  const diagDir = path.join(root, 'output/desktop/package-log')
  try {
    mkdirSync(diagDir, { recursive: true })
    if (existsSync(path.join(directory, 'shell/log'))) cpSync(path.join(directory, 'shell/log'), diagDir, { recursive: true })
  } catch {}
  console.error('Desktop package test diagnostics:\n' + (desktopLog || '(empty desktop.log)'))
  if (diagnostics) console.error('Desktop stderr:\n' + diagnostics)
  throw error
} finally {
  await stop()
  rmSync(directory, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
}
