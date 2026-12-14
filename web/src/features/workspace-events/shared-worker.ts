import type { WorkspaceEventPort } from './protocol'
import { SharedProjectEventHub } from './shared-worker-hub'
import { openProjectEventStream } from './stream'

interface SharedWorkerRuntimeScope {
  onconnect: ((event: MessageEvent) => void) | null
}

const hub = new SharedProjectEventHub({ openStream: openProjectEventStream })
const scope = globalThis as unknown as SharedWorkerRuntimeScope

scope.onconnect = event => {
  const port = event.ports[0]
  if (!port) {
    console.warn('[workspace-events/shared-worker.ts] SharedWorker connection arrived without a MessagePort')
    return
  }
  hub.connect(port as unknown as WorkspaceEventPort)
}
