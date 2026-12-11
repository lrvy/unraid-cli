'use strict';
// Private unauthenticated loopback fixture for the stock SPICE browser client.
const fs = require('node:fs');
const http = require('node:http');
const https = require('node:https');
const net = require('node:net');
const path = require('node:path');
const {parseArgs} = require('node:util');

const required = ['stock', 'spice-port', 'cert', 'key', 'state', 'ws-module'];
const {values: args} = parseArgs({options: Object.fromEntries(required.map(name => [name, {type: 'string'}]))});
if (required.some(name => !args[name])) throw Error('required options: ' + required.map(name => '--' + name).join(' '));
if (!path.isAbsolute(args['ws-module'])) throw Error('--ws-module requires an absolute package directory');
const wsDir = fs.realpathSync(args['ws-module']);
if (JSON.parse(fs.readFileSync(path.join(wsDir, 'package.json'), 'utf8')).name !== 'ws') {
    throw Error('--ws-module must point to the ws package');
}
const {WebSocketServer, WebSocket} = require(wsDir);
const port = Number(args['spice-port']);
if (!Number.isInteger(port) || port < 1 || port > 65535 || String(port) !== args['spice-port']) throw Error('invalid port');
const root = fs.realpathSync(args.stock);
if (!fs.statSync(path.join(root, 'spice.html')).isFile()) throw Error('missing stock SPICE page');
const proxyPath = '/wsproxy/' + port + '/';
const prefix = '/plugins/dynamix.vm.manager/';
const tls = {cert: fs.readFileSync(args.cert), key: fs.readFileSync(args.key), minVersion: 'TLSv1.2'};
process.umask(0o077);
fs.mkdirSync(args.state, {recursive: true, mode: 0o700});
const dir = fs.realpathSync(args.state);
if (fs.readdirSync(dir).length || (fs.statSync(dir).mode & 0o077)) throw Error('state must be an empty private directory');
function save(name, obj) {
    const file = path.join(dir, name + '.json');
    fs.writeFileSync(file + '.new', JSON.stringify(obj, null, 2) + '\n', {mode: 0o600});
    fs.renameSync(file + '.new', file);
}
const origins = {};
const metrics = {fixture: 'private-loopback-spice-relay', backend: '127.0.0.1:' + port, connections: [], rejected: []};
save('metrics', metrics);
let dirty = false;
const timer = setInterval(() => {
    if (dirty) {
        dirty = false;
        save('metrics', metrics);
    }
}, 150);
const magic = Buffer.from('REDQ');
function count(row, side, data) {
    const bytes = side + 'Bytes', marker = side + 'REDQ';
    const start = row[bytes];
    if (start < magic.length && row[marker] === null) {
        const n = Math.min(data.length, magic.length - start);
        if (!data.subarray(0, n).equals(magic.subarray(start, start + n))) row[marker] = false;
        else if (start + n === magic.length) row[marker] = true;
    }
    row[bytes] += data.length;
    dirty = true;
}
const mime = {'.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css'};
function serve(req, res, origin) {
    function finish(code) { res.writeHead(code, {'Cache-Control':'no-store'}); res.end(); }
    if (!origin || req.headers.host !== new URL(origin).host) return finish(403);
    if (req.method !== 'GET' && req.method !== 'HEAD') return finish(405);
    let pathname;
    try {
        const target = new URL(req.url, origin);
        if (target.origin !== origin) return finish(403);
        pathname = decodeURIComponent(target.pathname);
    } catch { return finish(400); }
    if (!pathname.startsWith(prefix) || pathname.includes('\\') || pathname.includes('\0')) return finish(404);
    let file, st;
    try {
        file = fs.realpathSync(path.join(root, pathname.slice(prefix.length)));
        if (!file.startsWith(root + path.sep)) return finish(404);
        st = fs.statSync(file);
        if (!st.isFile()) return finish(404);
    } catch { return finish(404); }
    res.writeHead(200, {'Content-Type':mime[path.extname(file)] || 'application/octet-stream',
        'Content-Length':st.size, 'Cache-Control':'no-store', 'X-Content-Type-Options':'nosniff'});
    if (req.method === 'HEAD') return res.end();
    const reader = fs.createReadStream(file);
    reader.on('error', () => res.destroy());
    res.on('close', () => reader.destroy());
    reader.pipe(res);
}
const wsServer = new WebSocketServer({noServer:true, perMessageDeflate:false, maxPayload:8 * 1024 * 1024});
const active = new Set();
function relay(ws, row) {
    const tcp = net.createConnection({host:'127.0.0.1', port});
    active.add(ws);
    tcp.setNoDelay(true);
    ws.on('message', (data, binary) => {
        if (!binary) return ws.close(1003);
        if (tcp.destroyed) return ws.terminate();
        count(row, 'client', data);
        if (!tcp.write(data)) ws.pause();
    });
    tcp.on('drain', () => { if (ws.readyState === WebSocket.OPEN) ws.resume(); });
    tcp.on('data', data => {
        if (ws.readyState !== WebSocket.OPEN) return tcp.destroy();
        count(row, 'backend', data);
        tcp.pause();
        ws.send(data, {binary:true, compress:false}, err => { if (err) tcp.destroy(); else tcp.resume(); });
    });
    tcp.on('error', () => { ws.terminate(); });
    tcp.on('close', () => { if (ws.readyState === WebSocket.OPEN) ws.close(); });
    ws.on('error', () => { tcp.destroy(); });
    ws.on('close', () => {
        tcp.destroy();
        active.delete(ws);
        row.closed = true;
        dirty = true;
    });
}
const servers = [];
async function start(key, host, secure) {
    let origin;
    const handler = (req, res) => serve(req, res, origin);
    const server = secure ? https.createServer(tls, handler) : http.createServer(handler);
    servers.push(server);
    server.on('upgrade', (req, socket, head) => {
        // Retain only the expected route/subprotocol and the origins of our four listeners.
        // Other values may contain credentials, including query strings.
        const matchesHost = req.headers.host === new URL(origin).host;
        const matchesOrigin = req.headers.origin === origin;
        const matchesPath = req.url === proxyPath;
        const matchesProto = req.headers['sec-websocket-protocol'] === 'binary';
        if (!matchesHost || !matchesOrigin || !matchesPath || !matchesProto) {
            const known = Object.values(origins);
            metrics.rejected.push({listener:key, allowed:false,
                host: known.map(v => new URL(v).host).includes(req.headers.host) ? req.headers.host : null,
                path:matchesPath ? proxyPath : null, origin:known.includes(req.headers.origin) ? req.headers.origin : null,
                subprotocol:matchesProto ? 'binary' : null,
                matchesHost, matchesOrigin, matchesPath, matchesProto});
            dirty = true;
            socket.end('HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Length: 0\r\n\r\n');
            return;
        }
        wsServer.handleUpgrade(req, socket, head, ws => {
            const row = {id:metrics.connections.length + 1, listener:key, allowed:true, host:req.headers.host,
                path:req.url, origin, subprotocol:ws.protocol, clientBytes:0, backendBytes:0,
                clientREDQ:null, backendREDQ:null, closed:false};
            metrics.connections.push(row);
            dirty = true;
            relay(ws, row);
        });
    });
    await new Promise((resolve, reject) => {
        server.once('error', reject);
        server.listen({host, port:0, ipv6Only: host === '::1'}, resolve);
    });
    const authority = host === '::1' ? '[::1]' : host;
    origin = (secure ? 'https://' : 'http://') + authority + ':' + server.address().port;
    origins[key] = origin;
}
async function main() {
    for (const [key, host, secure] of [['http4','127.0.0.1',false], ['https4','127.0.0.1',true],
        ['http6','::1',false], ['https6','::1',true]]) await start(key, host, secure);
    save('origins', origins);
    process.stdout.write(JSON.stringify(origins) + '\n');
}
function stop() {
    for (const ws of active) ws.terminate();
    for (const s of servers) { s.close(); s.closeAllConnections(); }
    clearInterval(timer);
    wsServer.close(() => save('metrics', metrics));
}
process.once('SIGTERM', stop);
process.once('SIGINT', stop);
main().catch(err => { console.error(err.message); process.exitCode = 1; stop(); });
