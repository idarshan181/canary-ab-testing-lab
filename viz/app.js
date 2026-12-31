/* Visualiser. Plain JS, state comes only from the SSE stream (/api/events).
 * Element ids for scripts (Playwright):
 *  header/load: #load-rps #load-users #load-start #load-stop #load-sent #load-dropped #load-error #conn
 *  tabs: button[data-tab=bluegreen|canary|ab] (aria-pressed); panels #panel-bluegreen #panel-canary #panel-ab
 *  traffic: #traffic-weight #traffic-mode #traffic-to #traffic-bar #seg-stable #seg-cand #lbl-stable #lbl-cand
 *           #dots (.dot, .dot.err)
 *  blue-green: #bg-stable #bg-flip #bg-error
 *  canary: #canary-status[data-status] #ladder (li[data-step], .current, .rb) #pips (.pip.on) #start-canary
 *          #abort-canary #fault-errors #fault-latency (aria-pressed) #canary-error #chart-err #chart-p95
 *  A/B: #ab-status #ab-na #ab-xa #ab-ra #ab-nb #ab-xb #ab-rb #verdict[data-verdict] #lift-chart #lift-ci (.clears)
 *       #progress #progress-fill #progress-text #required-n #ab-pa #ab-pb #ab-weight
 *       #ab-peeking (aria-pressed) #ab-split[data-split] (aria-pressed = request) #ab-start #ab-aa #ab-error
 *       #aa-tally[data-runs-done]; ".need-load" hints ("Start load first") show while load.rps is 0
 *  inspector (visible on every tab): #inspector #inspect-uid #inspect-btn #inspect-visit #inspect-hash
 *       #inspect-bucket #inspect-weight #inspect-variant #inspect-chips (.chip) #inspect-error
 *       #inspect-empty shows until the first result, then #inspect-result
 *  event log (all tabs, newest first, max 200): #log (li)
 * POST/GET 400 {error, field}: the message shows in a role=alert span after the input with matching
 * data-field (that input gets aria-invalid and aria-describedby), else in the group's .err element. */
(() => {
  const $ = (id) => document.getElementById(id);
  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  const fmt = (n) => Number(n).toLocaleString('en-US');
  const pct = (x, d = 1) => (x * 100).toFixed(d) + '%';
  const SVGNS = 'http://www.w3.org/2000/svg';
  let M = null;              // last metrics frame
  let tab = 'canary';
  const dirty = new Set();   // inputs the user edited
  let abFilled = false;

  // "what just happened": restart the one-shot flash animation
  function flash(el) { el.classList.remove('flash'); void el.offsetWidth; el.classList.add('flash'); }
  function setPill(el, status) { el.textContent = status.replace('_', ' '); el.dataset.status = status; }
  function setText(id, v) { const e = $(id); if (e.textContent !== String(v)) e.textContent = v; }

  // ---------- requests; 400s are shown next to the control that caused them ----------
  function clearErrors(scope) {
    scope.querySelectorAll('.fielderr').forEach((e) => e.remove());
    scope.querySelectorAll('[aria-invalid]').forEach((e) => { e.removeAttribute('aria-invalid'); e.removeAttribute('aria-describedby'); });
  }
  async function call(method, url, body, scope, errEl) {
    clearErrors(scope); errEl.textContent = '';
    try {
      const r = await fetch(url, { method, headers: { 'Content-Type': 'application/json' }, body: body === undefined ? undefined : JSON.stringify(body) });
      const j = await r.json().catch(() => ({}));
      if (r.ok) return j;
      const input = j.field && scope.querySelector(`[data-field="${CSS.escape(j.field)}"]`);
      if (input) {
        const s = document.createElement('span');
        s.className = 'fielderr'; s.id = 'err-' + input.id; s.setAttribute('role', 'alert'); s.textContent = j.error;
        input.setAttribute('aria-invalid', 'true'); input.setAttribute('aria-describedby', s.id);
        input.insertAdjacentElement('afterend', s);
      } else errEl.textContent = j.error || `HTTP ${r.status}`;
    } catch { errEl.textContent = 'request failed'; }
    return null;
  }
  const post = (url, body, scope, errEl) => call('POST', url, body, scope, errEl);

  // ---------- tabs: plain buttons, they only switch the panel ----------
  function showTab(name) {
    tab = name;
    document.querySelectorAll('[data-tab]').forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.tab === name)));
    document.querySelectorAll('[data-panel]').forEach((p) => { p.hidden = p.dataset.panel !== name; });
    labelBar();
    drawCharts();
  }
  document.querySelectorAll('[data-tab]').forEach((b) => b.addEventListener('click', () => showTab(b.dataset.tab)));
  function labelBar() {
    const ab = tab === 'ab';
    setText('lbl-stable', ab ? 'A' : 'stable'); setText('lbl-cand', ab ? 'B' : 'candidate'); setText('traffic-to', ab ? 'to B' : 'to candidate');
  }

  // ---------- load ----------
  const loadScope = document.querySelector('.load');
  async function setLoad(rps) {
    const body = rps === 0 ? { rps: 0 } : { rps: +$('load-rps').value, users: +$('load-users').value };
    const j = await post('/api/load', body, loadScope, $('load-error'));
    if (j) { dirty.delete('load-rps'); dirty.delete('load-users'); }
  }
  $('load-start').onclick = () => setLoad();
  $('load-stop').onclick = () => setLoad(0);
  ['load-rps', 'load-users', 'ab-pa', 'ab-pb', 'ab-weight'].forEach((id) => $(id).addEventListener('input', () => dirty.add(id)));

  // ---------- blue-green ----------
  $('bg-stable').onclick = () => post('/api/mode', { mode: 'bluegreen', weight: 0 }, $('panel-bluegreen'), $('bg-error'));
  $('bg-flip').onclick = () => post('/api/mode', { mode: 'bluegreen', weight: 100 }, $('panel-bluegreen'), $('bg-error'));

  // ---------- canary ----------
  const cScope = $('panel-canary');
  $('start-canary').onclick = () => post('/api/canary/start', undefined, cScope, $('canary-error'));
  $('abort-canary').onclick = () => post('/api/canary/abort', undefined, cScope, $('canary-error'));
  $('fault-errors').onclick = () => post('/api/faults', { candidateErrorRate: M && M.faults.candidateErrorRate > 0 ? 0 : 0.05 }, cScope, $('canary-error'));
  $('fault-latency').onclick = () => post('/api/faults', { candidateExtraLatencyMs: M && M.faults.candidateExtraLatencyMs > 0 ? 0 : 100 }, cScope, $('canary-error'));

  // ---------- A/B ----------
  const aScope = $('panel-ab');
  const pressed = (id) => $(id).getAttribute('aria-pressed') === 'true';
  $('ab-start').onclick = async () => {
    const j = await post('/api/ab/start', { weight: +$('ab-weight').value, pA: +$('ab-pa').value, pB: +$('ab-pb').value,
      split: pressed('ab-split') ? 'request' : 'user', peeking: pressed('ab-peeking') }, aScope, $('ab-error'));
    if (j) { abFilled = true; renderAB(j, {}); } // the response is the new run: no stale counts until the next frame
  };
  $('ab-aa').onclick = async () => {
    const j = await post('/api/ab/aa', { runs: 20, p: +$('ab-pa').value, weight: +$('ab-weight').value }, aScope, $('ab-error'));
    if (j) renderTally(j.aa || {}); // reset tally now, not on the next frame
  };
  $('ab-peeking').onclick = () => post('/api/ab/peeking', { on: !pressed('ab-peeking') }, aScope, $('ab-error'));
  $('ab-split').onclick = () => post('/api/ab/split', { split: pressed('ab-split') ? 'user' : 'request' }, aScope, $('ab-error'));

  // ---------- inspector ----------
  async function inspect(visits) {
    const j = await call('GET', `/api/bucket?uid=${encodeURIComponent($('inspect-uid').value)}&visits=${visits}`, undefined, $('inspector'), $('inspect-error'));
    if (!j) return;
    $('inspect-empty').hidden = true; $('inspect-result').hidden = false;
    setText('inspect-hash', j.hash); setText('inspect-bucket', j.bucket); setText('inspect-weight', j.weight); setText('inspect-variant', j.variant);
    const chips = $('inspect-chips'); chips.textContent = '';
    (j.visits || []).forEach((v) => { const c = document.createElement('span'); c.className = 'chip ' + v; c.textContent = v; chips.append(c); });
  }
  $('inspect-btn').onclick = () => inspect(0);
  $('inspect-visit').onclick = () => inspect(10);

  // ---------- render: each section in its own try so one bad section cannot blank the rest ----------
  const section = (name, f) => { try { f(); } catch (e) { console.warn('render', name, e); } };
  function render(m) {
    M = m;
    section('load', () => renderLoad(m.load));
    section('traffic', () => renderTraffic(m.routing));
    section('faults', () => {
      $('fault-errors').setAttribute('aria-pressed', String(m.faults.candidateErrorRate > 0));
      $('fault-latency').setAttribute('aria-pressed', String(m.faults.candidateExtraLatencyMs > 0));
    });
    section('canary', () => renderCanary(m.canary || {}));
    section('ab', () => renderAB(m.ab || {}, m.routing));
  }

  function renderLoad(l) {
    setText('load-sent', fmt(l.sent)); setText('load-dropped', fmt(l.dropped));
    // a stopped load reports rps 0: do not copy that into the input, or Start load would send 0
    if (l.rps > 0 && !dirty.has('load-rps') && document.activeElement !== $('load-rps')) $('load-rps').value = l.rps;
    if (!dirty.has('load-users') && document.activeElement !== $('load-users')) $('load-users').value = l.users;
    document.querySelectorAll('.need-load').forEach((e) => { e.hidden = l.rps > 0; });
  }

  function renderTraffic(r) {
    setText('traffic-mode', { bluegreen: 'Blue-green', canary: 'Canary', ab: 'A/B test' }[r.mode] || r.mode);
    setText('traffic-weight', r.weight + '%');
    $('seg-cand').style.flexBasis = r.weight + '%';
    $('seg-stable').style.flexBasis = (100 - r.weight) + '%';
    $('seg-cand').classList.toggle('thin', r.weight < 18);
    $('seg-stable').classList.toggle('thin', r.weight > 82);
    labelBar();
  }

  function renderCanary(c) {
    setPill($('canary-status'), c.status || 'idle');
    const ladder = c.ladder || [], lad = $('ladder');
    if (lad.children.length !== ladder.length) {
      lad.textContent = '';
      ladder.forEach((w, i) => { const li = document.createElement('li'); li.dataset.step = i; li.textContent = w + '%'; lad.append(li); });
    }
    const lit = ['running', 'complete', 'rolled_back', 'aborted'].includes(c.status);
    [...lad.children].forEach((li, i) => {
      li.classList.toggle('current', lit && i === c.stepIndex);
      li.classList.toggle('rb', lit && i === c.stepIndex && c.status === 'rolled_back');
      li.classList.toggle('done', lit && i < c.stepIndex);
    });
    const pips = $('pips'), n = c.holdWindows || 3;
    if (pips.children.length !== n) {
      pips.textContent = '';
      for (let i = 0; i < n; i++) { const s = document.createElement('span'); s.className = 'pip'; pips.append(s); }
    }
    [...pips.children].forEach((p, i) => p.classList.toggle('on', c.status === 'running' && i < c.held));
    drawCharts();
  }

  // ---------- charts: hand-written SVG; viewBox = pixel size so text stays 15 px at every width ----------
  const seen = new WeakMap();
  const el = (name, attrs, parent) => {
    const e = document.createElementNS(SVGNS, name);
    for (const k in attrs) e.setAttribute(k, attrs[k]);
    if (parent) parent.append(e);
    return e;
  };
  const txt = (svg, x, y, s, anchor) => { const t = el('text', { x, y, 'font-size': 15, 'text-anchor': anchor || 'start' }, svg); t.textContent = s; };

  // pick(v) reads the value, thr(stableValue) the rollback threshold. A version with 0 requests breaks the line.
  function drawChart(svg, c, pick, thr, label) {
    const W = Math.round(svg.clientWidth) || 360, H = 190, L = 52, R = 20, // R fits the pulse at 3x radius
      T = 12, B = 28;
    svg.setAttribute('viewBox', `0 0 ${W} ${H}`); svg.replaceChildren();
    const wins = c.windows || [];
    const val = (w, who) => (w[who].requests > 0 ? pick(w[who]) : null);
    const S = wins.map((w) => val(w, 'stable')), C = wins.map((w) => val(w, 'candidate'));
    const Th = wins.map((w, i) => (S[i] === null ? null : thr(S[i], c)));
    const max = Math.max(1e-9, ...[...S, ...C, ...Th].filter((v) => v !== null)) * 1.15;
    const X = (i) => L + ((i + 30 - wins.length) * (W - L - R)) / 29, Y = (v) => T + (1 - v / max) * (H - T - B);
    const path = (a) => a.map((v, i) => (v === null ? '' : `${a[i - 1] === null || i === 0 ? 'M' : 'L'}${X(i).toFixed(1)} ${Y(v).toFixed(1)}`) + (v !== null && (i === 0 || a[i - 1] === null) ? 'l0 0' : '')).join(' ');
    el('line', { class: 'axis', x1: L, x2: W - R, y1: Y(0), y2: Y(0) }, svg);
    el('line', { class: 'axis', x1: L, x2: L, y1: T, y2: H - B }, svg);
    txt(svg, L - 6, T + 12, label(max), 'end'); txt(svg, L - 6, H - B, '0', 'end');
    txt(svg, L, H - 6, 'older'); txt(svg, W - R, H - 6, 'now', 'end');
    if (!wins.length) { txt(svg, W / 2, H / 2, 'no windows yet', 'middle'); return; }
    // no stable traffic, no threshold: bridge those windows faintly with the nearest known value
    const first = Th.find((v) => v !== null);
    if (first !== undefined) {
      let near = first;
      const gap = Th.map((v, i) => { if (v !== null) near = v; return v === null || Th[i - 1] === null || Th[i + 1] === null ? near : null; });
      const lead = X(0) > L ? `M${L} ${Y(first).toFixed(1)}L${X(0).toFixed(1)} ${Y(first).toFixed(1)} ` : '';
      el('path', { class: 'ln thr faint', d: lead + path(gap) }, svg);
    }
    el('path', { class: 'ln thr', d: path(Th) }, svg);
    el('path', { class: 'ln stable', d: path(S) }, svg);
    el('path', { class: 'ln cand', d: path(C) }, svg);
    const last = wins.length - 1;
    if (C[last] !== null) {
      const isNew = seen.get(svg) !== wins[last].at; seen.set(svg, wins[last].at);
      el('circle', { class: isNew ? 'last' : '', cx: X(last), cy: Y(C[last]), r: 5, fill: 'var(--cand)' }, svg);
    }
  }
  function drawCharts() {
    if (!M || !M.canary || $('panel-canary').hidden) return;
    const c = M.canary;
    section('chart-err', () => drawChart($('chart-err'), c, (v) => v.errorRate, (s, k) => s + k.errMargin, (v) => pct(v, 1)));
    section('chart-p95', () => drawChart($('chart-p95'), c, (v) => v.p95Ms, (s, k) => s * k.p95Factor, (v) => Math.round(v) + ''));
  }

  // lift chart: persistent elements, positions set as CSS geometry so they transition
  const lift = (() => {
    const svg = $('lift-chart');
    const g = { axis: el('line', { class: 'axis' }, svg), zero: el('line', { class: 'zero' }, svg),
      ci: el('rect', { id: 'lift-ci', class: 'ci', y: 42, height: 16 }, svg), pt: el('circle', { class: 'pt', cy: 50, r: 7 }, svg),
      tmin: el('text', { 'font-size': 15, y: 94 }, svg), t0: el('text', { 'font-size': 15, y: 94, 'text-anchor': 'middle' }, svg),
      tmax: el('text', { 'font-size': 15, y: 94, 'text-anchor': 'end' }, svg) };
    g.t0.textContent = '0';
    return g;
  })();
  function drawLift(a) {
    const svg = $('lift-chart'), W = Math.round(svg.clientWidth) || 360, mid = W / 2, half = W / 2 - 14;
    svg.setAttribute('viewBox', `0 0 ${W} 100`);
    const has = a.nA > 0 && a.nB > 0;
    const ext = Math.max(0.04, Math.abs(a.ciLow), Math.abs(a.ciHigh), Math.abs(a.lift)) * 1.2;
    const X = (v) => mid + (v / ext) * half;
    lift.axis.setAttribute('x1', 10); lift.axis.setAttribute('x2', W - 10); lift.axis.setAttribute('y1', 50); lift.axis.setAttribute('y2', 50);
    for (const k of ['x1', 'x2']) lift.zero.setAttribute(k, mid);
    lift.zero.setAttribute('y1', 14); lift.zero.setAttribute('y2', 74);
    const lo = has ? X(a.ciLow) : mid, hi = has ? X(a.ciHigh) : mid;
    lift.ci.style.x = lo + 'px'; lift.ci.style.width = Math.max(2, hi - lo) + 'px';
    lift.pt.style.cx = (has ? X(a.lift) : mid) + 'px';
    lift.tmin.setAttribute('x', 10); lift.t0.setAttribute('x', mid); lift.tmax.setAttribute('x', W - 10);
    lift.tmin.textContent = '-' + (ext * 100).toFixed(1) + ' pt'; lift.tmax.textContent = '+' + (ext * 100).toFixed(1) + ' pt';
    const clears = has && (a.ciLow > 0 || a.ciHigh < 0);
    lift.ci.classList.toggle('clears', clears); lift.ci.classList.toggle('neg', clears && a.ciHigh < 0);
    setText('lift-text', has ? `CI ${(a.ciLow * 100).toFixed(2)} to ${(a.ciHigh * 100).toFixed(2)} pt: ${clears ? 'clears zero' : 'crosses zero'}` : 'no data yet');
  }

  function renderAB(a, routing) {
    setPill($('ab-status'), a.status || 'idle');
    setText('ab-na', fmt(a.nA)); setText('ab-xa', fmt(a.xA)); setText('ab-ra', pct(a.rateA));
    setText('ab-nb', fmt(a.nB)); setText('ab-xb', fmt(a.xB)); setText('ab-rb', pct(a.rateB));
    setText('ab-z', a.z.toFixed(2)); setText('ab-p', a.p.toFixed(3)); setText('ab-lift', (a.lift * 100).toFixed(2) + ' pt');
    const v = $('verdict');
    if (v.dataset.verdict !== a.verdict) { v.dataset.verdict = a.verdict; v.textContent = a.verdict; flash(v); }
    section('lift', () => drawLift(a));
    const mn = Math.min(a.nA, a.nB), f = a.requiredN ? Math.min(1, mn / a.requiredN) : 0;
    $('progress-fill').style.width = (f * 100) + '%';
    $('progress').setAttribute('aria-valuenow', String(Math.round(f * 100)));
    setText('progress-text', fmt(mn)); setText('required-n', fmt(a.requiredN));
    $('ab-peeking').setAttribute('aria-pressed', String(a.peeking));
    const sp = routing.split || a.split;
    $('ab-split').dataset.split = sp; $('ab-split').setAttribute('aria-pressed', String(sp === 'request'));
    // fill the inputs once; an A/A run reports pA = pB, which must not replace what the user typed
    if (!abFilled && a.experimentId && !String(a.experimentId).startsWith('aa-')) {
      abFilled = true;
      for (const [id, k] of [['ab-pa', 'pA'], ['ab-pb', 'pB'], ['ab-weight', 'weight']]) if (!dirty.has(id)) $(id).value = a[k];
    }
    section('tally', () => renderTally(a.aa || {}));
  }

  function renderTally(aa) {
    const t = $('aa-tally'), n = aa.running ? aa.runsDone : aa.runsWanted;
    let sig = 'idle';
    t.dataset.runsDone = aa.runsDone || 0;
    if (!aa.runsWanted) { setText('aa-tally', 'Run A/A ×20 to see the tally'); return; }
    sig = [aa.running, aa.runsDone, aa.peekFalseWinners, aa.fixedFalseWinners].join();
    if (t.dataset.sig === sig) return;
    t.dataset.sig = sig; t.textContent = '';
    const b = (x) => { const e = document.createElement('b'); e.textContent = x; return e; };
    const parts = [aa.running ? `Running ${aa.runsDone}/${aa.runsWanted} · ` : '', 'Peeking: ', b(aa.peekFalseWinners), ' of ', b(n),
      ' false winners · Fixed N: ', b(aa.fixedFalseWinners), ' of ', b(n)];
    t.append(...parts); flash(t);
  }

  // ---------- traffic dots ----------
  let inflight = 0;
  function dot(e) {
    const bar = $('traffic-bar');
    if (inflight > 40 || document.hidden) return;
    const d = document.createElement('div');
    d.className = 'dot ' + e.variant + (e.status >= 500 ? ' err' : '');
    const w = bar.clientWidth, wt = M ? M.routing.weight : 0;
    const dest = e.variant === 'B' ? w * (1 - wt / 200) : w * ((100 - wt) / 200);
    $('dots').append(d); inflight++;
    const done = () => { d.remove(); inflight--; };
    if (reduced.matches) { d.style.transform = `translateX(${dest}px)`; setTimeout(done, 600); }
    else d.animate([{ transform: 'translateX(0)', opacity: 0.2 }, { transform: `translateX(${dest}px)`, opacity: 1 }], { duration: 600, easing: 'ease-out' }).onfinish = done;
  }

  // ---------- event log ----------
  function logLine(msg, cls) {
    // only `log` messages carry a server time (UTC): stamp every row with one clock, the browser's
    msg = `[${new Date().toLocaleTimeString('en-GB')}] ${msg.replace(/^\[\d\d:\d\d:\d\d\] /, '')}`;
    const ul = $('log'), li = document.createElement('li');
    li.className = cls || ''; li.textContent = msg; ul.prepend(li); flash(li);
    while (ul.children.length > 200) ul.lastChild.remove();
  }

  // ---------- SSE ----------
  function connect() {
    const es = new EventSource('/api/events');
    const on = (t, f) => es.addEventListener(t, (ev) => { try { f(JSON.parse(ev.data)); } catch (e) { console.warn('bad frame', t, e); } });
    es.onopen = () => { $('conn').dataset.state = 'live'; $('conn').textContent = 'live'; };
    es.onerror = () => { es.close(); $('conn').dataset.state = 'down'; $('conn').textContent = 'reconnecting'; setTimeout(connect, 3000); };
    on('metrics', render);
    on('routed', dot);
    on('promoted', (d) => logLine(d.message, 'promoted'));
    on('rolled_back', (d) => logLine(d.message, 'rolled_back'));
    on('log', (d) => logLine(d.message)); // no class: 'log' is the list's own
  }

  let lastW = {};
  new ResizeObserver((entries) => {
    for (const e of entries) {
      const w = Math.round(e.contentRect.width);
      if (lastW[e.target.id] === w) continue;
      lastW[e.target.id] = w;
      drawCharts(); if (M && M.ab) section('lift', () => drawLift(M.ab));
    }
  }).observe(document.querySelector('main'));
  showTab('canary');
  connect();
})();
