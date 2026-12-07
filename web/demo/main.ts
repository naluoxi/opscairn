import { installDemoTransport } from './transport'
import './demo.css'

installDemoTransport()

// Page reload starts a fresh fixture, including transaction and query receipts.
const stateKeys = Object.keys(sessionStorage)
for (const key of stateKeys) {
  if (key.startsWith('opscairn:database-')) sessionStorage.removeItem(key)
}
if (/^\/ai\/\d+\/?$/.test(location.pathname)) {
  history.replaceState(null, '', '/ai/new' + location.search)
}

// This must remain a dynamic import so the product initializes after the transport.
void import('../src/main')
