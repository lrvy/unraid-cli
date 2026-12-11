'use strict';

// Verify the stock spice-html5 main-channel LinkReply on the specific, private
// WebGUI session. Stop before SPICE ticket authentication or opening channels.
const fs = require('node:fs');
const https = require('node:https');
const crypto = require('node:crypto');
const { execFileSync } = require('node:child_process');
const { loadImage } = require('./read-frame.cjs');

function check(ok, message) {
    if (!ok) throw new Error(message);
}

function receiptRoute(origin, receipt, uuid, name) {
    check(origin.protocol === 'https:' && ['127.0.0.1','[::1]'].includes(origin.hostname) && origin.port === '38080'
        && origin.href === origin.origin + '/', 'expected the private loopback TLS origin');
    check(receipt.action === 'vm.console.open' && receipt.status === 'succeeded'
        && receipt.results?.length === 1 && receipt.results[0].status === 'succeeded', 'invalid console receipt');
    const evidence = receipt.results[0].evidence, values = evidence?.values;
    check(evidence?.ref === uuid && values?.protocol === 'spice' && values.authentication === 'webui_session',
        'wrong receipt target or protocol');
    const page = new URL(values.webui_path, origin);
    check(page.origin === origin.origin && !page.username && !page.password && !page.hash
        && page.pathname === '/plugins/dynamix.vm.manager/spice.html', 'unexpected SPICE WebGUI page');
    const query = page.searchParams;
    for (const key of query.keys()) {
        check(['autoconnect','host','port','vmname'].includes(key) && query.getAll(key).length === 1,
            'unexpected SPICE WebGUI parameter');
    }
    const host = query.get('host'), route = query.get('port');
    check(query.get('autoconnect') === 'true' && query.get('vmname') === name && host === origin.host,
        'wrong SPICE WebGUI target');
    const match = /^\/wsproxy\/([1-9]\d{0,4})\/$/.exec(route);
    check(match && Number(match[1]) <= 65535, 'invalid SPICE WebSocket proxy path');
    // Stock spice.html reads its host and port inputs and concatenates these
    // directly. For HTTPS the scheme is wss:// and port is a relative path.
    const socket = new URL('wss://' + host + route);
    check(socket.host === origin.host && socket.pathname === route, 'unexpected WebSocket authority');
    return { page, socket, port: Number(match[1]) };
}

function verifyDomain(uuid, name, port) {
    check(/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(uuid)
        && /^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(name), 'invalid private domain identity');
    const virsh = (...args) => execFileSync('virsh', ['--connect', 'qemu:///system', ...args], {
        timeout: 5000, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore']
    }).trim();
    check(virsh('domuuid', name) === uuid && ['running', 'paused'].includes(virsh('domstate', uuid)),
        'expected the live private domain');
    const xml = virsh('dumpxml', uuid);
    const tags = (xml.match(/<graphics\b[^>]*>/g) || []).filter(t => /\btype=['"]spice['"]/.test(t));
    check(tags.length === 1 && Number(tags[0].match(/\bport=['"](\d+)['"]/)?.[1]) === port,
        'SPICE receipt port differs from live domain XML');
}

function cookies(jar, url) {
    const items = [];
    for (const row of jar.split(/\r?\n/)) {
        if (!row || (row.startsWith('#') && !row.startsWith('#HttpOnly_'))) continue;
        const f = row.replace(/^#HttpOnly_/, '').split('\t');
        if (f.length !== 7 || !(f[0] === url.hostname || (url.hostname === '[::1]' && f[0] === '::1')) || !f[5] || !f[6] || /[\x00-\x20;\x7f]/.test(f[5] + f[6])) continue;
        if (!(Number(f[4]) === 0 || Number(f[4]) > Date.now() / 1000)) continue;
        if (url.pathname === f[2] || url.pathname.startsWith(f[2].endsWith('/') ? f[2] : f[2] + '/')) {
            items.push(f[5] + '=' + f[6]);
        }
    }
    check(items.length, 'the logged-in WebGUI jar has no matching cookie');
    return items.join('; ');
}

async function checkPage(url, cookie, ca) {
    const res = await new Promise((resolve, reject) => {
        const req = https.get(url, { ca, rejectUnauthorized: true, headers: { Cookie: cookie } }, resolve);
        req.on('error', reject);
        req.setTimeout(8000, () => req.destroy(new Error('WebGUI request timed out')));
    });
    const chunks = []; let bytes = 0;
    check(res.statusCode === 200, 'WebGUI did not return the SPICE page');
    for await (const part of res) {
        bytes += part.length;
        check(bytes <= 256 * 1024, 'oversize WebGUI response');
        chunks.push(part);
    }
    const html = Buffer.concat(chunks).toString();
    check(html.includes('<title>Spice Javascript client</title>') && html.includes('<base href="spice/">')
        && html.includes("from './src/main.js'") && html.includes('id="spice-screen"'), 'unexpected WebGUI page body');
}

function mainLinkRequest() {
    const p = Buffer.alloc(16 + 26);
    p.write('REDQ', 0, 'ascii');
    p.writeUInt32LE(2, 4); p.writeUInt32LE(2, 8); p.writeUInt32LE(26, 12);
    // New connection, main channel (1), instance zero. These are exactly the
    // capability words the stock spiceconn.js sends for a main connection.
    p[20] = 1;
    p.writeUInt32LE(1, 22); p.writeUInt32LE(1, 26); p.writeUInt32LE(18, 30);
    p.writeUInt32LE(9, 34);  // protocol auth selection and mini-header
    p.writeUInt32LE(4, 38);  // agent connected tokens
    return p;
}

function checkLinkReply(buffer) {
    if (buffer.length < 16) return null;
    check(buffer.toString('ascii', 0, 4) === 'REDQ'
        && buffer.readUInt32LE(4) === 2 && buffer.readUInt32LE(8) === 2, 'unexpected SPICE protocol header');
    const size = buffer.readUInt32LE(12);
    const capsHeader = 4 + 162; // error + fixed 1024-bit DER SubjectPublicKeyInfo
    const fixed = capsHeader + 12;
    check(size >= fixed && size <= 65536, 'invalid SPICE LinkReply size');
    if (buffer.length < 16 + size) return null;
    check(buffer.length === 16 + size, 'unexpected data following single SPICE LinkReply');
    const body = buffer.subarray(16);
    check(body.readUInt32LE(0) === 0, 'SPICE server rejected the main-channel link');
    const common = body.readUInt32LE(capsHeader), channel = body.readUInt32LE(capsHeader + 4);
    const start = body.readUInt32LE(capsHeader + 8);
    check(common > 0 && channel > 0 && start >= fixed && start + 4 * (common + channel) === size,
        'invalid SPICE LinkReply capabilities');
    const commonWord = body.readUInt32LE(start);
    check((commonWord & 9) === 9, 'negotiated SPICE link lacks stock client capabilities');
    const pubkey = body.subarray(4, capsHeader);
    const key = crypto.createPublicKey({ key: pubkey, format:'der', type:'spki' });
    check(key.asymmetricKeyType === 'rsa' && key.asymmetricKeyDetails.modulusLength === 1024
          && key.export({ format:'der', type:'spki' }).equals(pubkey), 'invalid SPICE ticket public key');
    return { protocol: 'SPICE 2.2', channel: 'main', link_status: 0, link_reply_bytes: size,
        common_capability_words: common, channel_capability_words: channel };
}

async function verifyLink(WS, url, origin, cookie, ca) {
    return new Promise((resolve, reject) => {
        const ws = new WS(url, 'binary', { ca, rejectUnauthorized: true, origin: origin.origin,
            headers: { Cookie: cookie }, followRedirects: false, perMessageDeflate: false,
            handshakeTimeout: 8000, maxPayload: 65552 });
        let data = Buffer.alloc(0), settled = false;
        function finish(error, result) {
            if (settled) return;
            settled = true;
            clearTimeout(timer);
            if (error) { ws.terminate(); reject(error); }
            else { ws.close(1000); resolve(result); }
        }
        const timer = setTimeout(() => finish(new Error('SPICE LinkReply timed out')), 10000);
        ws.on('error', () => finish(new Error('SPICE WebSocket TLS or upgrade failed')));
        ws.on('close', () => finish(new Error('SPICE WebSocket closed before a valid LinkReply')));
        ws.on('open', () => {
            if (ws.protocol !== 'binary') return finish(new Error('missing stock binary WebSocket subprotocol'));
            ws.send(mainLinkRequest());
        });
        ws.on('message', (chunk, binary) => {
            try {
                check(binary && data.length + chunk.length <= 65552, 'invalid SPICE WebSocket payload');
                data = Buffer.concat([data, chunk]);
                const result = checkLinkReply(data);
                if (result) finish(null, result);
            } catch (error) { finish(error); }
        });
    });
}

async function main() {
    const [receiptFile, uuid, referenceFile] = process.argv.slice(2);
    check(process.argv.length === 5, 'expected console receipt, target UUID and virsh screenshot');
    const origin = new URL(process.env.CONSOLE_ORIGIN), name = process.env.CONSOLE_DOMAIN_NAME;
    check(process.env.NODE_TLS_REJECT_UNAUTHORIZED !== '0' && process.env.CONSOLE_CA, 'a verified TLS CA is required');
    const { page, socket, port } = receiptRoute(origin, JSON.parse(fs.readFileSync(receiptFile,'utf8')), uuid, name);
    verifyDomain(uuid, name, port);
    const jar = fs.readFileSync(process.env.CONSOLE_COOKIES, 'utf8'), ca = fs.readFileSync(process.env.CONSOLE_CA);
    await checkPage(page, cookies(jar, page), ca);
    const reference = loadImage(referenceFile);
    const WS = require('/usr/local/unraid-api/node_modules/ws');
    const result = await verifyLink(WS, socket, origin, cookies(jar, socket), ca);
    verifyDomain(uuid, name, port);
    result.libvirt_reference = { width: reference.w, height: reference.h,
        rgb_sha256: crypto.createHash('sha256').update(reference.rgb).digest('hex') };
    console.log(JSON.stringify(result));
}

if (require.main === module) main().catch(error => { console.error('SPICE link check failed: ' + error.message); process.exitCode = 1; });
module.exports = { mainLinkRequest, checkLinkReply, receiptRoute, verifyLink };
