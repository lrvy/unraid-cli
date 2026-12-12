'use strict';

const fs = require('node:fs');
const {spawn} = require('node:child_process');
const {createHash} = require('node:crypto');
const path = require('node:path');
const {setTimeout: sleep} = require('node:timers/promises');

function check(ok, message) {
    if (!ok) throw new Error(message);
}

function consolePage(origin, relative, socketPort) {
    check(origin === 'https://127.0.0.1:38080' || origin === 'https://[::1]:38080', 'unexpected console origin');
    check(typeof relative === 'string' && relative.startsWith('/plugins/dynamix.vm.manager/vnc.html?'), 'unexpected handoff page');
    const page = new URL(relative, origin);
    check(page.origin === origin && page.pathname === '/plugins/dynamix.vm.manager/vnc.html' && !page.hash, 'handoff left the VNC page');
    const q = page.searchParams;
    const keys = [...q.keys()].sort().join(',');
    check(keys === 'autoconnect,host,path,port,resize' && q.get('autoconnect') === 'true' && q.get('resize') === 'scale', 'unexpected noVNC handoff parameters');
    check(/^[1-9]\d{0,4}$/.test(socketPort) && Number(socketPort) <= 65535, 'invalid selected guest WebSocket port');
    // Follow the installed noVNC ui.js form of URL resolution and verify the
    // result against the live domain's independently selected WebSocket port.
    const endpoint = new URL('https://' + q.get('host'));
    endpoint.protocol = 'wss:';
    if (q.get('port')) endpoint.port = q.get('port');
    const proxy = new URL('./' + q.get('path'), endpoint);
    check(proxy.href === 'wss://' + page.host + '/wsproxy/' + socketPort + '/', 'handoff does not address the selected same-origin console');
    return page;
}

function fixtureCookie(jar, hostname) {
    // Stock local_prepend.php hashes HTTP_HOST up to its first colon. For
    // the bracketed IPv6 authority, that literal prefix is the opening '['.
    const name = 'unraid_' + createHash('md5').update(hostname.split(':')[0]).digest('hex');
    const matchHost = host => host === hostname || (hostname === '[::1]' && host === '::1');
    const rows = jar.split(/\r?\n/).filter(line => line.startsWith('#HttpOnly_'))
        .map(line => line.slice('#HttpOnly_'.length).split('\t'))
        .filter(row => row.length === 7 && matchHost(row[0]) && row[5] === name);
    check(rows.length === 1, 'expected exactly one host-scoped HttpOnly WebGUI session cookie from login');
    const [, subdomains, cookiePath, secure, expires, , value] = rows[0];
    check(subdomains === 'FALSE' && cookiePath === '/' && secure === 'TRUE' && expires === '0' && value.length > 0,
          'unexpected WebGUI session cookie attributes');
    return {name, value:{type:'string', value}, domain:hostname, path:'/', secure:true, httpOnly:true, sameSite:'strict'};
}

// Firefox's cookie service accepts its native cookie hostname, while the URL
// parser returns an IPv6 literal in brackets. Ask the browser for the exact
// host-only spelling it uses on this HTTPS origin before importing the jar.
async function ipv6CookieDomain(bidi, context, origin) {
    const login = origin + '/login';
    await bidi.call('browsingContext.navigate', {context, url:login, wait:'complete'});
    const probeName = '__Host-console-format-probe';
    const expression = 'location.href === '+JSON.stringify(login)+
        ' && !!document.querySelector("form input[name=password]")'+
        ' && (document.cookie = "__Host-console-format-probe=1; Path=/; Secure; SameSite=Strict", true)';
    const page = await bidi.call('script.evaluate', {expression, target:{context}, awaitPromise:false});
    check(page.type === 'success' && page.result.value === true, 'normal IPv6 WebGUI login page unavailable');
    const {cookies} = await bidi.call('storage.getCookies', {filter:{name:probeName}});
    check(cookies.length === 1 && cookies[0].secure && cookies[0].path === '/' &&
          ['::1','[::1]'].includes(cookies[0].domain), 'Firefox did not establish a host-only IPv6 cookie');
    const domain = cookies[0].domain;
    await bidi.call('storage.deleteCookies', {filter:{name:probeName,domain,path:'/'}});
    return domain;
}

function screenshotFrame(file) {
    const {w,h,rgb} = require('./read-frame.cjs').loadImage(file);
    let varied = 0;
    for (let p = 3; p < rgb.length; p += 3) {
        if (rgb[p] !== rgb[0] || rgb[p+1] !== rgb[1] || rgb[p+2] !== rgb[2]) varied++;
    }
    check(varied >= 32, 'reference screen has insufficient visible content to identify it');
    return {w, h, hash:createHash('sha256').update(rgb).digest('hex')};
}

function firefox(work) {
    const home = path.join(work, 'home');
    const app = path.join(work, 'squashfs-root');
    const args = ['--reuid', process.env.CONSOLE_BROWSER_UID, '--regid', process.env.CONSOLE_BROWSER_GID, '--clear-groups',
                  '--', path.join(app,'AppRun'), '--headless', '--no-remote', '--profile', path.join(home,'profile'),
                  '--remote-debugging-port', '0', 'about:blank'];
    const child = spawn('/usr/bin/setpriv', args, {cwd:home, detached:true,
        env:{HOME:home, TMPDIR:path.join(home,'tmp'), XDG_RUNTIME_DIR:path.join(home,'runtime'),
             APPDIR:app, PATH:'/usr/local/bin:/usr/bin:/bin', LC_ALL:'C', MOZ_HEADLESS:'1'},
        stdio:['ignore','ignore','pipe']});
    let launchError;
    let diagnostic = '';
    child.on('error', e => { launchError=e; });
    // Only startup diagnostics are retained. They are never taken from the login flow.
    child.stderr.on('data', data => { diagnostic=(diagnostic+data.toString()).slice(-2000); });
    return {
        async endpoint() {
            const status = path.join(home, 'profile', 'WebDriverBiDiServer.json');
            for (const end = Date.now() + 120000; Date.now() < end;) {
                if (launchError || child.exitCode !== null || child.signalCode !== null) {
                    throw new Error('Firefox failed during startup: ' + (launchError?.message || diagnostic || String(child.exitCode || child.signalCode)));
                }
                if (fs.existsSync(status)) {
                    const state = JSON.parse(fs.readFileSync(status));
                    check(['127.0.0.1','localhost','::1'].includes(state.ws_host) && Number.isInteger(state.ws_port) &&
                          state.ws_port > 0 && state.ws_port <= 65535, 'invalid private BiDi listener');
                    return 'ws://' + (state.ws_host === '::1' ? '[::1]' : state.ws_host) + ':' + state.ws_port + '/session';
                }
                await sleep(250);
            }
            throw new Error('timed out waiting for Firefox BiDi startup: ' + diagnostic);
        },
        async stop() {
            diagnostic = '';
            if (!child.pid) return;
            try { process.kill(-child.pid, 'SIGTERM'); } catch(e) { if(e.code !== 'ESRCH') throw e; }
            for (let n=0; n < 30 && child.exitCode === null && child.signalCode === null; n++) await sleep(100);
            try { process.kill(-child.pid, 'SIGKILL'); } catch(e) { if(e.code !== 'ESRCH') throw e; }
        },
    };
}

async function connect(endpoint) {
    const WebSocket = require('/usr/local/unraid-api/node_modules/ws');
    const socket = new WebSocket(endpoint, {handshakeTimeout:10000});
    await new Promise((resolve, reject) => {
        socket.once('open', resolve);
        socket.once('error', reject);
    });
    let id = 0;
    const pending = new Map();
    function failAll() {
        for (const task of pending.values()) task.reject(new Error('Firefox closed its private BiDi connection'));
        pending.clear();
    }
    socket.on('close', failAll);
    socket.on('error', failAll);
    socket.on('message', payload => {
        const msg = JSON.parse(payload);
        const task = pending.get(msg.id);
        if (!task) return;
        pending.delete(msg.id);
        if (msg.type !== 'success') {
            // A response message may echo the submitted value of a cookie.
            task.reject(new Error(task.method + ': ' + (msg.error || 'BiDi command failed')));
        } else {
            task.resolve(msg.result);
        }
    });
    return {
        async call(method, params) {
            const sequence = ++id;
            let timer;
            try {
                return await new Promise((resolve,reject) => {
                    pending.set(sequence,{resolve,reject,method});
                    timer=setTimeout(() => reject(new Error(method + ' timed out')), 60000);
                    socket.send(JSON.stringify({id:sequence,method,params}));
                });
            } finally {
                clearTimeout(timer);
                pending.delete(sequence);
            }
        },
        close() { socket.terminate(); },
    };
}

// Executed only in the content document of the approved console tab.
// The scaled CSS size is unrelated to the backing framebuffer dimensions.
async function canvasState(expectedURL, w, h) {
    if (location.href !== expectedURL) return 'wrong-document';
    if (!document.documentElement.classList.contains('noVNC_connected')) return 'waiting-for-connection';
    const nodes = document.querySelectorAll('#noVNC_container canvas');
    if (nodes.length !== 1) return 'waiting-for-canvas';
    const c = nodes[0];
    if (c.width !== w || c.height !== h) return 'canvas-size-' + c.width + 'x' + c.height;
    const rgba = c.getContext('2d').getImageData(0,0,w,h).data;
    const rgb = new Uint8Array(w*h*3);
    for (let src=0,dst=0; src<rgba.length; src+=4) {
        rgb[dst++]=rgba[src]; rgb[dst++]=rgba[src+1]; rgb[dst++]=rgba[src+2];
    }
    const sum = new Uint8Array(await crypto.subtle.digest('SHA-256',rgb));
    return Array.from(sum, v => v.toString(16).padStart(2,'0')).join('');
}

async function main() {
    const env=process.env;
    const installed = env.CONSOLE_INSTALLED_CHROOT === '1' && __dirname === '/fixture' &&
        fs.existsSync('/fixture/browser-enabled') && fs.existsSync('/exchange/ready') &&
        fs.readFileSync('/proc/self/mountinfo', 'utf8').includes(' - tmpfs unraid-cli-console-root ');
    check(process.platform==='linux' && (installed || fs.readFileSync('/proc/cmdline','utf8').trim().split(/\s+/).includes('unraid_cli_console_acceptance=1')),
          'requires the isolated console acceptance environment');
    const page=consolePage(env.CONSOLE_ORIGIN,env.CONSOLE_PATH,env.CONSOLE_WEBSOCKET);
    const cookie=fixtureCookie(fs.readFileSync(env.CONSOLE_COOKIES,'utf8'),page.hostname);
    const reference=screenshotFrame(env.CONSOLE_PPM);
    const browser=firefox(env.CONSOLE_BROWSER_WORK);
    let bidi;
    try {
        bidi=await connect(await browser.endpoint());
        const session=await bidi.call('session.new',{capabilities:{alwaysMatch:{acceptInsecureCerts:false}}});
        check(session.capabilities.browserName.toLowerCase()==='firefox' && session.capabilities.acceptInsecureCerts===false,
              'unexpected browser or TLS certificate policy');
        const {context}=await bidi.call('browsingContext.create',{type:'tab'});
        if (page.hostname === '[::1]') cookie.domain = await ipv6CookieDomain(bidi,context,page.origin);
        await bidi.call('storage.setCookie',{cookie});
        await bidi.call('browsingContext.navigate',{context,url:page.href,wait:'complete'});
        const expression='('+canvasState.toString()+')('+JSON.stringify(page.href)+','+reference.w+','+reference.h+')';
        let observed='no canvas observation';
        for (const end=Date.now()+120000; Date.now()<end;) {
            const answer=await bidi.call('script.evaluate',{expression,target:{context},awaitPromise:true,userActivation:false});
            check(answer.type==='success' && answer.result?.type==='string', 'Firefox could not read the WebGUI canvas');
            observed=answer.result.value;
            check(observed!=='wrong-document', 'normal authenticated navigation did not reach the selected WebGUI console');
            if (observed===reference.hash) {
                console.log('PASS Firefox '+session.capabilities.browserVersion+' authenticated noVNC canvas matched virsh screenshot: '+
                            reference.w+'x'+reference.h+' RGB SHA-256 '+observed);
                await bidi.call('session.end',{});
                return;
            }
            await sleep(750);
        }
        throw new Error('noVNC framebuffer did not match virsh screenshot: '+observed+', expected '+reference.hash);
    } finally {
        if (bidi) bidi.close();
        await browser.stop();
    }
}

if (require.main===module) {
    main().catch(e => { console.error('Firefox console acceptance:',e.message); process.exitCode=1; });
}
module.exports = {consolePage,fixtureCookie,screenshotFrame};
