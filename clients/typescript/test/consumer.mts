import { AtollClient, type HttpOptions } from '@luminyra/atoll'

declare const options: HttpOptions
new AtollClient(options).templates()
// @ts-expect-error Outside the typed user API.
new AtollClient(options).createLease({ template: 'node' })

import { waitForLease, waitForCommand, streamOutput } from '@luminyra/atoll'
const api = new AtollClient(options)
waitForLease(api, 'lease')
waitForCommand(api, 'lease', 'command')
for await (const chunk of streamOutput(api, 'lease', 'command')) {
  new TextDecoder().decode(chunk.bytes)
}
