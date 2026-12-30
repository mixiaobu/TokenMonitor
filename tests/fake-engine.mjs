// fake-engine.mjs — Agent F part6: a stand-in Basalt engine for abnormal-scenario
// testing. Serves a fixed response mode on a port so the TokenMonitor collector
// can be pointed at a controlled "bad" engine without touching the real Basalt.
//
// Usage: node fake-engine.mjs <mode> <port>
//   mode = 404      -> every engine path returns HTTP 404 (text/plain)
//   mode = garbage  -> HTTP 200 but a non-JSON body (parse failure)
//   mode = ok       -> HTTP 200 with an empty JSON object (minimal valid)
// GET /__count is special-cased to return {count, paths} (200) so the test can
// verify the collector actually polled this server.
import http from 'node:http';

const mode = process.argv[2] || '404';
const port = parseInt(process.argv[3] || '9097', 10);
let count = 0;
const paths = {};

const srv = http.createServer((req, res) => {
  count++;
  paths[req.url] = (paths[req.url] || 0) + 1;
  if (req.url === '/__count') {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ count, paths }));
    return;
  }
  if (mode === '404') {
    res.writeHead(404, { 'Content-Type': 'text/plain' });
    res.end('not found');
  } else if (mode === 'garbage') {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end('this is :: not [valid) json {{{');
  } else { // ok
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end('{}');
  }
});

srv.listen(port, '127.0.0.1', () => {
  console.log(`fake-engine ${mode} listening on 127.0.0.1:${port}`);
});