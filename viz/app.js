/* Visualiser. Plain JS, state comes only from the SSE stream (/api/events).
 * Element ids for scripts (Playwright):
 *  header/load: #load-rps #load-users #load-start #load-stop #load-sent #load-dropped #load-error #conn
 *  tabs: button[data-tab=bluegreen|canary|ab]; panels #panel-bluegreen #panel-canary #panel-ab
 *  traffic: #traffic-weight #traffic-mode #traffic-bar #seg-stable #seg-cand #dots (.dot, .dot.err)
 *  blue-green: #bg-stable #bg-flip #bg-error
 *  canary: #canary-status #ladder (li[data-step], .current) #pips (.pip.on) #start-canary #abort-canary
 *          #fault-errors #fault-latency (aria-pressed) #canary-error #chart-err #chart-p95 #log (li)
 *  A/B: #ab-status #ab-na #ab-xa #ab-ra #ab-nb #ab-xb #ab-rb #verdict[data-verdict] #lift-chart #lift-ci
 *       #progress-fill #progress-text #required-n #ab-pa #ab-pb #ab-weight #ab-peeking #ab-split[data-split]
 *       #ab-start #ab-aa #ab-error #aa-tally
 *  inspector: #inspect-uid #inspect-btn #inspect-visit #inspect-hash #inspect-bucket #inspect-weight
 *             #inspect-variant #inspect-chips (.chip) #inspect-error
 * POST errors (400 {error, field}) show in a .fielderr under the input with matching data-field, else in the
 * group's .err element. */
(() => {
  const $ = (id) => document.getElementById(id);
  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  const fmt = (n) => Number(n).toLocaleString('en-US');
  const pct = (x, d = 1) => (x * 100).toFixed(d) + '%';
  let M = null;            // last metrics
  const dirty = new Set(); // inputs the user touched

  // ---------- POST helper with error placement ----------
  function clearErrors(scope) {
    scope.querySelectorAll('.fielderr').forEach((e) => e.remove());
    scope.querySelectorAll('input.bad').forEach((e) => e.classList.remove('bad'));
  }
  async function call(method, url, body, scope, errEl) {
    clearErrors(scope); errEl.textContent = '';
    try {
      const r = await fetch(url, { method, headers: { 'Content-Type': 'application/json' }, body: body === undefined ? undefined : JSON.stringify(body) });
      const j = await r.json().catch(() => ({}));
      if (!r.ok) {
        const input = j.field && scope.querySelector(`[data-field="${j.field}"]`);
        if (input) {
          input.classList.add('bad');
          const s = document.createElement('span'); s.className = 'fielderr'; s.textContent = j.error;
          input.insertAdjacentElement('afterend', s);
        } else errEl.textContent = j.error || `HTTP ${r.status}`;
        return null;
      }
      return j;
    } catch (e) { errEl.textContent = 'request failed'; return null; }
  }
  const post = (url, body, scope, errEl) => call('POST', url, body, scope, errEl);

  // ---------- tabs ----------
  function showTab(name) {
    document.querySelectorAll('[data-tab]').forEach((b) => b.setAttribute('aria-selected', String(b.dataset.tab === name)));
    document.querySelectorAll('[data-panel]').forEach((p) => { p.hidden = p.dataset.panel !== name; });
  }
  document.querySelectorAll('[data-tab]').forEach((b) => b.addEventListener('click', () => showTab(b.dataset.tab)));

  // ---------- load control ----------
  const loadScope = document.querySelector('.load');
  async function setLoad(rps) {
    const body = { rps, users: +$('load-users').value };
    if (rps === undefined) body.rps = +$('load-rps').value;
    dirty.delete('load');
    await post('/api/load', body, loadScope, $('load-error'));
  }
  $('load-start').onclick = () => setLoad();
  $('load-stop').onclick = () => setLoad(0);
  ['load-rps', 'load-users'].forEach((id) => $(id).addEventListener('input', () => dirty.add('load')));

  // ---------- blue-green ----------
  const bgScope = $('panel-bluegreen');
  $('bg-stable').onclick = () => post('/api/mode', { mode: 'bluegreen', weight: 0 }, bgScope, $('bg-error'));
  $('bg-flip').onclick = () => post('/api/mode', { mode: 'bluegreen', weight: 100 }, bgScope, $('bg-error'));

  // ---------- canary ----------
  const cScope = $('panel-canary');
  $('start-canary').onclick = () => post('/api/canary/start', undefined, cScope, $('canary-error'));
  $('abort-canary').onclick = () => post('/api/canary/abort', undefined, cScope, $('canary-error'));
  $('fault-errors').onclick = () => post('/api/faults', { candidateErrorRate: M && M.faults.candidateErrorRate > 0 ? 0 : 0.05 }, cScope, $('canary-error'));
  $('fault-latency').onclick = () => post('/api/faults', { candidateExtraLatencyMs: M && M.faults.candidateExtraLatencyMs > 0 ? 0 : 100 }, cScope, $('canary-error'));

  // ---------- A/B ----------
  const aScope = $('panel-ab');
  const abBody = () => ({ weight: +$('ab-weight').value, pA: +$('ab-pa').value, pB: +$('ab-pb').value,
    split: $('ab-split').dataset.split, peeking: $('ab-peeking').getAttribute('aria-pressed') === 'true' });
  $('ab-start').onclick = () => { dirty.delete('ab'); post('/api/ab/start', abBody(), aScope, $('ab-error')); };
  $('ab-aa').onclick = () => post('/api/ab/aa', { runs: 20, p: +$('ab-pa').value, weight: +$('ab-weight').value }, aScope, $('ab-error'));
  $('ab-peeking').onclick = () => post('/api/ab/peeking', { on: $('ab-peeking').getAttribute('aria-pressed') !== 'true' }, aScope, $('ab-error'));
  $('ab-split').onclick = () => post('/api/ab/split', { split: $('ab-split').dataset.split === 'user' ? 'request' : 'user' }, aScope, $('ab-error'));
  ['ab-pa', 'ab-pb', 'ab-weight'].forEach((id) => $(id).addEventListener('input', () => dirty.add('ab')));

  // ---------- inspector ----------
  async function inspect(visits) {
    const uid = $('inspect-uid').value;
    const j = await call('GET', `/api/bucket?uid=${encodeURIComponent(uid)}&visits=${visits}`, undefined, aScope.querySelector('#inspect-uid').closest('.row'), $('inspect-error'));
    if (!j) return;
    $('inspect-hash').textContent = j.hash; $('inspect-bucket').textContent = j.bucket;
    $('inspect-weight').textContent = j.weight; $('inspect-variant').textContent = j.variant;
    const chips = $('inspect-chips'); chips.textContent = '';
    (j.visits || []).forEach((v) => { const c = document.createElement('span'); c.className = 'chip ' + v; c.textContent = v; chips.append(c); });
  }
  $('inspect-btn').onclick = () => inspect(0);
  $('inspect-visit').onclick = () => inspect(10);

  // ---------- render ----------
  function setText(id, v) { const e = $(id); if (e.textContent !== String(v)) e.textContent = v; }

  function render(m) {
    M = m;
    const { routing, load, faults, canary, ab } = m;
    setText('load-sent', fmt(load.sent)); setText('load-dropped', fmt(load.dropped));
    if (!dirty.has('load') && document.activeElement !== $('load-rps') && document.activeElement !== $('load-users')) {
      $('load-rps').value = load.rps; $('load-users').value = load.users;
    }
    // traffic bar
    setText('traffic-mode', { bluegreen: 'Blue-green', canary: 'Canary', ab: 'A/B test' }[routing.mode] || routing.mode);
    setText('traffic-weight', routing.weight + '%');
    $('seg-cand').style.flexBasis = routing.weight + '%';
    $('seg-stable').style.flexBasis = (100 - routing.weight) + '%';
    $('seg-cand').classList.toggle('thin', routing.weight < 18); $('seg-stable').classList.toggle('thin', routing.weight > 82);
    // faults
    $('fault-errors').setAttribute('aria-pressed', String(faults.candidateErrorRate > 0));
    $('fault-latency').setAttribute('aria-pressed', String(faults.candidateExtraLatencyMs > 0));
    renderCanary(canary);
    renderAB(ab, routing);
  }

  function renderCanary(c) {
    const pill = $('canary-status'); pill.textContent = c.status.replace('_', ' '); pill.dataset.status = c.status;
    const lad = $('ladder');
    if (lad.children.length !== c.ladder.length) {
      lad.textContent = '';
      c.ladder.forEach((w, i) => { const li = document.createElement('li'); li.dataset.step = i; li.textContent = w + '%'; lad.append(li); });
    }
    const active = c.status === 'running' || c.status === 'complete';
    [...lad.children].forEach((li, i) => {
      li.classList.toggle('current', active && i === c.stepIndex);
      li.classList.toggle('done', active && i < c.stepIndex);
    });
    const pips = $('pips');
    if (pips.children.length !== c.holdWindows) {
      pips.textContent = '';
      for (let i = 0; i < c.holdWindows; i++) { const s = document.createElement('span'); s.className = 'pip'; pips.append(s); }
    }
    [...pips.children].forEach((p, i) => p.classList.toggle('on', c.status === 'running' && i < c.held));
    drawChart($('chart-err'), c.windows, (v) => v.errorRate, (s) => s + c.errMargin, (v) => pct(v, 1));
    drawChart($('chart-p95'), c.windows, (v) => v.p95Ms, (s) => s * c.p95Factor, (v) => Math.round(v) + '');
  }

  // Hand-written SVG line chart: stable, candidate, and the rollback threshold derived from the latest stable value.
  let chartSeen = new WeakMap();
  function drawChart(svg, wins, pick, thr, label) {
    const W = 360, H = 190, L = 48, R = 10, T = 10, B = 24;
    const sv = wins.map((w) => pick(w.stable)), cv = wins.map((w) => pick(w.candidate));
    const tv = sv.length ? thr(sv[sv.length - 1]) : 0;
    const max = Math.max(tv, ...sv, ...cv, 1e-9) * 1.15;
    const X = (i) => L + (i * (W - L - R)) / 29, Y = (v) => T + (1 - v / max) * (H - T - B);
    const path = (a) => a.map((v, i) => (i ? 'L' : 'M') + X(i).toFixed(1) + ' ' + Y(v).toFixed(1)).join(' ');
    let s = `<line class="axis" x1="${L}" x2="${W - R}" y1="${Y(0)}" y2="${Y(0)}"/><line class="axis" x1="${L}" x2="${L}" y1="${T}" y2="${H - B}"/>`;
    s += `<text x="${L - 4}" y="${T + 10}" text-anchor="end">${label(max)}</text><text x="${L - 4}" y="${H - B}" text-anchor="end">0</text>`;
    s += `<text x="${L}" y="${H - 4}">older</text><text x="${W - R}" y="${H - 4}" text-anchor="end">now</text>`;
    if (sv.length) {
      s += `<line class="ln thr" x1="${L}" x2="${W - R}" y1="${Y(tv)}" y2="${Y(tv)}"/>`;
      s += `<path class="ln stable" d="${path(sv)}"/><path class="ln cand" d="${path(cv)}"/>`;
      const last = wins[wins.length - 1].at;
      s += `<circle class="${chartSeen.get(svg) !== last ? 'last' : ''}" cx="${X(cv.length - 1)}" cy="${Y(cv[cv.length - 1])}" r="5" fill="var(--cand)"/>`;
      chartSeen.set(svg, last);
    } else s += `<text x="${W / 2}" y="${H / 2}" text-anchor="middle">no windows yet</text>`;
    svg.innerHTML = s;
  }

  function renderAB(a, routing) {
    const st = $('ab-status'); st.textContent = a.status; st.dataset.status = a.status;
    setText('ab-na', fmt(a.nA)); setText('ab-xa', fmt(a.xA)); setText('ab-ra', pct(a.rateA));
    setText('ab-nb', fmt(a.nB)); setText('ab-xb', fmt(a.xB)); setText('ab-rb', pct(a.rateB));
    setText('ab-z', a.z.toFixed(2)); setText('ab-p', a.p.toFixed(3)); setText('ab-lift', (a.lift * 100).toFixed(2) + ' pt');
    const v = $('verdict');
    if (v.dataset.verdict !== a.verdict) {
      v.dataset.verdict = a.verdict; v.textContent = a.verdict;
      v.classList.remove('flash'); void v.offsetWidth; v.classList.add('flash');
    }
    // lift chart: scale is symmetric around zero; elements move with CSS transitions on transform
    const ext = Math.max(0.04, Math.abs(a.ciLow), Math.abs(a.ciHigh), Math.abs(a.lift)) * 1.2;
    const X = (val) => 180 + (val / ext) * 170;
    const ci = $('lift-ci'), has = a.nA > 0 && a.nB > 0;
    const w = Math.max(2, X(a.ciHigh) - X(a.ciLow));
    ci.style.transform = `translate(${has ? X(a.ciLow) : 180}px, 0) scale(${has ? w : 1}, 1)`;
    const clears = has && (a.ciLow > 0 || a.ciHigh < 0);
    ci.classList.toggle('clears', clears); ci.classList.toggle('neg', clears && a.ciHigh < 0);
    $('lift-pt').style.transform = `translate(${has ? X(a.lift) : 180}px, 0)`;
    setText('lift-tmin', '-' + (ext * 100).toFixed(1) + ' pt'); setText('lift-tmax', '+' + (ext * 100).toFixed(1) + ' pt');
    setText('lift-text', has ? `CI ${(a.ciLow * 100).toFixed(2)} to ${(a.ciHigh * 100).toFixed(2)} pt: ${clears ? 'clears zero' : 'crosses zero'}` : 'no data yet');
    // progress
    const mn = Math.min(a.nA, a.nB), f = a.requiredN ? Math.min(1, mn / a.requiredN) : 0;
    $('progress-fill').style.width = (f * 100) + '%';
    $('progress').setAttribute('aria-valuenow', String(Math.round(f * 100)));
    setText('progress-text', fmt(mn)); setText('required-n', fmt(a.requiredN));
    // toggles
    $('ab-peeking').setAttribute('aria-pressed', String(a.peeking)); setText('ab-peeking', 'Peeking: ' + (a.peeking ? 'on' : 'off'));
    const sp = routing.split || a.split; $('ab-split').dataset.split = sp;
    $('ab-split').setAttribute('aria-pressed', String(sp === 'request')); setText('ab-split', 'Split by: ' + sp);
    if (!dirty.has('ab') && !aScope.contains(document.activeElement)) {
      $('ab-pa').value = a.pA; $('ab-pb').value = a.pB; $('ab-weight').value = a.weight;
    }
    // A/A tally
    const aa = a.aa, t = $('aa-tally');
    let txt = 'Run A/A ×20 to see the tally';
    if (aa.runsWanted > 0) {
      const n = aa.running ? aa.runsDone : aa.runsWanted;
      txt = `${aa.running ? `Running ${aa.runsDone}/${aa.runsWanted} · ` : ''}Peeking: ${aa.peekFalseWinners} of ${n} false winners · Fixed N: ${aa.fixedFalseWinners} of ${n}`;
    }
    if (t.textContent !== txt) { t.textContent = txt; t.classList.remove('flash'); void t.offsetWidth; t.classList.add('flash'); }
    t.dataset.runsDone = aa.runsDone;
  }

  // ---------- traffic dots ----------
  let inflight = 0;
  function dot(e) {
    const bar = $('traffic-bar'); if (inflight > 40 || document.hidden) return;
    const el = document.createElement('div');
    el.className = 'dot ' + e.variant + (e.status >= 500 ? ' err' : '');
    const w = bar.clientWidth, wt = M ? M.routing.weight : 0;
    const dest = e.variant === 'B' ? w * (1 - wt / 200) : w * ((100 - wt) / 200);
    $('dots').append(el); inflight++;
    const done = () => { el.remove(); inflight--; };
    if (reduced.matches) { el.style.transform = `translateX(${dest}px)`; setTimeout(done, 600); }
    else el.animate([{ transform: 'translateX(0)', opacity: 0.2 }, { transform: `translateX(${dest}px)`, opacity: 1 }], { duration: 600, easing: 'ease-out' }).onfinish = done;
  }

  // ---------- event log ----------
  function logLine(msg, cls) {
    const ul = $('log'), li = document.createElement('li');
    li.className = 'new ' + (cls || ''); li.textContent = msg;
    ul.prepend(li);
    while (ul.children.length > 200) ul.lastChild.remove();
  }

  // ---------- SSE ----------
  function connect() {
    const es = new EventSource('/api/events');
    const on = (t, f) => es.addEventListener(t, (ev) => { try { f(JSON.parse(ev.data)); } catch (e) { console.warn('bad frame', t); } });
    es.onopen = () => { $('conn').dataset.state = 'live'; $('conn').textContent = 'live'; };
    es.onerror = () => {
      es.close(); $('conn').dataset.state = 'down'; $('conn').textContent = 'reconnecting';
      setTimeout(connect, 3000);
    };
    on('metrics', render);
    on('routed', dot);
    on('promoted', (d) => logLine(d.message, 'promoted'));
    on('rolled_back', (d) => logLine(d.message, 'rolled_back'));
    on('log', (d) => logLine(d.message, 'log'));
  }
  showTab('canary');
  connect();
})();
