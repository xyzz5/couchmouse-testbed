// CheeseBoard phase 0 prototype: the phone side.
//
// There is no signaling server. The QR code (or the PIN form) gives this page
// everything it needs: the PC's address, its ICE username and password, and
// its certificate fingerprint. The page sets its own ICE credentials to the
// PC's, so the PC already knows them, and builds the PC's answer itself.
'use strict';

// Fixed certificate used by every PC in PIN mode. It is public on purpose:
// in PIN mode the comparison code is what proves nobody is in the middle.
const PIN_MODE_FP = 'f436e665c5b7d58a78d9369bbdaa8d679dad8ceed63235351b845e871c4fefa3';
const COMPARE_LABEL = 'cheeseboard-compare-v1';

// Message types. Keep in sync with server/session.go.
const MSG_MOVE = 0x01, MSG_SCROLL = 0x02, MSG_PING = 0x03, MSG_PONG = 0x04;
const MSG_BUTTONS = 0x10, MSG_TEXT = 0x11, MSG_KEYS = 0x12;
const KEY_ENTER = 0x28, KEY_BACKSPACE = 0x2a, KEY_ESCAPE = 0x29, KEY_TAB = 0x2b;
const KEY_RIGHT = 0x4f, KEY_LEFT = 0x50, KEY_DOWN = 0x51, KEY_UP = 0x52;

const PING_EVERY_MS = 20;
const POINTER_GAIN = 1.6;
const SCROLL_UNITS_PER_PX = 4; // 120 units is one wheel notch

const $ = (id) => document.getElementById(id);
const t0 = performance.now();
const nowMs = () => Math.floor(performance.now()) >>> 0;

// ---------- log ----------
function log(msg) {
  const line = `[${((performance.now() - t0) / 1000).toFixed(2).padStart(7)}s] ${msg}`;
  const el = $('log');
  el.textContent += line + '\n';
  el.scrollTop = el.scrollHeight;
  console.log(line);
}
function setStatus(text, kind, sub) {
  const el = $('status');
  el.textContent = text;
  el.className = kind || '';
  $('substatus').textContent = sub || '';
}

// ---------- config ----------
function parseFragment() {
  if (!location.hash || location.hash.length < 2) return null;
  const q = new URLSearchParams(location.hash.slice(1));
  const cfg = {
    mode: 'qr', ip: q.get('ip'), port: Number(q.get('port')),
    ufrag: q.get('u'), pwd: q.get('p'), fp: (q.get('fp') || '').toLowerCase(),
  };
  if (q.get('v') !== '1' || !cfg.ip || !cfg.port || !cfg.ufrag || !cfg.pwd || !/^[0-9a-f]{64}$/.test(cfg.fp)) {
    log('QR link is incomplete or from a newer version');
    return null;
  }
  return cfg;
}
function pinConfig(ip, port, pin) {
  return { mode: 'pin', ip, port: Number(port), ufrag: 'cbpin' + pin, pwd: 'cheeseboardpinmodepw' + pin, fp: PIN_MODE_FP };
}
function saveLast(cfg) {
  try { localStorage.setItem('cb-last', JSON.stringify(cfg)); } catch (e) { /* private mode */ }
}
function loadLast() {
  try { return JSON.parse(localStorage.getItem('cb-last') || 'null'); } catch (e) { return null; }
}

// ---------- helpers ----------
function hexToBytes(hex) {
  const out = new Uint8Array(hex.length / 2);
  for (let i = 0; i < out.length; i++) out[i] = parseInt(hex.substr(i * 2, 2), 16);
  return out;
}
function colonHex(hex) {
  return hex.toUpperCase().match(/../g).join(':');
}
async function comparisonCode(serverHex, phoneHex) {
  const label = new TextEncoder().encode(COMPARE_LABEL);
  const s = hexToBytes(serverHex), p = hexToBytes(phoneHex);
  const buf = new Uint8Array(label.length + 64);
  buf.set(label, 0); buf.set(s, label.length); buf.set(p, label.length + 32);
  const sum = new DataView(await crypto.subtle.digest('SHA-256', buf));
  return String(sum.getUint32(0) % 1000000).padStart(6, '0');
}
function deviceName() {
  const ua = navigator.userAgent;
  const device = /iPhone/.test(ua) ? 'iPhone' : /iPad/.test(ua) ? 'iPad' : /Android/.test(ua) ? 'Android phone' : 'Browser';
  const browser = /CriOS|Chrome/.test(ua) ? 'Chrome' : /FxiOS|Firefox/.test(ua) ? 'Firefox' : /Safari/.test(ua) ? 'Safari' : 'web';
  const standalone = window.navigator.standalone || matchMedia('(display-mode: standalone)').matches;
  return `${device} ${browser}${standalone ? ' (Home Screen)' : ''}`;
}

// ---------- connection ----------
let pc = null, control = null, input = null, motion = null;
let cfg = null, ready = false, closing = false;

async function connect(config) {
  disconnect(true);
  cfg = config;
  closing = false;
  ready = false;
  if (cfg.mode !== 'ws') saveLast(cfg);
  $('connect-panel').classList.add('hidden');
  setStatus('Connecting…', '', `${cfg.ip}:${cfg.port} (${modeLabel()})`);
  log(`connecting to ${cfg.ip}:${cfg.port} in ${cfg.mode} mode`);
  resetStats();
  if (cfg.mode === 'ws') { connectWebSocket(); return; }

  try {
    pc = new RTCPeerConnection({ iceServers: [] });
    control = pc.createDataChannel('control');
    input = pc.createDataChannel('input');
    motion = pc.createDataChannel('motion', { ordered: false, maxRetransmits: 0 });
    for (const dc of [control, input, motion]) dc.binaryType = 'arraybuffer';

    pc.onconnectionstatechange = () => {
      log(`connection ${pc.connectionState}`);
      if (pc.connectionState === 'failed') fail('Could not reach the PC', 'Check the address, that both are on the same Wi-Fi, and that UDP ' + cfg.port + ' is open in the PC firewall.');
      if (pc.connectionState === 'disconnected' || pc.connectionState === 'closed') fail('Disconnected');
    };
    control.onopen = onControlOpen;
    control.onmessage = (e) => onControl(JSON.parse(e.data));
    control.onclose = () => { if (!closing) fail('Disconnected'); };
    motion.onmessage = (e) => onMotion(new DataView(e.data));

    const offer = await pc.createOffer();
    // Use the PC's ICE credentials as our own. The PC's ICE-lite agent then
    // recognises our connectivity checks without any signaling.
    let sdp = offer.sdp
      .replace(/^a=ice-ufrag:.*$/gm, 'a=ice-ufrag:' + cfg.ufrag)
      .replace(/^a=ice-pwd:.*$/gm, 'a=ice-pwd:' + cfg.pwd);
    await pc.setLocalDescription({ type: 'offer', sdp });

    const local = pc.localDescription.sdp;
    const mid = (local.match(/^a=mid:(.*)$/m) || [])[1] || '0';
    const fpLine = local.match(/^a=fingerprint:sha-256 (.*)$/mi);
    if (!fpLine) throw new Error('browser did not offer a sha-256 certificate');
    cfg.phoneFp = fpLine[1].replace(/:/g, '').trim().toLowerCase();

    const answer = [
      'v=0',
      `o=- 1 1 IN IP4 ${cfg.ip}`,
      's=-',
      't=0 0',
      `a=group:BUNDLE ${mid}`,
      'a=ice-lite',
      `m=application ${cfg.port} UDP/DTLS/SCTP webrtc-datachannel`,
      `c=IN IP4 ${cfg.ip}`,
      `a=mid:${mid}`,
      `a=ice-ufrag:${cfg.ufrag}`,
      `a=ice-pwd:${cfg.pwd}`,
      `a=fingerprint:sha-256 ${colonHex(cfg.fp)}`,
      'a=setup:passive',
      'a=sctp-port:5000',
      'a=max-message-size:262144',
      `a=candidate:1 1 udp 2130706431 ${cfg.ip} ${cfg.port} typ host`,
      'a=end-of-candidates',
      '',
    ].join('\r\n');
    await pc.setRemoteDescription({ type: 'answer', sdp: answer });
    log('offer and answer set; waiting for the encrypted connection');
  } catch (err) {
    log('setup error: ' + (err && err.message || err));
    fail('This browser refused the connection setup', String(err && err.message || err));
  }
}

function modeLabel() {
  return cfg.mode === 'qr' ? 'WebRTC, QR mode' : cfg.mode === 'pin' ? 'WebRTC, PIN mode' : 'WebSocket, unencrypted';
}

// WebSocket comparison mode: one TCP stream carries everything. The three
// "channels" below are views of it, so the rest of the page is unchanged.
function connectWebSocket() {
  const ws = new WebSocket(`ws://${location.host}/ws`);
  ws.binaryType = 'arraybuffer';
  const view = { get readyState() { return ws.readyState === 1 ? 'open' : 'closed'; }, send: (d) => ws.send(d) };
  control = view; input = view; motion = view;
  pc = { close: () => ws.close() };
  ws.onopen = onControlOpen;
  ws.onmessage = (e) => {
    if (typeof e.data === 'string') onControl(JSON.parse(e.data));
    else onMotion(new DataView(e.data));
  };
  ws.onerror = () => log('WebSocket error');
  ws.onclose = () => { if (!closing) fail('Disconnected'); };
}

async function onControlOpen() {
  if (cfg.mode === 'ws') {
    log('WebSocket open (unencrypted)');
    $('code').textContent = 'none';
  } else {
    log('encrypted connection open (DTLS, certificate pinned)');
    const code = await comparisonCode(cfg.fp, cfg.phoneFp);
    $('code').textContent = code.slice(0, 3) + ' ' + code.slice(3);
  }
  setStatus('Connected, pairing…', '', 'Waiting for the PC');
  send(control, JSON.stringify({ t: 'hello', mode: cfg.mode, name: deviceName() }));
  startPings();
}

function onControl(msg) {
  log('PC: ' + JSON.stringify(msg));
  switch (msg.t) {
    case 'awaiting-approval':
      if (cfg.mode === 'ws') {
        // Nothing to compare without encryption; only the PC approves.
        send(control, JSON.stringify({ t: 'confirm' }));
        setStatus('Approve on the PC', '', 'Type y in the terminal');
        break;
      }
      $('pair-panel').classList.remove('hidden');
      $('match').disabled = false;
      $('pair-note').textContent = 'Approve on the PC too. Input starts once both sides agree.';
      setStatus('Compare the codes', '', 'On the phone and on the PC');
      break;
    case 'approved':
      $('pair-note').textContent = 'The PC approved.';
      break;
    case 'ready':
      ready = true;
      $('pair-panel').classList.add('hidden');
      $('input-panel').classList.remove('hidden');
      setStatus('Paired', 'ok', `${cfg.ip} · ${modeLabel()}${cfg.mode === 'ws' ? ' (comparison only)' : ' · end-to-end encrypted'}`);
      break;
    case 'error':
      fail(msg.msg || 'The PC refused', msg.code === 'mouse_in_use' ? 'Another device is using the mouse. Try again when it disconnects.' : '');
      break;
  }
}

function fail(text, sub) {
  if (closing) return;
  log('stopped: ' + text);
  disconnect(true);
  setStatus(text, 'bad', sub || '');
}

function disconnect(silent) {
  closing = true;
  ready = false;
  stopPings();
  if (control && control.readyState === 'open') {
    try { control.send(JSON.stringify({ t: 'bye' })); } catch (e) { /* closing */ }
  }
  if (pc) { try { pc.close(); } catch (e) { /* closed */ } }
  pc = control = input = motion = null;
  buttons = 0;
  for (const b of document.querySelectorAll('.mouse-buttons button')) b.classList.remove('held');
  $('pair-panel').classList.add('hidden');
  $('input-panel').classList.add('hidden');
  $('connect-panel').classList.remove('hidden');
  showReconnect();
  if (!silent) setStatus('Not connected');
}

function send(dc, data) {
  if (dc && dc.readyState === 'open') {
    try { dc.send(data); return true; } catch (e) { log('send failed: ' + e.message); }
  }
  return false;
}

// ---------- frames ----------
let moveSeq = 0, inputSeq = 0, scrollSeq = 0, pingSeq = 0;
let buttons = 0;

function frame(type, size) {
  const buf = new ArrayBuffer(size);
  const v = new DataView(buf);
  v.setUint8(0, type);
  return [buf, v];
}
function clamp16(n) { return Math.max(-32768, Math.min(32767, Math.round(n))); }

function sendMove(dxPx, dyPx) {
  const [buf, v] = frame(MSG_MOVE, 14);
  v.setUint32(1, ++moveSeq >>> 0, true);
  v.setUint32(5, nowMs(), true);
  v.setInt16(9, clamp16(dxPx * 16), true);
  v.setInt16(11, clamp16(dyPx * 16), true);
  v.setUint8(13, buttons);
  if (send(motion, buf)) movesSent++;
}
function sendScroll(units) {
  const [buf, v] = frame(MSG_SCROLL, 13);
  v.setUint32(1, ++scrollSeq >>> 0, true);
  v.setUint32(5, nowMs(), true);
  v.setInt16(9, clamp16(units), true);
  v.setInt16(11, 0, true);
  send(motion, buf);
}
function sendButtons() {
  const [buf, v] = frame(MSG_BUTTONS, 6);
  v.setUint32(1, ++inputSeq >>> 0, true);
  v.setUint8(5, buttons);
  send(input, buf);
}
function sendKeys(mods, keys) {
  const [buf, v] = frame(MSG_KEYS, 12);
  v.setUint32(1, ++inputSeq >>> 0, true);
  v.setUint8(5, mods);
  keys.slice(0, 6).forEach((k, i) => v.setUint8(6 + i, k));
  send(input, buf);
}
function tapKey(code) {
  sendKeys(0, [code]);
  sendKeys(0, []);
}
function sendText(text) {
  const bytes = new TextEncoder().encode(text);
  const buf = new Uint8Array(bytes.length + 1);
  buf[0] = MSG_TEXT;
  buf.set(bytes, 1);
  send(input, buf.buffer);
}
function setButton(bit, down) {
  const next = down ? (buttons | bit) : (buttons & ~bit);
  if (next === buttons) return;
  buttons = next;
  sendButtons();
  for (const b of document.querySelectorAll('.mouse-buttons button')) {
    b.classList.toggle('held', (buttons & Number(b.dataset.bit)) !== 0);
  }
}
function releaseAll(why) {
  if (buttons) { buttons = 0; sendButtons(); }
  sendKeys(0, []);
  for (const b of document.querySelectorAll('.mouse-buttons button')) b.classList.remove('held');
  if (why) log('released everything: ' + why);
}

// ---------- pings and stats ----------
// Every ping is answered by the PC on the same path movement takes. Results
// cover the last 30 seconds so runs on different transports compare fairly.
const WINDOW_MS = 30000, LOST_AFTER_MS = 1000, SLOW_MS = 50;
let pingTimer = null, statsTimer = null, movesSent = 0;
const sentPings = new Map(); // seq -> time sent
let samples = []; // {at, rtt} with rtt = null for a lost ping
let statsStart = 0;

function resetStats() {
  samples = [];
  sentPings.clear();
  statsStart = performance.now();
  for (const id of ['st-p50', 'st-p99', 'st-max', 'st-loss', 'st-slow', 'st-rate']) $(id).textContent = '-';
}
function startPings() {
  stopPings();
  resetStats();
  pingTimer = setInterval(() => {
    const [buf, v] = frame(MSG_PING, 9);
    const seq = ++pingSeq >>> 0;
    v.setUint32(1, seq, true);
    v.setUint32(5, nowMs(), true);
    if (send(motion, buf)) sentPings.set(seq, performance.now());
  }, PING_EVERY_MS);
  statsTimer = setInterval(showStats, 1000);
}
function stopPings() {
  clearInterval(pingTimer); clearInterval(statsTimer);
  pingTimer = statsTimer = null;
}
function onMotion(v) {
  if (v.byteLength < 9 || v.getUint8(0) !== MSG_PONG) return;
  const seq = v.getUint32(1, true);
  const sent = sentPings.get(seq);
  if (sent === undefined) return;
  sentPings.delete(seq);
  const now = performance.now();
  samples.push({ at: now, rtt: now - sent });
}
function summary() {
  const now = performance.now();
  for (const [seq, at] of sentPings) {
    if (now - at > LOST_AFTER_MS) { sentPings.delete(seq); samples.push({ at: now, rtt: null }); }
  }
  samples = samples.filter((x) => now - x.at <= WINDOW_MS);
  const rtts = samples.filter((x) => x.rtt !== null).map((x) => x.rtt).sort((a, b) => a - b);
  const lost = samples.length - rtts.length;
  const pick = (q) => rtts.length ? rtts[Math.min(rtts.length - 1, Math.floor(q * rtts.length))] : NaN;
  return {
    seconds: Math.min(WINDOW_MS, now - statsStart) / 1000,
    count: samples.length,
    p50: pick(0.5), p95: pick(0.95), p99: pick(0.99), max: rtts.length ? rtts[rtts.length - 1] : NaN,
    lossPct: samples.length ? 100 * lost / samples.length : NaN,
    slow: rtts.filter((r) => r > SLOW_MS).length,
  };
}
const fmt = (n) => Number.isNaN(n) ? '-' : n.toFixed(n < 100 ? 1 : 0);
function showStats() {
  const s = summary();
  $('st-p50').textContent = fmt(s.p50);
  $('st-p99').textContent = fmt(s.p99);
  $('st-max').textContent = fmt(s.max);
  $('st-loss').textContent = Number.isNaN(s.lossPct) ? '-' : s.lossPct.toFixed(1) + '%';
  $('st-slow').textContent = String(s.slow);
  $('st-rate').textContent = String(movesSent);
  $('st-window').textContent = `Last ${s.seconds.toFixed(0)} s · ${s.count} pings · ${modeLabel()}`;
  movesSent = 0;
}
function resultLine() {
  const s = summary();
  return `${modeLabel()} | ${s.seconds.toFixed(0)} s, ${s.count} pings | RTT ms p50 ${fmt(s.p50)}, p95 ${fmt(s.p95)}, p99 ${fmt(s.p99)}, max ${fmt(s.max)} | loss ${fmt(s.lossPct)}% | over ${SLOW_MS} ms: ${s.slow} | ${deviceName()} | ${new Date().toLocaleString()}`;
}

// ---------- touchpad ----------
const pointers = new Map(); // id -> {x, y, startX, startY, startT}
let pendX = 0, pendY = 0, pendScroll = 0, frameQueued = false, maxPointers = 0;

function queueFlush() {
  if (frameQueued) return;
  frameQueued = true;
  requestAnimationFrame(() => {
    frameQueued = false;
    if (!ready) { pendX = pendY = pendScroll = 0; return; }
    if (pendX || pendY) { sendMove(pendX, pendY); pendX = pendY = 0; }
    const whole = Math.trunc(pendScroll);
    if (whole) { sendScroll(whole); pendScroll -= whole; }
  });
}

function setupPad() {
  const pad = $('pad');
  pad.addEventListener('pointerdown', (e) => {
    try { pad.setPointerCapture(e.pointerId); } catch (_) { /* synthetic pointer */ }
    pointers.set(e.pointerId, { x: e.clientX, y: e.clientY, startX: e.clientX, startY: e.clientY, startT: performance.now() });
    maxPointers = Math.max(maxPointers, pointers.size);
    e.preventDefault();
  });
  pad.addEventListener('pointermove', (e) => {
    const p = pointers.get(e.pointerId);
    if (!p) return;
    const events = e.getCoalescedEvents ? e.getCoalescedEvents() : [e];
    let dx = 0, dy = 0;
    let lx = p.x, ly = p.y;
    for (const ev of events.length ? events : [e]) { dx += ev.clientX - lx; dy += ev.clientY - ly; lx = ev.clientX; ly = ev.clientY; }
    p.x = e.clientX; p.y = e.clientY;
    if (pointers.size === 1) {
      pendX += dx * POINTER_GAIN;
      pendY += dy * POINTER_GAIN;
    } else if (pointers.size === 2) {
      // Each finger contributes half, so two fingers moving together scroll
      // by the distance they moved. Natural scrolling: content follows fingers.
      pendScroll += (dy / 2) * SCROLL_UNITS_PER_PX;
    }
    queueFlush();
    e.preventDefault();
  });
  const up = (e) => {
    const p = pointers.get(e.pointerId);
    if (!p) return;
    pointers.delete(e.pointerId);
    const moved = Math.hypot(e.clientX - p.startX, e.clientY - p.startY);
    const quick = performance.now() - p.startT < 220;
    if (pointers.size === 0) {
      if (quick && moved < 10 && ready) {
        // One finger tap = left click, two finger tap = right click.
        const bit = maxPointers >= 2 ? 2 : 1;
        setButton(bit, true);
        setButton(bit, false);
      }
      maxPointers = 0;
    }
  };
  pad.addEventListener('pointerup', up);
  pad.addEventListener('pointercancel', (e) => { pointers.delete(e.pointerId); if (!pointers.size) maxPointers = 0; });

  for (const b of document.querySelectorAll('.mouse-buttons button')) {
    const bit = Number(b.dataset.bit);
    b.addEventListener('pointerdown', (e) => { try { b.setPointerCapture(e.pointerId); } catch (_) { /* synthetic pointer */ } setButton(bit, true); e.preventDefault(); });
    b.addEventListener('pointerup', () => setButton(bit, false));
    b.addEventListener('pointercancel', () => setButton(bit, false));
    b.addEventListener('contextmenu', (e) => e.preventDefault());
  }
}

// ---------- keyboard ----------
function setupTyping() {
  const typer = $('typer');
  typer.addEventListener('beforeinput', (e) => {
    if (!ready) return;
    switch (e.inputType) {
      case 'insertText':
      case 'insertReplacementText':
      case 'insertFromPaste':
        if (e.data) sendText(e.data);
        else if (e.dataTransfer) sendText(e.dataTransfer.getData('text/plain'));
        break;
      case 'deleteContentBackward':
        tapKey(KEY_BACKSPACE);
        break;
      case 'insertLineBreak':
      case 'insertParagraph':
        tapKey(KEY_ENTER);
        break;
      case 'insertCompositionText':
        return; // let the IME compose; the result arrives as insertFromComposition or input
      default:
        log('unhandled input type: ' + e.inputType + (e.data ? ' ' + JSON.stringify(e.data) : ''));
        return;
    }
    // Keep the box nearly empty so Backspace always has something to delete
    // and autocorrect has nothing to rewrite.
    e.preventDefault();
  });
  typer.addEventListener('keydown', (e) => {
    if (!ready) return;
    const map = { Enter: KEY_ENTER, Escape: KEY_ESCAPE, Tab: KEY_TAB, ArrowUp: KEY_UP, ArrowDown: KEY_DOWN, ArrowLeft: KEY_LEFT, ArrowRight: KEY_RIGHT };
    // Enter and Backspace normally arrive through beforeinput; with an empty
    // box some browsers fire no beforeinput for Backspace.
    if (e.key === 'Backspace' && typer.value === '') { tapKey(KEY_BACKSPACE); e.preventDefault(); return; }
    if (map[e.key] && e.key !== 'Enter') { tapKey(map[e.key]); e.preventDefault(); }
    if (e.key === 'Enter' && e.isComposing === false && !e.defaultPrevented) {
      // Handled by beforeinput insertLineBreak; nothing here.
    }
  });
  typer.addEventListener('compositionend', (e) => {
    if (ready && e.data) sendText(e.data);
    typer.value = '';
  });
}

// ---------- page lifecycle ----------
function showReconnect() {
  const last = loadLast();
  $('reconnect-actions').classList.toggle('hidden', !last);
}

document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'hidden' && ready) releaseAll('page hidden');
});
window.addEventListener('pagehide', () => { if (pc) disconnect(true); });

function init() {
  setupPad();
  setupTyping();
  const fromQr = parseFragment();
  if (location.protocol === 'http:' && location.hostname !== 'localhost') {
    // Served by the PC itself: this is the WebSocket comparison page.
    $('pin-form').classList.add('hidden');
    $('qr-actions').classList.remove('hidden');
    $('qr-host').textContent = location.hostname + ' (WebSocket)';
    $('qr-note').textContent = 'Latency comparison mode: the same test over a plain, unencrypted WebSocket. For measuring only.';
    $('qr-connect').onclick = () => connect({ mode: 'ws', ip: location.hostname, port: Number(location.port) || 80 });
  } else if (fromQr) {
    $('qr-actions').classList.remove('hidden');
    $('qr-host').textContent = `${fromQr.ip}`;
    $('qr-note').textContent = 'Link from the PC\'s QR code. Tap to connect.';
    $('qr-connect').onclick = () => connect(fromQr);
    $('ip').value = fromQr.ip;
    $('port').value = fromQr.port;
  } else {
    const last = loadLast();
    if (last) { $('ip').value = last.ip; $('port').value = last.port; }
  }
  $('pin-form').addEventListener('submit', (e) => {
    e.preventDefault();
    const pin = $('pin').value.trim();
    if (!/^\d{4}$/.test(pin)) { setStatus('The PIN is 4 digits', 'bad'); return; }
    connect(pinConfig($('ip').value.trim(), $('port').value.trim(), pin));
  });
  $('reconnect').onclick = () => { const last = loadLast(); if (last) connect(last); };
  $('match').onclick = () => {
    $('match').disabled = true;
    $('pair-note').textContent = 'Confirmed here. Waiting for the PC…';
    send(control, JSON.stringify({ t: 'confirm' }));
  };
  $('nomatch').onclick = () => { log('codes did not match'); fail('Pairing cancelled', 'The codes did not match. Someone may be in the middle; do not continue.'); };
  $('disconnect').onclick = () => disconnect(false);
  $('reset-stats').onclick = () => { resetStats(); log('stats reset'); };
  $('copy-result').onclick = async () => {
    const line = resultLine();
    log('result: ' + line);
    try { await navigator.clipboard.writeText(line); $('copy-result').textContent = 'Copied'; }
    catch (e) { $('copy-result').textContent = 'Copy failed; see the log'; }
    setTimeout(() => { $('copy-result').textContent = 'Copy result'; }, 1500);
  };
  $('copy-log').onclick = async () => {
    try { await navigator.clipboard.writeText($('log').textContent); $('copy-log').textContent = 'Copied'; }
    catch (e) { $('copy-log').textContent = 'Copy failed; select the text instead'; }
  };
  showReconnect();
  log(`ready: ${deviceName()}, ${navigator.userAgent}`);
}

init();
