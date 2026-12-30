// Runtime sanity check for the pure relisten helpers in src/api/sse.ts.
// Run: node sse-sanity.mjs  (node >= 23.6 strips TS types natively)
import { portFromListenAddr, portFromBaseUrl, buildPlainRelistTarget } from './src/api/sse.ts'

let failures = 0
function eq(name, got, want) {
  const ok = got === want
  if (!ok) failures++
  console.log(`${ok ? 'PASS' : 'FAIL'} ${name}: got ${JSON.stringify(got)} want ${JSON.stringify(want)}`)
}

// ---- portFromListenAddr (frame addr is JoinHostPort form) ----
eq('v4 wildcard addr', portFromListenAddr('0.0.0.0:9292'), '9292')
eq('ipv6 bracketed addr', portFromListenAddr('[::1]:9292'), '9292')
eq('dualstack addr', portFromListenAddr('[::]:9292'), '9292')
eq('lan addr', portFromListenAddr('192.168.102.5:9292'), '9292')
eq('undefined addr', portFromListenAddr(undefined), null)
eq('no port', portFromListenAddr('noport'), null)
eq('empty port', portFromListenAddr('0.0.0.0:'), null)

// ---- portFromBaseUrl (fallback source) ----
eq('v4 base', portFromBaseUrl('http://127.0.0.1:9292'), '9292')
eq('ipv6 base', portFromBaseUrl('http://[::1]:9292'), '9292')
eq('no port base', portFromBaseUrl('http://wails.localhost'), null)
eq('undefined base', portFromBaseUrl(undefined), null)

// ---- buildPlainRelistTarget ----
const phoneLoc = { protocol: 'http:', hostname: '192.168.102.5', port: '9191', pathname: '/overview', search: '?x=1', hash: '#h' }
// THE phone scenario: wildcard server → frame says 127.0.0.1, phone must keep
// its own hostname and adopt only the new port, preserving path/query/hash.
eq('phone keeps hostname, adopts port',
  buildPlainRelistTarget({ addr: '0.0.0.0:9292', base_url: 'http://127.0.0.1:9292' }, phoneLoc),
  'http://192.168.102.5:9292/overview?x=1#h')
// IPv6 client: location.hostname strips brackets → helper must re-add them.
const v6Loc = { protocol: 'http:', hostname: 'fe80::1', port: '9191', pathname: '/', search: '', hash: '' }
eq('ipv6 phone re-bracketed',
  buildPlainRelistTarget({ addr: '[::]:9292', base_url: 'http://127.0.0.1:9292' }, v6Loc),
  'http://[fe80::1]:9292/')
// Bind-only change (same port): no navigation, caller re-dials relatively.
eq('same port → null',
  buildPlainRelistTarget({ addr: '0.0.0.0:9191', base_url: 'http://127.0.0.1:9191' }, phoneLoc), null)
// Malformed frame → null (honest fallback re-dial).
eq('malformed frame → null',
  buildPlainRelistTarget({ addr: 'garbage', base_url: undefined }, phoneLoc), null)
// addr missing entirely → port recovered from base_url.
eq('base_url fallback',
  buildPlainRelistTarget({ base_url: 'http://127.0.0.1:9292' }, phoneLoc),
  'http://192.168.102.5:9292/overview?x=1#h')

console.log(failures === 0 ? 'ALL PASS' : `${failures} FAILURES`)
process.exit(failures === 0 ? 0 : 1)