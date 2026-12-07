// Mock of the control plane in PLAN.md "API contract", for building viz/ without the Go backend.
// Run: node tests/mock/server.mjs   (PORT=5114 by default). No dependencies.
// Windows close every WINDOW_MS (2 s) but report counts as if they were 10 s long.
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const PORT = +process.env.PORT || 5114;
const WINDOW_MS = +process.env.WINDOW_MS || 2000;
const VIZ = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../viz');
const MIME = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };

// ---------- pure helpers ----------
export function fnv32a(s) {
  let h = 0x811c9dc5;
  for (const b of Buffer.from(s)) { h ^= b; h = Math.imul(h, 0x01000193) >>> 0; }
  return h >>> 0;
}
function erfc(x) { // Numerical Recipes erfcc, ~1e-7 error
  const z = Math.abs(x), t = 1 / (1 + 0.5 * z);
  const r = t * Math.exp(-z * z - 1.26551223 + t * (1.00002368 + t * (0.37409196 + t * (0.09678418 + t * (-0.18628806 + t * (0.27886807 + t * (-1.13520398 + t * (1.48851587 + t * (-0.82215223 + t * 0.17087277)))))))));
  return x >= 0 ? r : 2 - r;
}
export function zTest(nA, xA, nB, xB) {
  const rateA = nA ? xA / nA : 0, rateB = nB ? xB / nB : 0, lift = rateB - rateA;
  let z = 0, p = 1, ciLow = 0, ciHigh = 0;
  const pool = nA + nB ? (xA + xB) / (nA + nB) : 0;
  const se = nA && nB ? Math.sqrt(pool * (1 - pool) * (1 / nA + 1 / nB)) : 0;
  if (se > 0) { z = lift / se; p = erfc(Math.abs(z) / Math.SQRT2); }
  if (nA && nB) {
    const u = Math.sqrt((rateA * (1 - rateA)) / nA + (rateB * (1 - rateB)) / nB);
    ciLow = lift - 1.96 * u; ciHigh = lift + 1.96 * u;
  }
  return { nA, xA, nB, xB, rateA, rateB, lift, z, p, ciLow, ciHigh };
}
const REQUIRED_N = 3841; // RequiredN(0.10, 0.02, 0.05, 0.8); mock uses a fixed value for any baseline
const chance = (p) => Math.random() < p;

// ---------- state ----------
const ladder = [1, 5, 25, 50, 100];
const usedIds = new Set();
const S = {
  routing: { mode: 'bluegreen', weight: 0, experimentId: '', split: 'user' },
  load: { rps: 0, users: 20000, sent: 0, dropped: 0 },
  faults: { candidateErrorRate: 0, candidateExtraLatencyMs: 0 },
  canary: { status: 'idle', ladder, stepIndex: 0, held: 0, holdWindows: 3, minRequests: 200, windowSeconds: 10, errMargin: 0.01, p95Factor: 1.5, windows: [] },
  ab: { experimentId: '', status: 'idle', weight: 50, split: 'user', pA: 0.1, pB: 0.12, peeking: false,
    nA: 0, xA: 0, nB: 0, xB: 0, rateA: 0, rateB: 0, lift: 0, z: 0, p: 1, ciLow: 0, ciHigh: 0, requiredN: REQUIRED_N,
    verdict: 'Not enough data', peekVerdict: '', fixedVerdict: '',
    aa: { running: false, runsWanted: 0, runsDone: 0, peekFalseWinners: 0, fixedFalseWinners: 0 } },
};
let lastLookTotal = 0, aaTimer = null;

// ---------- SSE ----------
const clients = new Set();
function emit(type, data) { const f = `event: ${type}\ndata: ${JSON.stringify(data)}\n\n`; for (const c of clients) c.write(f); }
const hhmmss = () => new Date().toTimeString().slice(0, 8);
function log(msg) { emit('log', { message: `[${hhmmss()}] ${msg}` }); }

function recompute() {
  const a = S.ab, r = zTest(a.nA, a.xA, a.nB, a.xB);
  Object.assign(a, { rateA: r.rateA, rateB: r.rateB, lift: r.lift, z: r.z, p: r.p, ciLow: r.ciLow, ciHigh: r.ciHigh });
}
function setVerdict() {
  const a = S.ab, v = a.peeking ? (a.peekVerdict || a.fixedVerdict || 'Not enough data') : (a.fixedVerdict || 'Not enough data');
  if (v !== a.verdict) { a.verdict = v; emit('verdict', { experimentId: a.experimentId, verdict: v }); }
}
const winner = (r) => (r.z > 0 ? 'B wins' : 'A wins');

// ---------- simulation ----------
setInterval(() => { // routed dots, sampled to ~25/s
  if (!S.load.rps) return;
  const toB = chance(S.routing.weight / 100), bad = toB && chance(S.faults.candidateErrorRate);
  emit('routed', { variant: toB ? 'B' : 'A', status: bad ? 500 : 200, ms: +(20 + Math.random() * 10 + (toB ? S.faults.candidateExtraLatencyMs : 0)).toFixed(1) });
}, 40);

function abTick() {
  const a = S.ab;
  if (a.status !== 'running' || !S.load.rps) return;
  const visits = Math.round(S.load.rps * 0.1); // new unique users per second
  const effB = S.routing.split === 'request' ? (a.pA + a.pB) / 2 : a.pB; // request split smears the lift
  const effA = S.routing.split === 'request' ? (a.pA + a.pB) / 2 : a.pA;
  for (let i = 0; i < visits && a.status === 'running'; i++) {
    const b = chance(a.weight / 100);
    if (b) { a.nB++; if (chance(effB)) a.xB++; } else { a.nA++; if (chance(effA)) a.xA++; }
    if (i % 25 === 0) emit('exposure', { uid: 'u' + String(1 + Math.floor(Math.random() * S.load.users)).padStart(5, '0'), variant: b ? 'B' : 'A' });
    const total = a.nA + a.nB;
    if (total - lastLookTotal >= 100) {
      lastLookTotal = total;
      if (a.nA >= 100 && a.nB >= 100) {
        const r = zTest(a.nA, a.xA, a.nB, a.xB);
        if (!a.peekVerdict && r.p < 0.05) a.peekVerdict = winner(r);
        if (a.nA >= a.requiredN && a.nB >= a.requiredN) {
          a.fixedVerdict = r.p < 0.05 ? winner(r) : 'No difference'; a.status = 'done';
        }
      }
    }
  }
  recompute(); setVerdict();
}

function closeWindow() {
  const c = S.canary, w = c.windowSeconds, share = S.routing.mode === 'ab' ? S.routing.weight / 100 : S.routing.weight / 100;
  const total = S.load.rps * w, cReq = Math.round(total * share), sReq = total - cReq;
  const jit = () => 0.9 + Math.random() * 0.2;
  const cErr = Math.round(cReq * S.faults.candidateErrorRate * jit());
  const win = { at: new Date().toISOString(), decision: 'none',
    stable: { requests: sReq, errors: 0, errorRate: 0, p95Ms: sReq ? +(29 + Math.random()).toFixed(1) : 0 },
    candidate: { requests: cReq, errors: cErr, errorRate: cReq ? cErr / cReq : 0, p95Ms: cReq ? +(29 + Math.random() + S.faults.candidateExtraLatencyMs).toFixed(1) : 0 } };
  if (c.status === 'running') {
    const cand = win.candidate, st = win.stable;
    const setW = (n) => { S.routing.weight = n; };
    if (cand.requests < c.minRequests) win.decision = 'wait';
    else if (cand.errorRate > st.errorRate + c.errMargin) {
      win.decision = 'rollback'; c.status = 'rolled_back'; setW(0); c.held = 0;
      emit('rolled_back', { weight: 0, message: `Rolled back: error rate ${(cand.errorRate * 100).toFixed(1)}% vs ${(st.errorRate * 100).toFixed(1)}%` });
    } else if (st.requests && cand.p95Ms > c.p95Factor * st.p95Ms) {
      win.decision = 'rollback'; c.status = 'rolled_back'; setW(0); c.held = 0;
      emit('rolled_back', { weight: 0, message: `Rolled back: p95 ${Math.round(cand.p95Ms)} ms vs ${Math.round(st.p95Ms)} ms` });
    } else if (++c.held >= c.holdWindows) {
      win.decision = 'promote'; c.held = 0; c.stepIndex++;
      setW(ladder[c.stepIndex]);
      const done = c.stepIndex === ladder.length - 1;
      if (done) c.status = 'complete';
      emit('promoted', { weight: ladder[c.stepIndex], message: done ? 'Promoted to 100%: canary complete' : `Promoted to ${ladder[c.stepIndex]}%` });
    } else win.decision = 'hold';
  }
  c.windows.push(win); if (c.windows.length > 30) c.windows.shift();
  emit('window', win);
}
setInterval(closeWindow, WINDOW_MS);

setInterval(() => {
  S.load.sent += S.load.rps; abTick();
  emit('metrics', S);
}, 1000);

function runAA() { // one A/A run per tick: simulate to requiredN with looks every 100 exposures
  const a = S.ab.aa, { p, weight } = a.cfg;
  let nA = 0, xA = 0, nB = 0, xB = 0, peek = false;
  for (let t = 1; nA < REQUIRED_N || nB < REQUIRED_N; t++) {
    if (chance(weight / 100)) { nB++; if (chance(p)) xB++; } else { nA++; if (chance(p)) xA++; }
    if (t % 100 === 0 && nA >= 100 && nB >= 100 && zTest(nA, xA, nB, xB).p < 0.05) peek = true;
  }
  const fixed = zTest(nA, xA, nB, xB).p < 0.05;
  a.runsDone++; if (peek) a.peekFalseWinners++; if (fixed) a.fixedFalseWinners++;
  if (a.runsDone >= a.runsWanted) {
    clearInterval(aaTimer); aaTimer = null; a.running = false;
    log(`A/A finished: peeking ${a.peekFalseWinners} of ${a.runsWanted} false winners, fixed N ${a.fixedFalseWinners} of ${a.runsWanted}`);
  }
  emit('metrics', S);
}

// ---------- API ----------
class Bad extends Error { constructor(error, field = '') { super(error); this.field = field; } }
const isObj = (b) => b && typeof b === 'object' && !Array.isArray(b);
const has = (b, k) => Object.hasOwn(b, k) && b[k] !== undefined;
function num(b, k, lo, hi, { int = false, dflt } = {}) {
  if (!has(b, k)) { if (dflt !== undefined) return dflt; throw new Bad(`${k} is required`, k); }
  const v = b[k];
  if (typeof v !== 'number' || !Number.isFinite(v) || (int && !Number.isInteger(v)) || v < lo || v > hi)
    throw new Bad(`${k} must be ${int ? 'an integer' : 'a number'} from ${lo} to ${hi}`, k);
  return v;
}
function stopCanary() { if (S.canary.status === 'running') { S.canary.status = 'aborted'; } }
function stopExperiment() { if (S.ab.status === 'running') S.ab.status = 'idle'; }

const routes = {
  'GET /api/health': () => ({ status: 'ok' }),
  'GET /api/metrics': () => S,
  'POST /api/mode': (b) => {
    const mode = b.mode;
    if (mode !== 'bluegreen' && mode !== 'canary') throw new Bad('mode must be bluegreen or canary', 'mode');
    const weight = num(b, 'weight', 0, 100, { int: true });
    if (mode === 'bluegreen' && weight !== 0 && weight !== 100) throw new Bad('bluegreen weight must be 0 or 100', 'weight');
    stopCanary(); stopExperiment();
    Object.assign(S.routing, { mode, weight });
    log(`Mode ${mode}, weight ${weight}%`);
    return S.routing;
  },
  'POST /api/canary/start': () => {
    Object.assign(S.routing, { mode: 'canary', weight: 1 }); stopExperiment();
    Object.assign(S.canary, { status: 'running', stepIndex: 0, held: 0 });
    log('Canary started at 1%'); return S.routing;
  },
  'POST /api/canary/abort': () => {
    S.routing.weight = 0; S.canary.status = 'aborted'; S.canary.held = 0; log('Canary aborted'); return S.routing;
  },
  'POST /api/ab/start': (b) => {
    const id = has(b, 'experimentId') ? b.experimentId : 'exp-' + Date.now();
    if (typeof id !== 'string' || !id) throw new Bad('experimentId must be a non-empty string', 'experimentId');
    if (usedIds.has(id)) throw new Bad('experimentId already used', 'experimentId');
    const weight = num(b, 'weight', 1, 99, { int: true, dflt: 50 });
    const pA = num(b, 'pA', 0, 1, { dflt: 0.1 }), pB = num(b, 'pB', 0, 1, { dflt: 0.12 });
    const split = has(b, 'split') ? b.split : 'user';
    if (split !== 'user' && split !== 'request') throw new Bad('split must be user or request', 'split');
    if (has(b, 'peeking') && typeof b.peeking !== 'boolean') throw new Bad('peeking must be a boolean', 'peeking');
    usedIds.add(id); stopCanary(); stopAA();
    const a = S.ab;
    Object.assign(a, { experimentId: id, status: 'running', weight, split, pA, pB, peeking: has(b, 'peeking') ? b.peeking : a.peeking,
      nA: 0, xA: 0, nB: 0, xB: 0, peekVerdict: '', fixedVerdict: '', verdict: 'Not enough data' });
    lastLookTotal = 0; recompute();
    Object.assign(S.routing, { mode: 'ab', weight, experimentId: id, split });
    log(`A/B test ${id} started: weight ${weight}%, pA ${pA}, pB ${pB}, split ${split}`);
    emit('verdict', { experimentId: id, verdict: a.verdict });
    return a;
  },
  'POST /api/ab/split': (b) => {
    if (b.split !== 'user' && b.split !== 'request') throw new Bad('split must be user or request', 'split');
    S.routing.split = S.ab.split = b.split; log(`Split by ${b.split}`); return S.routing;
  },
  'POST /api/ab/peeking': (b) => {
    if (typeof b.on !== 'boolean') throw new Bad('on must be a boolean', 'on');
    S.ab.peeking = b.on; setVerdict(); return S.ab;
  },
  'POST /api/ab/aa': (b) => {
    const runs = num(b, 'runs', 1, 100, { int: true, dflt: 20 }), p = num(b, 'p', 0, 1, { dflt: 0.1 });
    const weight = num(b, 'weight', 1, 99, { int: true, dflt: 50 });
    stopAA(); stopCanary();
    Object.assign(S.ab.aa, { running: true, runsWanted: runs, runsDone: 0, peekFalseWinners: 0, fixedFalseWinners: 0, cfg: { p, weight } });
    Object.defineProperty(S.ab.aa, 'cfg', { enumerable: false, writable: true });
    log(`A/A run started: ${runs} runs at p ${p}`);
    aaTimer = setInterval(runAA, 300);
    return S.ab;
  },
  'POST /api/load': (b) => {
    const rps = num(b, 'rps', 0, 5000, { int: true }), users = num(b, 'users', 100, 99999, { int: true, dflt: S.load.users });
    Object.assign(S.load, { rps, users }); log(rps ? `Load ${rps} rps, ${users} users` : 'Load stopped'); return S.load;
  },
  'POST /api/faults': (b) => {
    const e = num(b, 'candidateErrorRate', 0, 1, { dflt: S.faults.candidateErrorRate });
    const l = num(b, 'candidateExtraLatencyMs', 0, 5000, { dflt: S.faults.candidateExtraLatencyMs });
    Object.assign(S.faults, { candidateErrorRate: e, candidateExtraLatencyMs: l });
    log(`Faults: candidate errors ${(e * 100).toFixed(0)}%, +${l} ms`); return S.faults;
  },
};
function stopAA() { if (aaTimer) clearInterval(aaTimer); aaTimer = null; S.ab.aa.running = false; }

function bucketReply(q) {
  const uid = q.get('uid');
  if (!uid) throw new Bad('uid is required', 'uid');
  const vs = q.get('visits') ?? '0', visits = Number(vs);
  if (!Number.isInteger(visits) || visits < 0 || visits > 20) throw new Bad('visits must be an integer from 0 to 20', 'visits');
  const exp = S.ab.experimentId, weight = exp ? S.ab.weight : 50, split = S.routing.split;
  const hash = fnv32a(exp + ':' + uid), bucket = hash % 100, variant = bucket < weight ? 'B' : 'A';
  const seen = Array.from({ length: visits }, () => (split === 'request' && exp ? (chance(weight / 100) ? 'B' : 'A') : variant));
  return { uid, experimentId: exp, hash, bucket, weight, variant, split, visits: seen };
}

const send = (res, code, obj) => { res.writeHead(code, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(obj)); };
http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://x');
  try {
    if (req.method === 'GET' && url.pathname === '/api/events') {
      res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache', Connection: 'keep-alive' });
      res.write(`event: metrics\ndata: ${JSON.stringify(S)}\n\n`);
      clients.add(res); req.on('close', () => clients.delete(res)); return;
    }
    if (req.method === 'GET' && url.pathname === '/api/bucket') return send(res, 200, bucketReply(url.searchParams));
    const h = routes[`${req.method} ${url.pathname}`];
    if (h) {
      let body = {};
      if (req.method === 'POST') {
        let raw = ''; for await (const ch of req) raw += ch;
        if (raw.trim()) { try { body = JSON.parse(raw); } catch { throw new Bad('body is not valid JSON'); } if (!isObj(body)) throw new Bad('body must be a JSON object'); }
      }
      return send(res, 200, h(body));
    }
    if (url.pathname.startsWith('/api/')) return send(res, 404, { error: 'not found', field: '' });
    const rel = url.pathname === '/' ? 'index.html' : url.pathname.slice(1);
    const file = path.resolve(VIZ, rel);
    if (!file.startsWith(VIZ + path.sep) || !fs.existsSync(file)) { res.writeHead(404); return res.end('not found'); }
    res.writeHead(200, { 'Content-Type': MIME[path.extname(file)] || 'application/octet-stream', 'Cache-Control': 'no-store' });
    fs.createReadStream(file).pipe(res);
  } catch (e) {
    if (e instanceof Bad) return send(res, 400, { error: e.message, field: e.field });
    console.error(e); send(res, 500, { error: 'internal', field: '' });
  }
}).listen(PORT, () => console.log(`mock on http://localhost:${PORT}`));
setInterval(() => { for (const c of clients) c.write(': keepalive\n\n'); }, 25000);

// self-check: FNV and z-test worked example from PLAN.md
if (fnv32a('exp-1:u00042') !== 1076386627 || fnv32a('exp-1:u00001') !== 3643950714) throw new Error('fnv self-check failed');
const t = zTest(1000, 100, 1000, 130);
if (Math.abs(t.z - 2.1027) > 0.001 || Math.abs(t.p - 0.0355) > 0.001) throw new Error('ztest self-check failed');
