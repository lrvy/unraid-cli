'use strict';

const assert = require('node:assert/strict');
const {spawn} = require('node:child_process');
const {createHash} = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');
const {setTimeout: sleep} = require('node:timers/promises');

const [browser, state, pin] = process.argv.slice(2);
const paths = JSON.parse(fs.readFileSync(path.join(state, 'paths.json')));
const frame = fs.readFileSync(path.join(state, 'reference.ppm'));
const header = /^P6\s+(\d+)\s+(\d+)\s+255\s/.exec(frame.subarray(0, 100).toString('latin1'));
assert.ok(header, 'QEMU reference must be a raw PPM');
const width = Number(header[1]);
const height = Number(header[2]);
const reference = frame.subarray(header[0].length);
assert.equal(reference.length, width * height * 3);

// Chromium's DevTools pipe uses NUL-delimited JSON, with no debugging listener.
const chrome = spawn(browser, [
    '--headless=new', '--remote-debugging-pipe', '--disable-gpu', '--no-first-run',
    '--disable-default-apps', '--no-default-browser-check', '--disable-sync',
    '--disable-background-networking', '--disable-component-update', '--no-proxy-server',
    '--metrics-recording-only', '--disable-extensions', '--disable-breakpad',
    '--user-data-dir=' + path.join(state, 'isolated-chrome-profile'),
    '--ignore-certificate-errors-spki-list=' + pin,
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE [::1], EXCLUDE ::1',
    'about:blank',
], {stdio: ['ignore', 'ignore', 'pipe', 'pipe', 'pipe']});

let serial = 0;
let buffer = Buffer.alloc(0);
let diagnostic = '';
const pending = new Map();
const sessions = new Map();

chrome.stderr.on('data', chunk => { diagnostic = (diagnostic + chunk.toString()).slice(-1000); });
chrome.on('exit', (code, signal) => {
    for (const waiter of pending.values()) {
        waiter.reject(new Error(`Chromium exited (${code}, ${signal}): ${diagnostic}`));
    }
    pending.clear();
});

function message(packet) {
    if (packet.id) {
        const waiter = pending.get(packet.id);
        if (!waiter) return;
        pending.delete(packet.id);
        if (packet.error) waiter.reject(new Error(JSON.stringify(packet.error)));
        else waiter.resolve(packet.result);
        return;
    }
    const observed = sessions.get(packet.sessionId);
    if (!observed) return;
    if (packet.method === 'Network.webSocketCreated') observed.urls.push(packet.params.url);
    if (packet.method === 'Network.webSocketHandshakeResponseReceived') {
        observed.codes.push(packet.params.response.status);
    }
    if (packet.method === 'Runtime.exceptionThrown') observed.errors.push(packet.params.exceptionDetails.text);
}

chrome.stdio[4].on('data', chunk => {
    buffer = Buffer.concat([buffer, chunk]);
    let end;
    while ((end = buffer.indexOf(0)) !== -1) {
        message(JSON.parse(buffer.subarray(0, end)));
        buffer = buffer.subarray(end + 1);
    }
});

function call(method, params = {}, sessionId) {
    const id = ++serial;
    return new Promise((resolve, reject) => {
        const timer = setTimeout(() => {
            pending.delete(id);
            reject(new Error('DevTools timed out on ' + method));
        }, 15000);
        pending.set(id, {
            resolve(result) { clearTimeout(timer); resolve(result); },
            reject(error) { clearTimeout(timer); reject(error); },
        });
        chrome.stdio[3].write(JSON.stringify({id, method, params, sessionId}) + '\0');
    });
}

async function evaluate(sessionId, expression) {
    const response = await call('Runtime.evaluate', {expression, returnByValue: true}, sessionId);
    if (response.exceptionDetails) throw new Error(response.exceptionDetails.text);
    return response.result.value;
}

function compare(encoded) {
    const canvas = Buffer.from(encoded, 'base64');
    assert.equal(canvas.length, width * height * 4);
    let lit = 0;
    let matched = 0;
    let matchedLit = 0;
    for (let rgb = 0, rgba = 0; rgb < reference.length; rgb += 3, rgba += 4) {
        const bright = Math.max(reference[rgb], reference[rgb + 1], reference[rgb + 2]) >= 64;
        const difference = Math.max(
            Math.abs(reference[rgb] - canvas[rgba]),
            Math.abs(reference[rgb + 1] - canvas[rgba + 1]),
            Math.abs(reference[rgb + 2] - canvas[rgba + 2]),
        );
        if (bright) lit++;
        if (difference <= 12) {
            matched++;
            if (bright) matchedLit++;
        }
    }
    assert.ok(lit > 200, 'QEMU reference needs visible foreground pixels');
    return {width, height, lit, matched, matchedLit, total: width * height};
}

// Execute as a browser-side read of the stock renderer. Calling toString() here
// avoids interpolating the test output or any user input as JavaScript source.
function readCanvas(w, h, png) {
    const canvas = Array.from(document.querySelectorAll('#spice-screen canvas'))
        .find(c => c.width === w && c.height === h);
    if (!canvas) return null;
    if (png) return canvas.toDataURL('image/png').split(',')[1];
    const pixels = canvas.getContext('2d').getImageData(0, 0, w, h).data;
    let data = '';
    for (let pos = 0; pos < pixels.length; pos += 32768) {
        data += String.fromCharCode(...pixels.subarray(pos, pos + 32768));
    }
    return btoa(data);
}

async function witness(row) {
    const page = new URL(row.webui_path, row.origin);
    assert.equal(page.origin, row.origin);
    assert.equal(page.pathname, '/plugins/dynamix.vm.manager/spice.html');
    assert.equal(page.searchParams.get('host'), page.host);
    const socket = (page.protocol === 'https:' ? 'wss://' : 'ws://') + page.host + page.searchParams.get('port');
    const {targetId} = await call('Target.createTarget', {url: 'about:blank'});
    const {sessionId} = await call('Target.attachToTarget', {targetId, flatten: true});
    const observed = {urls: [], codes: [], errors: []};
    sessions.set(sessionId, observed);
    try {
        for (const domain of ['Network', 'Runtime', 'Page']) await call(domain + '.enable', {}, sessionId);
        const navigation = await call('Page.navigate', {url: page.href}, sessionId);
        assert.ok(!navigation.errorText, 'navigation failed: ' + navigation.errorText);
        const capture = png => evaluate(sessionId, `(${readCanvas})(${width}, ${height}, ${png})`);
        let good;
        for (const deadline = Date.now() + 24000; Date.now() < deadline;) {
            await sleep(220);
            const pixels = await capture(false);
            if (!pixels) continue;
            const result = compare(pixels);
            if (result.matched / result.total >= 0.995 && result.matchedLit / result.lit >= 0.98) {
                good = result;
                break;
            }
        }
        assert.ok(good, 'stock canvas failed to match QEMU: ' + JSON.stringify(observed));
        assert.equal(await evaluate(sessionId, 'location.origin'), page.origin);
        assert.ok(observed.urls.length >= 2 && observed.urls.every(url => url === socket));
        assert.ok(observed.codes.length >= 2 && observed.codes.every(code => code === 101));
        const result = {origin: page.origin, socket, run_id: row.run_id, websocketCount: observed.codes.length, ...good};
        console.log('SPICE_BROWSER ' + JSON.stringify(result));
        const preview = path.join(state, 'spice-frame.png');
        if (!fs.existsSync(preview)) fs.writeFileSync(preview, Buffer.from(await capture(true), 'base64'));
        return result;
    } finally {
        sessions.delete(sessionId);
        await call('Target.closeTarget', {targetId});
        await sleep(300);
    }
}

async function main() {
    const version = await call('Browser.getVersion');
    const digest = createHash('sha256').update(frame).digest('hex');
    console.log(`browser=${version.product} qemu_reference_sha256=${digest}`);
    const results = [];
    for (const row of paths) results.push(await witness(row));
    assert.equal(results.length, 4);
    fs.writeFileSync(path.join(state, 'browser-results.json'), JSON.stringify(results, null, 2) + '\n');
}

main().catch(error => {
    console.error(error.message);
    process.exitCode = 1;
}).finally(async () => {
    try { await call('Browser.close'); }
    finally { chrome.kill(); }
});
