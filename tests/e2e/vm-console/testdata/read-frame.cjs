'use strict';

// Read-only framebuffer comparison for the private QEMU namespace. Inputs are
// the Agent receipt, a normal WebGUI session jar and an independent virsh image.
const fs = require('node:fs');
const https = require('node:https');
const crypto = require('node:crypto');
const { execFileSync } = require('node:child_process');
const { once } = require('node:events');
const zlib = require('node:zlib');

const limit = 4096 * 2160;
function check(pass, message) { if (!pass) throw new Error(message); }
function validateSize(w, h) { check(w > 0 && h > 0 && w * h <= limit, 'invalid framebuffer dimensions'); }
function hash(data) { return crypto.createHash('sha256').update(data).digest('hex'); }
function loadImage(file) {
    const buf = fs.readFileSync(file);
    if (buf.subarray(0, 2).toString() === 'P6') {
        const header = /^P6\s+(?:#[^\r\n]*\s+)*(\d+)\s+(\d+)\s+255(?:\r\n|[\x09\x0a\x0d\x20])/.exec(buf.subarray(0, 1024).toString('latin1'));
        check(header, 'unexpected PPM header');
        const w = Number(header[1]), h = Number(header[2]);
        validateSize(w, h);
        const rgb = buf.subarray(header[0].length);
        check(rgb.length === 3 * w * h, 'incorrect PPM byte count');
        return { w, h, rgb };
    }
    check(buf.subarray(0, 8).equals(Buffer.from('89504e470d0a1a0a', 'hex')), 'expected a P6 or PNG reference');
    let w, h, channels, type, palette, ended = false;
    const parts = [];
    for (let p = 8; p + 12 <= buf.length;) {
        const n = buf.readUInt32BE(p), tag = buf.toString('ascii', p + 4, p + 8);
        check(p + n + 12 <= buf.length, 'invalid PNG chunk');
        const data = buf.subarray(p + 8, p + n + 8);
        p += n + 12;
        if (tag === 'IHDR') {
            check(n === 13 && !w, 'invalid PNG header');
            w = data.readUInt32BE(0); h = data.readUInt32BE(4);
            validateSize(w, h);
            type = data[9]; channels = ({ 0: 1, 2: 3, 3: 1, 4: 2, 6: 4 })[type];
            check(data[8] === 8 && channels && !data[10] && !data[11] && !data[12], 'unsupported PNG layout');
        } else if (tag === 'PLTE') palette = data;
        else if (tag === 'IDAT') parts.push(data);
        else if (tag === 'IEND') { check(p === buf.length, 'trailing PNG bytes'); ended = true; break; }
    }
    check(ended && w && parts.length, 'incomplete PNG');
    const stride = w * channels;
    const raw = zlib.inflateSync(Buffer.concat(parts), { maxOutputLength: h * (stride + 1) });
    check(raw.length === h * (stride + 1), 'incorrect PNG scanline length');
    const rgb = Buffer.alloc(w * h * 3);
    let prev = Buffer.alloc(stride), k = 0;
    for (let y = 0; y < h; y++) {
        const off = y * (stride + 1), filter = raw[off], row = raw.subarray(off + 1, off + stride + 1);
        check(filter <= 4, 'invalid PNG scanline filter');
        for (let i = 0; i < stride; i++) {
            const a = i < channels ? 0 : row[i - channels], b = prev[i], c = i < channels ? 0 : prev[i - channels];
            const p = a + b - c, pa = Math.abs(p - a), pb = Math.abs(p - b), pc = Math.abs(p - c);
            const paeth = pa <= pb && pa <= pc ? a : pb <= pc ? b : c;
            row[i] += [0, a, b, (a + b) >> 1, paeth][filter];
        }
        for (let i = 0; i < stride; i += channels) {
            if (type === 2 || type === 6) { row.copy(rgb, k, i, i + 3); }
            else if (type === 3) {
                const j = row[i] * 3;
                check(palette && j + 3 <= palette.length, 'missing PNG palette entry');
                palette.copy(rgb, k, j, j + 3);
            } else { rgb.fill(row[i], k, k + 3); }
            k += 3;
        }
        prev = row;
    }
    return { w, h, rgb };
}

function cookies(jar, url) {
    return jar.split(/\r?\n/).filter(line => line && (!line.startsWith('#') || line.startsWith('#HttpOnly_')))
        .map(line => line.replace(/^#HttpOnly_/, '').split('\t')).filter(f => {
            if (f.length !== 7 || !(f[0] === url.hostname || (url.hostname === '[::1]' && f[0] === '::1')) || !f[6] || /[\x00-\x20;\x7f]/.test(f[5] + f[6])) return false;
            return (Number(f[4]) === 0 || Number(f[4]) > Date.now() / 1000)
                && (url.pathname === f[2] || url.pathname.startsWith(f[2].endsWith('/') ? f[2] : f[2] + '/'));
        }).map(f => f[5] + '=' + f[6]).join('; ');
}

async function checkPage(page, auth, tls) {
    const res = await new Promise((resolve, reject) => {
        const req = https.get(page, { ...tls, headers: { Cookie: auth } }, resolve);
        req.on('error', reject); req.setTimeout(8000, () => req.destroy(new Error('WebGUI page timed out')));
    });
    check(res.statusCode === 200, 'WebGUI handoff did not return HTTP 200');
    const chunks = []; let size = 0;
    for await (const chunk of res) { size += chunk.length; check(size <= 512 * 1024, 'oversized WebGUI page'); chunks.push(chunk); }
    const html = Buffer.concat(chunks).toString();
    check(html.includes('<title>noVNC</title>') && html.includes('id="noVNC_container"'), 'expected the stock noVNC page');
}

function receiptRoute(origin, receipt, uuid) {
    check(origin.protocol === 'https:' && ['127.0.0.1','[::1]'].includes(origin.hostname) && origin.port === '38080'
          && origin.username === '' && origin.password === '' && origin.href === origin.origin + '/', 'expected a private loopback TLS origin');
    check(receipt.status === 'succeeded' && receipt.results?.length === 1, 'expected one successful console receipt');
    const evidence = receipt.results[0].evidence, val = evidence?.values;
    check(evidence?.ref === uuid && val?.authentication === 'webui_session' && val.protocol === 'vnc', 'receipt target or protocol mismatch');
    const page = new URL(val.webui_path, origin);
    check(page.origin === origin.origin && !page.hash && page.pathname === '/plugins/dynamix.vm.manager/vnc.html', 'unexpected WebGUI page');
    const query = page.searchParams, host = query.get('host'), port = query.get('port'), path = query.get('path');
    check(query.get('autoconnect') === 'true' && /^\/?wsproxy\/[1-9]\d{0,4}\/$/.test(path),
          'unexpected noVNC handoff parameters');
    for (const name of query.keys()) check(['host','port','path','autoconnect','resize'].includes(name) && query.getAll(name).length === 1, 'unexpected noVNC setting');
    // Stock noVNC app/ui.js host branch. Preserve its path, including leading "//".
    let socket;
    if (host) {
        check(host === origin.host || host === origin.hostname, 'unexpected WebSocket hostname');
        check(!port || port === origin.port, 'unexpected WebSocket port');
        const base = new URL('https://' + host); base.protocol = 'wss:';
        if (port) base.port = port;
        socket = new URL('./' + path, base);
    } else {
        socket = new URL(path, page); socket.protocol = 'wss:';
    }
    check(socket.host === origin.host && !socket.username && !socket.password
          && /^\/{1,2}wsproxy\/[1-9]\d{0,4}\/$/.test(socket.pathname), 'WebSocket escaped the WebGUI route');
    return { page, socket, port: Number(path.split('/').filter(Boolean)[1]) };
}

function verifyDomain(name, uuid, wsPort) {
    check(/^[a-zA-Z0-9._-]+$/.test(name) && /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(uuid), 'invalid private guest identifier');
    const virsh = (...args) => execFileSync('virsh', ['--connect', 'qemu:///system', ...args], { encoding:'utf8', timeout:5000, stdio:['ignore','pipe','ignore'] }).trim();
    check(virsh('domuuid', name) === uuid && virsh('domstate', uuid) === 'paused', 'expected the paused fixture UUID');
    const xml = virsh('dumpxml', uuid);
    const tags = (xml.match(/<graphics\b[^>]*>/g) || []).filter(t => /\btype=['"]vnc['"]/.test(t));
    check(tags.length === 1 && Number(tags[0].match(/\bwebsocket=['"](\d+)['"]/)?.[1]) === wsPort, 'live XML WebSocket disagrees with handoff');
}

async function framebuffer(WS, uri, origin, cookie, tls, name, reference, captureFile) {
    const ws = new WS(uri, [], { ...tls, origin: origin.origin, headers: { Cookie: cookie }, handshakeTimeout:8000,
        followRedirects:false, perMessageDeflate:false, maxPayload:limit * 4 + 65536 });
    const stream = WS.createWebSocketStream(ws), it = stream[Symbol.asyncIterator]();
    // Keep handshake failures on both the stream and WebSocket from reaching the console with request metadata.
    stream.on('error', () => {});
    const timeout = setTimeout(() => ws.terminate(), 20000);
    let chunk = Buffer.alloc(0);
    async function read(n) {
        const result = Buffer.allocUnsafe(n);
        for (let pos = 0; pos < n;) {
            if (!chunk.length) {
                const next = await it.next();
                check(!next.done, 'WebSocket ended before the framebuffer completed');
                chunk = next.value;
            }
            const count = Math.min(n - pos, chunk.length);
            chunk.copy(result, pos, 0, count); chunk = chunk.subarray(count); pos += count;
        }
        return result;
    }
    try {
        await once(ws, 'open');
        check((await read(12)).toString() === 'RFB 003.008\n', 'unexpected RFB version');
        ws.send(Buffer.from('RFB 003.008\n'));
        const count = (await read(1))[0];
        check(count === 1 && (await read(count))[0] === 1, 'fixture must use its configured WebGUI session authentication');
        ws.send(Buffer.from([1]));
        check((await read(4)).readUInt32BE() === 0, 'server declined the configured RFB session');
        ws.send(Buffer.from([1])); // shared ClientInit, no keyboard or pointer messages
        const init = await read(24), w = init.readUInt16BE(0), h = init.readUInt16BE(2), n = init.readUInt32BE(20);
        validateSize(w, h); check(n <= 1024, 'invalid RFB name length');
        const server = (await read(n)).toString();
        check(!server || server === name || server === 'QEMU (' + name + ')', 'RFB server name is not the private guest');
        check(reference.w === w && reference.h === h, 'reference and RFB dimensions differ');
        ws.send(Buffer.from([0,0,0,0, 32,24,0,1, 0,255,0,255,0,255,16,8,0,0,0,0]));
        ws.send(Buffer.from([2,0,0,1,0,0,0,0])); // SetEncodings: raw only
        const request = Buffer.alloc(10); request[0] = 3; request.writeUInt16BE(w,6); request.writeUInt16BE(h,8);
        const rgb = Buffer.alloc(w * h * 3), covered = Buffer.alloc(w * h);
        let total = 0;
        for (let updates = 0; total < w * h && updates < 32; updates++) {
            ws.send(request); // non-incremental, full-frame UpdateRequest
            let type = (await read(1))[0];
            while (type === 2) type = (await read(1))[0]; // ServerBell
            check(type === 0, 'unexpected RFB server message');
            const rects = (await read(3)).readUInt16BE(1);
            for (let r = 0; r < rects; r++) {
                const rect = await read(12);
                const x = rect.readUInt16BE(0), y = rect.readUInt16BE(2), rw = rect.readUInt16BE(4), rh = rect.readUInt16BE(6);
                check(rw > 0 && rh > 0 && x + rw <= w && y + rh <= h && rect.readInt32BE(8) === 0, 'unexpected RFB rectangle');
                const pixels = await read(rw * rh * 4);
                let i = 0;
                for (let dy = 0; dy < rh; dy++) for (let dx = 0; dx < rw; dx++, i += 4) {
                    const j = (y + dy) * w + x + dx;
                    rgb[3*j] = pixels[i+2]; rgb[3*j+1] = pixels[i+1]; rgb[3*j+2] = pixels[i];
                    if (!covered[j]) { covered[j] = 1; total++; }
                }
            }
        }
        check(total === w * h && rgb.equals(reference.rgb), 'complete RFB pixels did not match virsh screenshot');
        const colours = Buffer.alloc(1 << 21); let distinct = 0;
        for (let i = 0; i < rgb.length; i += 3) {
            const v = rgb.readUIntBE(i,3), mask = 1 << (v & 7);
            if (!(colours[v >> 3] & mask)) { colours[v >> 3] |= mask; distinct++; }
        }
        check(distinct > 1, 'expected a non-uniform fixture frame');
        if (captureFile) {
            const header = Buffer.from(`P6\n${w} ${h}\n255\n`);
            fs.writeFileSync(captureFile, Buffer.concat([header, rgb]), { flag:'wx', mode:0o600 });
        }
        return { width:w, height:h, pixels:total, colours:distinct, rgb_sha256:hash(rgb) };
    } finally { clearTimeout(timeout); ws.terminate(); }
}

async function main() {
    const [originArg, receiptFile, jarFile, uuid, imageFile] = process.argv.slice(2);
    check(process.argv.length === 7, 'expected origin, receipt, cookie jar, UUID and reference image');
    check(process.env.NODE_TLS_REJECT_UNAUTHORIZED !== '0', 'TLS verification is required');
    const origin = new URL(originArg), name = process.env.CONSOLE_DOMAIN_NAME;
    const { page, socket, port } = receiptRoute(origin, JSON.parse(fs.readFileSync(receiptFile, 'utf8')), uuid);
    verifyDomain(name, uuid, port);
    const tls = { rejectUnauthorized:true };
    if (process.env.CONSOLE_CA) tls.ca = fs.readFileSync(process.env.CONSOLE_CA);
    const jar = fs.readFileSync(jarFile,'utf8'), pageCookie = cookies(jar, page), wsCookie = cookies(jar, socket);
    check(pageCookie && wsCookie, 'normal WebGUI cookies were missing for the page or WebSocket');
    await checkPage(page, pageCookie, tls);
    const reference = loadImage(imageFile);
    const WS = require('/usr/local/unraid-api/node_modules/ws');
    let captureFile;
    if (process.env.UNRAID_VM_CONSOLE_E2E === '1') {
        const dir = process.env.VM_LAB_DIR;
        check(/^\/var\/tmp\/unraid-cli-build\/vm-sandbox\.[A-Za-z0-9]{8}\/attempt\.[A-Za-z0-9]{8}$/.test(dir)
            && fs.realpathSync(dir) === dir && process.cwd() === dir, 'unexpected installed framebuffer directory');
        captureFile = dir + '/target-rfb.ppm';
    }
    const result = await framebuffer(WS, socket, origin, wsCookie, tls, name, reference, captureFile);
    verifyDomain(name, uuid, port);
    console.log(JSON.stringify(result));
}

if (require.main === module) main().catch(error => { console.error('Console frame check failed: ' + error.message); process.exitCode = 1; });
module.exports = { loadImage, receiptRoute, framebuffer };
