/* wecom-bot observability dashboard — vanilla JS, no build step. */
'use strict';

const state = { live: {}, liveAt: 0, sessions: [], rangeHours: 3, route: '',
  detail: null, detailChat: '', detailFetching: false, detailTimer: null };

/* ---------- helpers ---------- */
const $ = (sel, root = document) => root.querySelector(sel);
function h(strings, ...vals) {
  return strings.reduce((acc, s, i) => acc + s + (vals[i] == null ? '' : vals[i]), '');
}
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
function fmtTokens(n) {
  n = Number(n || 0);
  if (n >= 1e6) return (n / 1e6).toFixed(n >= 1e7 ? 0 : 1) + 'M';
  if (n >= 1e3) return (n / 1e3).toFixed(n >= 1e4 ? 0 : 1) + 'k';
  return String(n);
}
function fmtMs(ms) {
  ms = Number(ms || 0);
  if (ms < 1000) return ms + 'ms';
  if (ms < 60000) return (ms / 1000).toFixed(1) + 's';
  const m = Math.floor(ms / 60000), s = Math.round((ms % 60000) / 1000);
  return m + 'm' + String(s).padStart(2, '0') + 's';
}
function fmtDuration(ms) {
  const total = Math.max(0, Math.floor(ms / 1000));
  const hh = Math.floor(total / 3600), mm = Math.floor((total % 3600) / 60), ss = total % 60;
  return [hh, mm, ss].map((v) => String(v).padStart(2, '0')).join(':');
}
const ts = (iso) => { const d = new Date(iso); return isNaN(d) ? '—' : d.toLocaleTimeString('zh-CN', { hour12: false }); };
const dt = (iso) => { const d = new Date(iso); return isNaN(d) ? '—' : d.toLocaleString('zh-CN', { hour12: false, month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }); };
const pct = (v) => (Number(v || 0) * 100).toFixed(1) + '%';
async function api(path) {
  const res = await fetch(path, { headers: { Accept: 'application/json' } });
  if (res.status === 401) { location.assign('/login'); throw new Error('请重新登录'); }
  if (!res.ok) throw new Error((await res.text()) || res.statusText);
  const data = await res.json();
  if (path !== '/healthz') $('#updated').textContent = '数据获取于 ' + new Date().toLocaleTimeString('zh-CN', {hour12:false});
  return data;
}
// History changes less often than the SSE snapshots. Share cached responses
// and in-flight requests across repaints, including authoritative empty lists.
const historyCache = new Map();
const HISTORY_REFRESH_MS = 15000;
async function historyAPI(path) {
  let entry = historyCache.get(path);
  if (entry?.data && Date.now() - entry.at < HISTORY_REFRESH_MS) return entry.data;
  if (entry?.pending) return entry.pending;
  entry = entry || {};
  historyCache.set(path, entry);
  entry.pending = api(path).then((data) => {
    entry.data = data;
    entry.at = Date.now();
    return data;
  }).finally(() => { entry.pending = null; });
  return entry.pending;
}

// Avoid replacing unchanged fragments, preserving focus and text selection.
const paintedHTML = new WeakMap();
function paintHTML(el, html) {
  // Child slots may be painted separately; compare the source template rather
  // than serializing their changing DOM back into the parent.
  if (paintedHTML.get(el) === html) return false;
  el.innerHTML = html;
  paintedHTML.set(el, html);
  return true;
}

function liveSessions() {
  // Once SSE has spoken, an empty snapshot really means no live processes.
  return state.liveAt ? Object.values(state.live) : state.sessions.filter((row) => row.live).map((row) => row.live);
}
function liveCards(sessions, limit = sessions.length) {
  return sessions.length ? `<div class="cards">${sessions.slice().sort(sortSessions).slice(0, limit).map(sessionCard).join('')}</div>`
    : '<div class="panel empty">当前没有活跃子进程。</div>';
}

function statePill(st) {
  const map = { running: ['run', '运行'], waiting: ['start', '等待'], idle: ['idle', '空闲'], starting: ['start', '启动'], dead: ['dead', '已退出'] };
  const [cls, label] = map[st] || ['', st || '未知'];
  return `<span class="pill ${cls}">${label}</span>`;
}
const toneColor = { muted: 'var(--muted)', blue: 'var(--blue)', orange: 'var(--orange)', yellow: 'var(--gold)', violet: 'var(--violet)', free: 'transparent' };

/* ---------- realtime ---------- */
function connectStream() {
  // Static captures (?shot) skip the SSE stream: a never-ending connection
  // keeps headless browsers from ever reporting the page as idle.
  if (location.search.includes('shot')) return;
  const es = new EventSource('/api/stream');
  es.addEventListener('snapshot', (ev) => {
    try {
      const data = JSON.parse(ev.data);
      state.live = {};
      for (const s of data.sessions || []) state.live[s.chatId] = s;
      state.liveAt = Date.now();
      setConn(true, '实时正常');
      $('#conn').title = `${data.liveSessions ?? 0} 会话 · ${data.activeTurns ?? 0} 运行中`;
      render(true);
    } catch (e) { /* ignore malformed frame */ }
  });
  es.onerror = () => setConn(false, '实时重连中');
  es.onopen = () => setConn(true, '实时已连接');
}
function setConn(ok, text) {
  const el = $('#conn');
  el.className = 'conn ' + (ok ? 'ok' : 'bad');
  $('#conn-text').textContent = text;
  el.title = text;
}
async function refreshHealth() {
  const el = $('#upstream');
  try {
    const health = await api('/healthz');
    el.className = 'conn ' + (health.wecomConnected ? 'ok' : 'bad');
    $('#upstream-text').textContent = health.wecomConnected ? '企微已连接' : '企微未连接';
    el.title = health.wecomError || (health.wecomConnected ? '企业微信连接正常' : '等待企业微信重新连接');
  } catch (e) {
    el.className = 'conn pending';
    $('#upstream-text').textContent = '企微状态未知';
    el.title = '无法获取服务状态';
  }
}
setInterval(() => {
  if (!state.liveAt) return;
  const age = Date.now() - state.liveAt;
  if (age > 3000) setConn(false, '实时延迟 ' + Math.round(age / 1000) + 's');
}, 1500);

/* ---------- router ---------- */
function route() {
  const hash = location.hash || '#/overview';
  const [, tab, id] = hash.split('/');
  state.route = hash;
  document.querySelectorAll('.tabs a').forEach((a) => {
    // A turn page belongs to the turns tab; a session page to the sessions tab.
    a.classList.toggle('active', a.dataset.tab === tab
      || (tab === 'session' && a.dataset.tab === 'sessions')
      || (tab === 'turn' && a.dataset.tab === 'turns'));
  });
  if (tab === 'session' && id) return renderDetail(decodeURIComponent(id));
  // Leaving the detail view stops its poller.
  stopDetailRefresh();
  state.detail = null;
  state.detailChat = '';
  if (tab === 'turn' && id) return renderTurn(decodeURIComponent(id));
  if (tab === 'sessions') return renderSessions();
  if (tab === 'turns') return renderTurns();
  if (tab === 'events') return renderEvents();
  return renderOverview();
}
window.addEventListener('hashchange', route);

function render(liveOnly) {
  if (!liveOnly) return route();
  // Keep the current page but refresh live-dependent fragments.
  const tab = (location.hash || '#/overview').split('/')[1];
  if (tab === 'session' && state.detail) return paintDetail(true);
  if (tab === 'sessions' || tab === 'overview' || !tab) return route();
}

// refreshDetail re-fetches the detail payload so newly persisted turns appear
// in the table without leaving the page.
//
// The trigger cannot be the live turn counter: `live.turns` counts turns in the
// current subprocess and restarts from zero on every resume, while the table
// shows every recorded turn. Comparing them would never fire. Instead the view
// polls on its own cadence while it is open — one small request every few
// seconds, skipped while a fetch is already in flight.
const DETAIL_REFRESH_MS = 3000;

async function refreshDetail() {
  const chatId = state.detailChat;
  if (!chatId || state.detailFetching) return;
  state.detailFetching = true;
  try {
    const detail = await api('/api/sessions/' + encodeURIComponent(chatId) + '?turns=' + turnPageSize());
    if (state.detailChat !== chatId) return;
    // Only repaint when something actually changed, so typing and scrolling are
    // not disturbed every few seconds.
    if (!detailChanged(detail)) {
      state.detail = detail;
      return;
    }
    state.detail = detail;
    paintDetail(true);
  } catch (e) {
    /* keep showing the last good table rather than blanking the page */
  } finally {
    state.detailFetching = false;
  }
}

// detailChanged reports whether the freshly fetched payload differs enough from
// the rendered one to be worth a repaint.
function detailChanged(next) {
  const prev = state.detail;
  if (!prev) return true;
  if ((next.turnTotal ?? 0) !== (prev.turnTotal ?? 0)) return true;
  const a = next.turnsList?.[0];
  const b = prev.turnsList?.[0];
  if (!a || !b) return false;
  return a.id !== b.id || a.finishedAt !== b.finishedAt;
}

// startDetailRefresh keeps one timer alive for the detail view; leaving the
// page or switching chats cancels it.
function startDetailRefresh() {
  stopDetailRefresh();
  state.detailTimer = setInterval(refreshDetail, DETAIL_REFRESH_MS);
}

function stopDetailRefresh() {
  if (state.detailTimer) {
    clearInterval(state.detailTimer);
    state.detailTimer = null;
  }
}

// turnPageSize is how many recent turns the detail view keeps loaded.
function turnPageSize() {
  return 50;
}

/* ---------- overview ---------- */
// Time ranges offered on the overview. Each one drives both the KPI cards and
// the token chart; the server picks a slice width that suits the span.
const RANGES = [
  { hours: 168, label: '7 天', axis: '7 天前', kpi: '近 7 天' },
  { hours: 72, label: '3 天', axis: '3 天前', kpi: '近 3 天' },
  { hours: 24, label: '24 小时', axis: '24h 前', kpi: '近 24h' },
  { hours: 3, label: '3 小时', axis: '3h 前', kpi: '近 3h' },
];
function currentRange() {
  const want = state.rangeHours ?? 3;
  return RANGES.find((r) => r.hours === want) || RANGES[3];
}

async function renderOverview() {
  const app = $('#app');
  const range = currentRange();
  const path = `/api/overview?hours=${range.hours}`;
  const target = location.hash;
  let ov;
  try {
    ov = await historyAPI(path);
    if (!state.liveAt) {
      try { state.sessions = (await historyAPI('/api/sessions')).sessions || []; }
      catch (e) { /* history is still useful without live cards */ }
    }
  } catch (e) {
    if (location.hash === target && currentRange().hours === range.hours) app.innerHTML = `<div class="empty">加载失败：${esc(e.message)}</div>`;
    return;
  }
  if (location.hash !== target || currentRange().hours !== range.hours) return;
  if (!$('#overview-history', app)) {
    app.innerHTML = '<div id="overview-history"></div><section style="margin-top:18px"><div class="row" style="justify-content:space-between;margin-bottom:10px"><span class="label">实时会话</span><a class="faint mono" href="#/sessions" style="font-size:12px">全部 →</a></div><div id="overview-live"></div></section>';
  }
  const sessions = liveSessions();
  const changed = paintHTML($('#overview-history', app), h`
    <section class="kpis">
      <div id="overview-live-kpi" style="display:contents"></div>
      ${kpi(`${range.kpi} 轮次`, ov.turns ?? 0, `失败 ${ov.failedTurns ?? 0}`, 'blue')}
      ${kpi('缓存命中率', ov.cacheHitRate ? pct(ov.cacheHitRate) : '—', '按输入 token', 'gold')}
      ${kpi('输入 token', fmtTokens(ov.tokens?.input), `缓存 ${fmtTokens(ov.tokens?.cached)} · 新 ${fmtTokens(ov.tokens?.new)}`, '')}
      ${kpi('输出 token', fmtTokens(ov.tokens?.output), `推理 ${fmtTokens(ov.tokens?.reasoning)}`, '')}
      ${kpi('轮次耗时', fmtMs(ov.p95Ms), `P50 ${fmtMs(ov.p50Ms)} · 均值 ${fmtMs(ov.avgMs)}`, '')}
    </section>
    <section class="panel" style="margin-top:14px">
      <div class="panel-h chart-heading">
        <h3>${range.label} token</h3>
        <div class="chart-controls">
          <nav class="tabs range-tabs" data-range aria-label="统计时间范围">
            ${RANGES.map((r) => `<a href="#/overview" data-hours="${r.hours}" class="${r.hours === range.hours ? 'active' : ''}">${r.label}</a>`).join('')}
          </nav>
          <span class="faint mono">${ov.buckets?.length ?? 0} 段 · 每段 ${sliceLabel(range.hours, ov.buckets?.length ?? 0)}</span>
        </div>
      </div>
      <div class="chart">
        <div class="legend">
          <span><i style="background:var(--teal)"></i>缓存命中</span>
          <span><i style="background:var(--gold)"></i>未缓存</span>
          <span><i style="background:var(--blue)"></i>输出</span>
          <span><i style="background:var(--red)"></i>失败轮次</span>
        </div>
        ${stackChart(ov.buckets || [], range.axis)}
      </div>
    </section>
  `);
  const active = sessions.filter((s) => s.state === 'running' || s.state === 'waiting').length;
  paintHTML($('#overview-live-kpi', app), kpi('活跃会话', sessions.length, `运行中 ${active}`, 'teal'));
  paintHTML($('#overview-live', app), liveCards(sessions, 6));
  if (!changed) return;
  for (const link of app.querySelectorAll('[data-range] a')) {
    link.addEventListener('click', (ev) => {
      ev.preventDefault();
      state.rangeHours = Number(link.dataset.hours);
      historyCache.delete(`/api/overview?hours=${state.rangeHours}`);
      renderOverview();
    });
  }
}

// sliceLabel renders the width of one chart bar for the chosen range.
function sliceLabel(hours, buckets) {
  if (!buckets) return '—';
  const minutes = Math.max(1, Math.round((hours * 60) / buckets));
  if (minutes < 60) return `${minutes} 分钟`;
  const h = minutes / 60;
  return Number.isInteger(h) ? `${h} 小时` : `${h.toFixed(1)} 小时`;
}

function kpi(label, value, sub, tone) {
  return `<div class="kpi ${tone}"><div class="label">${esc(label)}</div><div class="val">${value}</div><div class="sub">${esc(sub)}</div></div>`;
}

// stackChart renders the token timeline. axisStart labels the left edge with
// the range that is being shown.
function stackChart(buckets, axisStart) {
  const W = 1200, H = 150, pad = 2;
  if (!buckets.length) return '<div class="empty">暂无数据</div>';
  const peak = Math.max(0, ...buckets.map((b) => (b.cached || 0) + (b.new || 0) + (b.output || 0)));
  const max = Math.max(1, peak);
  const bw = W / buckets.length;
  let svg = `<svg viewBox="0 0 ${W} ${H}" width="100%" height="${H}" preserveAspectRatio="none">`;
  buckets.forEach((b, i) => {
    const x = i * bw + pad, w = Math.max(1, bw - pad * 2);
    let y = H;
    const parts = [['cached', 'var(--teal)'], ['new', 'var(--gold)'], ['output', 'var(--blue)']];
    for (const [key, color] of parts) {
      const val = b[key] || 0;
      if (!val) continue;
      const hgt = (val / max) * (H - 6);
      y -= hgt;
      svg += `<rect x="${x}" y="${y}" width="${w}" height="${hgt}" fill="${color}" opacity="${key === 'output' ? .75 : .9}"></rect>`;
    }
    if (b.failed) {
      svg += `<rect x="${x}" y="${H - 3}" width="${w}" height="3" fill="var(--red)"></rect>`;
    }
  });
  // The axis reports the peak bar total; the chart scaling above uses the same
  // numbers, so derive both from one pass.
  svg += `</svg><div class="axis"><span>峰值 ${fmtTokens(peak)}</span><span>${esc(axisStart || '24h 前')}</span><span>现在</span></div>`;
  return svg;
}

/* ---------- sessions ---------- */
function sortSessions(a, b) {
  const rank = { running: 0, waiting: 1, starting: 2, idle: 3, dead: 4 };
  const ra = rank[a.state] ?? 9, rb = rank[b.state] ?? 9;
  if (ra !== rb) return ra - rb;
  return new Date(b.lastActivityAt || b.lastSeen || 0) - new Date(a.lastActivityAt || a.lastSeen || 0);
}

function sessionCard(s) {
  const ctx = s.context;
  const used = ctx ? ctx.used : 0;
  const budget = ctx ? ctx.budget : 0;
  const usedPct = budget ? Math.min(100, (used / budget) * 100) : 0;
  const segs = ctx?.segments?.length ? ctx.segments.filter((x) => x.key !== 'free') : [];
  let bar = '';
  if (segs.length) {
    bar = segs.map((x) => `<i style="width:${Math.max(0.4, x.percent)}%;background:${toneColor[x.tone] || 'var(--teal)'}" title="${esc(x.label)} ${x.tokens}"></i>`).join('');
  } else if (budget) {
    bar = `<i style="width:${usedPct}%;background:var(--teal)"></i>`;
  }
  // A running turn has not settled yet, so its usage is not in the totals.
  // Show the last completed turn instead of a misleading zero.
  const live = s.state === 'running' || s.state === 'waiting';
  const tok = live && s.last?.usage
    ? { input: s.last.usage.turnInput, cached: s.last.usage.turnCached, output: s.last.usage.turnOutput, live: true }
    : { input: s.tokens?.input, cached: s.tokens?.cached, output: s.tokens?.output, live: false };
  const model = s.model || '—';
  return `<a class="card" href="#/session/${encodeURIComponent(s.chatId)}">
    <div class="card-head">
      <span class="chat">${esc(s.chatId)}</span>
      ${statePill(s.state)}
    </div>
    <div class="card-meta">
      <span>模型 <b>${esc(model)}</b></span>
      <span>轮次 <b>${s.turns ?? 0}</b></span>
      <span>失败 <b>${s.failedTurns ?? 0}</b></span>
    </div>
    <div class="ctxbar">${bar}</div>
    <div class="ctx-note">
      <span>${budget ? fmtTokens(used) + ' / ' + fmtTokens(budget) + ' ctx' : '上下文 未知'}</span>
      <span>${budget ? Math.round(usedPct) + '%' : ''}</span>
    </div>
    <div class="tokrow">
      <span>${tok.live ? '上轮输入' : '输入'} <b>${fmtTokens(tok.input)}</b></span>
      <span>缓存 <b>${fmtTokens(tok.cached)}</b></span>
      <span>输出 <b>${fmtTokens(tok.output)}</b></span>
      <span class="faint">${s.lastActivityAt ? ts(s.lastActivityAt) : ''}</span>
    </div>
  </a>`;
}

async function renderSessions() {
  const app = $('#app');
  const target = location.hash;
  let data;
  try { data = await historyAPI('/api/sessions'); }
  catch (e) {
    if (location.hash === target) app.innerHTML = `<div class="empty">加载失败：${esc(e.message)}</div>`;
    return;
  }
  if (location.hash !== target) return;
  state.sessions = data.sessions || [];
  const live = liveSessions();
  const liveIDs = new Set(live.map((s) => s.chatId));
  const offline = state.sessions.filter((row) => !liveIDs.has(row.chatId));
  if (!$('#sessions-live', app)) {
    app.innerHTML = '<div id="sessions-heading" class="row" style="justify-content:space-between;margin-bottom:12px"></div><div id="sessions-live"></div><div id="sessions-history"></div>';
  }
  paintHTML($('#sessions-heading', app), `<span class="label">会话 · ${live.length + offline.length}</span><span class="faint mono">实时 ${live.length}</span>`);
  paintHTML($('#sessions-live', app), liveCards(live));
  paintHTML($('#sessions-history', app), offline.length ? `<div class="label" style="margin:22px 0 10px">历史会话（进程已退出）</div><div class="cards">${offline.map(offlineCard).join('')}</div>` : '');
}

function offlineCard(x) {
  return `<a class="card" href="#/session/${encodeURIComponent(x.chatId)}">
    <div class="card-head"><span class="chat">${esc(x.chatId)}</span><span class="pill">历史</span></div>
    <div class="card-meta">
      <span>模型 <b>${esc(x.model || '—')}</b></span>
      <span>轮次 <b>${x.turns ?? 0}</b></span>
      <span>失败 <b>${x.failed ?? 0}</b></span>
    </div>
    <div class="tokrow">
      <span>输入 <b>${fmtTokens(x.tokensIn)}</b></span>
      <span>输出 <b>${fmtTokens(x.tokensOut)}</b></span>
      <span class="faint">${x.lastSeen ? dt(x.lastSeen) : ''}</span>
    </div>
  </a>`;
}

/* ---------- session detail ---------- */
async function renderDetail(chatId) {
  const app = $('#app');
  // Bind the route target before awaiting: a snapshot arriving during the
  // fetch must not be matched against the previous chat.
  state.detailChat = chatId;
  state.detail = null;
  state.detailFetching = false;
  let detail;
  try { detail = await api('/api/sessions/' + encodeURIComponent(chatId) + '?turns=' + turnPageSize()); }
  catch (e) { app.innerHTML = `<div class="empty">加载失败：${esc(e.message)}</div>`; return; }
  if (state.detailChat !== chatId) return; // navigated away meanwhile
  state.detail = detail;
  paintDetail(false);
  // Keep the table current while the view stays open.
  startDetailRefresh();
}

function paintDetail(liveOnly) {
  const d = state.detail;
  if (!d) return;
  const app = $('#app');
  const live = state.live[d.chatId] || d.live;
  const cur = live?.current;
  const ctx = live?.context;
  const turns = d.turnsList || [];
  const totalTurns = d.turnTotal ?? turns.length;
  void liveOnly;

  const ring = ctx && ctx.budget ? ringSVG(ctx) : '<div class="empty" style="padding:0">—</div>';

  const head = `<section class="detail-head">
    <div>
      <div class="row" style="gap:10px">
        <span class="chat">${esc(d.chatId)}</span>
        ${statePill(live?.state || (d.sessionId ? 'idle' : 'dead'))}
        ${cur ? `<span class="pill run"><span data-elapsed>${fmtDuration(Date.now() - new Date(cur.startedAt).getTime())}</span> · ${esc(cur.phase || 'running')}</span>` : ''}
      </div>
      <div class="detail-meta">
        <span>session <b>${esc(live?.sessionId || d.sessionId || '—')}</b></span>
        <span>模型 <b>${esc(live?.model || d.model || '—')}</b></span>
        <span>pid <b>${live?.pid || '—'}</b></span>
        <span>重启 <b>${live?.restarts ?? 0}</b></span>
        <span>cwd <b>${esc(live?.cwd || '—')}</b></span>
        <span>版本 <b>${esc(live?.nekocodeVersion || '—')}</b></span>
      </div>
    </div>
    <div class="row" style="gap:12px">${ring}
      <div class="gauge" style="min-width:150px">
        <div class="g no-bar"><span>轮次</span><span class="v">${live?.turns ?? d.turns}</span></div>
        <div class="g no-bar"><span>失败</span><span class="v">${live?.failedTurns ?? d.failed}</span></div>
        <div class="g no-bar"><span>输入 token</span><span class="v">${fmtTokens(live?.tokens?.input ?? d.tokensIn)}</span></div>
        <div class="g no-bar"><span>输出 token</span><span class="v">${fmtTokens(live?.tokens?.output ?? d.tokensOut)}</span></div>
      </div>
    </div>
  </section>`;

  const left = `<div class="grid">
    <section class="panel">
      <div class="panel-h">
        <h3>执行流水</h3>
        <span class="faint mono" style="font-size:12px">${live ? 'LIVE · ' + ts(live.lastActivityAt) : '已退出'}</span>
      </div>
      ${feedHTML(live, turns)}
    </section>
    <section class="panel">
      <div class="panel-h"><h3>轮次明细</h3><span class="faint mono" style="font-size:12px">${turns.length} / ${totalTurns}</span></div>
      ${turnStrip(cur ? 'cur' : 'last', cur, live?.last || turns[0])}
      ${turnsTable(turns)}
    </section>
  </div>`;

  const right = `<div class="grid">
    <section class="panel">
      <div class="panel-h"><h3>上下文构成</h3><span class="faint mono" style="font-size:12px">${ctx ? 'budget ' + fmtTokens(ctx.budget) : '未知'}</span></div>
      <div style="padding:12px 14px 14px">
        ${ctx ? contextHTML(ctx) : `<div class="empty" style="padding:16px 0">${live && live.state === 'running' ? '正在等待上下文数据…' : '尚未收到上下文数据'}</div>`}
      </div>
    </section>
  </div>`;

  rememberScroll();
  pruneScrollMemory();
  app.innerHTML = head + `<div class="split2" style="margin-top:14px">${left}${right}</div>`;
  restoreScroll();
  // The turn list is rebuilt on every repaint, so its rows need binding each
  // time; the helper skips rows that are already wired.
  bindTurnRows(app);
  // Keep the in-flight elapsed time ticking without waiting for the next
  // snapshot. The span is re-created on every repaint, so the ticker only
  // updates it when it still belongs to this turn.
  tickTurnClock(cur);
}

// Scroll positions survive the full innerHTML repaint that every live
// snapshot triggers; otherwise a scrolled-down feed jumps back to the top.
// Keyed by chat so switching sessions does not restore another one's offset.
const scrollMemory = new Map();
const scrollKey = (el) => (state.detailChat || '') + ':' + el.dataset.scroll;

// Only the most recent chat's offsets are worth keeping.
function pruneScrollMemory() {
  const prefix = (state.detailChat || '') + ':';
  for (const key of scrollMemory.keys()) {
    if (!key.startsWith(prefix)) scrollMemory.delete(key);
  }
}

function rememberScroll() {
  for (const el of document.querySelectorAll('[data-scroll]')) {
    scrollMemory.set(scrollKey(el), el.scrollTop);
  }
}

function restoreScroll() {
  for (const el of document.querySelectorAll('[data-scroll]')) {
    const saved = scrollMemory.get(scrollKey(el));
    if (saved != null) el.scrollTop = saved;
  }
}

function tickTurnClock(cur) {
  const el = document.querySelector('[data-elapsed]');
  if (!el || !cur) return;
  clearInterval(tickTurnClock.timer);
  // Both the header pill and the turn strip show the elapsed time; update
  // every node carrying the marker.
  tickTurnClock.timer = setInterval(() => {
    const nodes = document.querySelectorAll('[data-elapsed]');
    if (!nodes.length) { clearInterval(tickTurnClock.timer); return; }
    const text = fmtDuration(Date.now() - new Date(cur.startedAt).getTime());
    for (const node of nodes) node.textContent = text;
  }, 1000);
}

function ringSVG(ctx) {
  const r = 44, c = 2 * Math.PI * r;
  const pctUsed = Math.max(0, Math.min(1, ctx.percentUsed || (ctx.budget ? ctx.used / ctx.budget : 0)));
  const color = pctUsed > 0.85 ? 'var(--red)' : pctUsed > 0.65 ? 'var(--gold)' : 'var(--teal)';
  return `<div class="ring"><svg width="104" height="104" viewBox="0 0 104 104">
    <circle cx="52" cy="52" r="${r}" fill="none" stroke="var(--line)" stroke-width="7"></circle>
    <circle cx="52" cy="52" r="${r}" fill="none" stroke="${color}" stroke-width="7" stroke-linecap="round"
      stroke-dasharray="${c}" stroke-dashoffset="${c * (1 - pctUsed)}" style="transition:stroke-dashoffset .5s"></circle>
  </svg><div class="c"><b>${fmtTokens(ctx.used)}</b><span>${Math.round(pctUsed * 100)}%</span></div></div>`;
}

function contextHTML(ctx) {
  const segs = (ctx.segments || []).filter((s) => s.key !== 'free' && s.tokens > 0);
  const stack = segs.map((s) => `<i style="width:${Math.max(0.5, s.percent)}%;background:${toneColor[s.tone] || 'var(--teal)'}" title="${esc(s.label)}"></i>`).join('');
  const rows = (ctx.segments || []).map((s) => `<div class="seg">
      <em style="background:${toneColor[s.tone] || 'var(--teal)'};${s.key === 'free' ? 'border:1px solid var(--line)' : ''}"></em>
      <span>${esc(s.label)}</span>
      <span class="n">${fmtTokens(s.tokens)}</span>
      <span class="p">${(s.percent || 0).toFixed(1)}%</span>
    </div>`).join('');
  const cachePct = Math.round((ctx.cacheHitRatio || 0) * 100);
  return `<div class="stack">${stack}</div>
    <div class="seglist">${rows}</div>
    <div class="gauge" style="margin-top:14px;padding-top:12px;border-top:1px solid var(--line-soft)">
      <div class="g"><span>上下文</span><div class="t"><i style="width:${Math.min(100, Math.round((ctx.percentUsed || 0) * 100))}%;background:var(--teal)"></i></div><span class="v">${Math.round((ctx.percentUsed || 0) * 100)}%</span></div>
      <div class="g"><span>缓存命中</span><div class="t"><i style="width:${cachePct}%;background:var(--gold)"></i></div><span class="v">${cachePct}%</span></div>
      <div class="g"><span>消息</span><div class="t"><i style="width:100%;background:var(--blue);opacity:.35"></i></div><span class="v">${ctx.messageCount ?? 0}</span></div>
      <div class="g"><span>压缩</span><div class="t"><i style="width:100%;background:var(--violet);opacity:.35"></i></div><span class="v">${ctx.compactCount ?? 0}×</span></div>
    </div>`;
}

function feedHTML(live, turns) {
  const acts = (live?.state === 'running' && live.last && !live.last.finishedAt)
    ? (live.last.activities || [])
    : (turns[0]?.activities || live?.last?.activities || []);
  const cur = live?.current;
  const running = live?.state === 'running' || live?.state === 'waiting';
  if (!acts.length) {
    // A turn without tool calls has nothing to list. The phase it ran in is
    // shown in the header, so say what happened instead of implying a gap.
    const phase = cur?.phase || '';
    const hint = running
      ? (phase ? `正在 <b>${esc(phase)}</b>，尚未调用工具。` : '等待运行事件…')
      : '最近一轮没有记录工具活动。';
    return `<div class="empty" style="padding:26px">${hint}</div>`;
  }
  const icons = { tool: '⌕', thinking: '✳', phase: '◈', error: '!', subagent: '❖', notice: '·' };
  const rows = acts.slice().reverse().map((a) => {
    const isTool = a.kind === 'tool' || a.kind === 'error';
    const detail = a.detail ? ` <span class="faint mono">· ${esc(a.detail)}</span>` : '';
    const body = isTool
      ? `工具 <code>${esc(a.name || '?')}</code>${detail}`
      : a.kind === 'phase' ? `阶段 <b>${esc(a.name)}</b>`
      : a.kind === 'thinking' ? `推理 <span class="faint">· ${esc(a.detail || '')}</span>`
      : `<b>${esc(a.name || a.kind)}</b> ${esc(a.detail || '')}`;
    return `<div class="ev ${esc(a.kind)}">
      <span class="t">${ts(a.at)}</span>
      <span class="i">${icons[a.kind] || '·'}</span>
      <span class="m">${body}${a.isError ? ' <span class="faint">· 失败</span>' : ''}</span>
      <span class="d">${a.durationMs == null ? '—' : fmtMs(a.durationMs)}</span>
    </div>`;
  }).join('');
  return `<div class="feed" data-scroll="feed">${rows}</div>`;
}

// stopPill renders the terminal state badge for one turn.
function stopPill(t) {
  return t.isError
    ? `<span class="pill bad" title="${esc(t.stopReason || 'error')}">${esc(({cancelled:'已取消',error:'执行失败',error_during_execution:'执行失败'})[t.stopReason] || '执行失败')}</span>`
    : `<span class="pill ok" title="${esc(t.stopReason || 'success')}">${esc(({success:'已完成',completed:'已完成',cancelled:'已取消',max_steps:'达到步数上限'})[t.stopReason] || t.stopReason || '已完成')}</span>`;
}

// turnCells renders the cells every turn table shares. Column variants that
// differ between views (session link, context column) are added by callers.
function turnCells(t, whenFmt) {
  const tool = `${t.toolCalls ?? 0} / ${t.toolErrors ? `<span style="color:var(--red)">${t.toolErrors}✗</span>` : 0}`;
  return `<td class="mono">${whenFmt(t.finishedAt)}</td>
    <td class="num">${fmtMs(t.durationMs)}</td>
    <td class="num">${t.stepCount ?? 0}</td>
    <td class="num">${tool}</td>
    <td class="num">${fmtTokens(t.usage?.turnInput)}</td>
    <td class="num" style="color:var(--teal)">${fmtTokens(t.usage?.turnCached)}</td>
    <td class="num" style="color:var(--blue)">${fmtTokens(t.usage?.turnOutput)}</td>
    <td class="num faint">${t.usage?.contextTokens == null ? '—' : fmtTokens(t.usage.contextTokens)}</td>`;
}

// turnsTable lists recent turns inside a fixed-height scroller so a long
// history does not stretch the whole page. The scroll position survives the
// per-snapshot repaint through data-scroll.
function turnsTable(turns) {
  if (!turns.length) return '<div class="empty">还没有完成的轮次。</div>';
  const rows = turns.map((t) => `<tr class="clickable" data-turn="${esc(t.id)}">${turnCells(t, ts)}<td>${stopPill(t)}</td></tr>`).join('');
  return `<div class="tablescroll" data-scroll="turns"><table>
    <thead><tr><th>时间</th><th class="r">耗时</th><th class="r">步数</th><th class="r">工具</th>
      <th class="r">输入</th><th class="r">缓存</th><th class="r">输出</th><th class="r">上下文</th><th>状态</th></tr></thead>
    <tbody>${rows}</tbody></table></div>`;
}

// turnStrip renders the in-flight (or most recent) turn as a single line above
// the turn list. It carries only the headline numbers: the table below already
// lists every per-turn field, so repeating them here just forces a wrap.
// Token usage only settles with the result frame, so an in-flight turn says so
// instead of showing zeros.
function turnStrip(kind, cur, last) {
  const cell = (k, v) => `<span class="cell"><span class="k">${k}</span> <span class="v">${esc(v)}</span></span>`;
  if (kind === 'cur' && cur) {
    const elapsed = fmtDuration(Date.now() - new Date(cur.startedAt).getTime());
    return `<div class="turnstrip">
      <span class="state">● 运行中</span>
      <span class="cell"><span class="k">已用</span> <span class="v" data-elapsed>${elapsed}</span></span>
      ${cell('阶段', cur.phase || '—')}
      ${cell('工具', `${cur.toolCalls ?? 0} 次`)}
      <span class="sep"></span>
      <span class="k mono">token 完成后结算</span>
    </div>`;
  }
  if (!last) {
    return `<div class="turnstrip"><span class="k">还没有完成的轮次。</span></div>`;
  }
  const failed = last.isError;
  const total = (last.usage?.turnInput || 0) + (last.usage?.turnOutput || 0);
  return `<div class="turnstrip">
    <span class="state ${failed ? 'err' : ''}">${failed ? '✕ 最近一轮失败' : '✓ 最近一轮'}</span>
    ${cell('耗时', fmtMs(last.durationMs))}
    ${cell('工具', `${last.toolCalls ?? 0} 次${last.toolErrors ? ` / ${last.toolErrors} 失败` : ''}`)}
    ${cell('token', fmtTokens(total))}
    ${cell('缓存命中', hit(last))}
    <span class="sep"></span>
    ${cell('结束', ts(last.finishedAt))}
  </div>`;
}

function hit(t) {
  const c = t.usage?.turnCached || 0, n = t.usage?.turnNew || 0;
  return c + n ? ((c / (c + n)) * 100).toFixed(0) + '%' : '—';
}

/* ---------- turns ---------- */
// renderTurn shows one turn as its own page: the conversation that produced it,
// the execution trace, and the token/time accounting. It reads the recorded
// event stream through the API, so a turn recorded by an older process still
// shows its content as long as the file is there.
async function renderTurn(id) {
  const app = $('#app');
  const back = `<a href="#/turns" class="backlink">← 轮次</a>`;
  app.innerHTML = `<div class="turnhead">${back}</div><div class="empty">加载中…</div>`;

  let data;
  try { data = await api('/api/turns/' + encodeURIComponent(id)); }
  catch (e) {
    app.innerHTML = `<div class="turnhead">${back}</div>
      <div class="empty">加载失败：${esc(e.message)}</div>`;
    return;
  }
  const t = data.turn;
  const acts = t.activities || [];
  const usage = t.usage || {};
  const total = (usage.turnInput ?? 0) + (usage.turnOutput ?? 0);

  app.innerHTML = `<div class="turnhead">
      ${back}
      <a href="#/session/${encodeURIComponent(t.chatId)}" class="backlink faint">会话 ${esc(t.chatId)} →</a>
    </div>

    <div class="panel turnsummary">
      <div class="turnsummary-main">
        <span class="mono turnrun">${esc(t.runId || t.id)}</span>
        ${stopPill(t)}
        <span class="faint mono turnwhen">${dt(t.startedAt)} → ${dt(t.finishedAt)} · ${fmtMs(t.durationMs)}</span>
      </div>
      <div class="turnsplit">
        <div class="turnstat"><span class="label">步数</span><span class="v mono">${t.stepCount ?? 0}</span></div>
        <div class="turnstat"><span class="label">工具</span><span class="v mono">${t.toolCalls ?? 0}${t.toolErrors ? ` <span class="err">${t.toolErrors}✗</span>` : ''}</span></div>
        <div class="turnstat"><span class="label">输入</span><span class="v mono">${fmtTokens(usage.turnInput)}</span></div>
        <div class="turnstat"><span class="label">缓存</span><span class="v mono teal">${fmtTokens(usage.turnCached)}</span></div>
        <div class="turnstat"><span class="label">输出</span><span class="v mono blue">${fmtTokens(usage.turnOutput)}</span></div>
        <div class="turnstat"><span class="label">合计</span><span class="v mono">${fmtTokens(total)}</span></div>
        <div class="turnstat"><span class="label">上下文</span><span class="v mono">${fmtTokens(usage.contextTokens)}</span></div>
        ${t.model ? `<div class="turnstat"><span class="label">模型</span><span class="v mono">${esc(t.model)}</span></div>` : ''}
      </div>
      ${t.isError && t.error ? `<div class="turnerr"><span class="pill bad">错误</span><span class="mono">${esc(t.error)}</span></div>` : ''}
    </div>

    <div class="panel turnpanel">
      <div class="panel-h"><h3>对话</h3></div>
      <div class="turnbody">
        ${data.userInput ? `<div class="turnmsg"><div class="turnmsg-k">用户</div><div class="turnmsg-v">${esc(data.userInput)}</div></div>` : ''}
        ${data.assistantReply ? `<div class="turnmsg"><div class="turnmsg-k">回复</div><div class="turnmsg-v md">${renderMarkdown(data.assistantReply)}</div></div>` : ''}
        ${(!data.userInput && !data.assistantReply) ? '<div class="empty">该轮次没有录制消息内容（早期数据，或录制文件已被清理）。</div>' : ''}
      </div>
    </div>

    <div class="panel turnpanel">
      <div class="panel-h"><h3>执行流水</h3><span class="faint mono" style="font-size:12px">${acts.length} 条 · 最新在前</span></div>
      ${acts.length ? `<div class="evlist">${acts.map(activityRow).join('')}</div>` : '<div class="empty">没有记录工具活动。</div>'}
    </div>`;
}

// bindTurnRows makes every turn row open that turn's page. Call it after any
// render that produced tr[data-turn]; the bound flag keeps a repaint from
// stacking a second listener on a row that survived the update.
function bindTurnRows(root) {
  (root || document).querySelectorAll('tr[data-turn]').forEach((tr) => {
    if (tr.dataset.bound) return;
    tr.dataset.bound = '1';
    tr.addEventListener('click', () => {
      location.hash = '#/turn/' + encodeURIComponent(tr.dataset.turn);
    });
  });
}


// renderMarkdown turns an assistant reply into HTML. The input is escaped
// first and only a small set of constructs is recognised afterwards, so no
// model-produced text can inject markup: the only tags that reach the page are
// the ones this function writes.
//
// The supported subset is what replies actually use — fenced code, inline
// code, bold, headings, lists, tables and blockquotes — measured over the
// recorded transcripts rather than assumed.
function renderMarkdown(src) {
  const text = String(src ?? '').replace(/\r\n?/g, '\n');
  const lines = text.split('\n');
  const out = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];

    // Fenced code block: everything until the closing fence is literal.
    const fence = line.match(/^\s*```(\w*)\s*$/);
    if (fence) {
      const lang = fence[1];
      const body = [];
      i++;
      while (i < lines.length && !/^\s*```\s*$/.test(lines[i])) {
        body.push(lines[i]);
        i++;
      }
      i++; // closing fence
      out.push(`<pre class="md-code"${lang ? ` data-lang="${esc(lang)}"` : ''}><code>${esc(body.join('\n'))}</code></pre>`);
      continue;
    }

    // Table: a header row followed by a separator row.
    if (/^\s*\|/.test(line) && i + 1 < lines.length && /^\s*\|[\s:|-]+\|\s*$/.test(lines[i + 1])) {
      const cells = (l) => l.trim().replace(/^\||\|$/g, '').split('|').map((c) => c.trim());
      const head = cells(line);
      i += 2;
      const rows = [];
      while (i < lines.length && /^\s*\|/.test(lines[i])) {
        rows.push(cells(lines[i]));
        i++;
      }
      out.push(`<table class="md-table"><thead><tr>${head.map((c) => `<th>${inline(c)}</th>`).join('')}</tr></thead>`
        + `<tbody>${rows.map((r) => `<tr>${r.map((c) => `<td>${inline(c)}</td>`).join('')}</tr>`).join('')}</tbody></table>`);
      continue;
    }

    const heading = line.match(/^(#{1,6})\s+(.*)$/);
    if (heading) {
      const level = Math.min(6, heading[1].length + 2); // page already has h1-h3
      out.push(`<h${level} class="md-h">${inline(heading[2])}</h${level}>`);
      i++;
      continue;
    }

    // Lists: consecutive items of the same kind become one list.
    if (/^\s*([-*+]|\d+\.)\s+/.test(line)) {
      const ordered = /^\s*\d+\./.test(line);
      const items = [];
      while (i < lines.length && /^\s*([-*+]|\d+\.)\s+/.test(lines[i])) {
        items.push(lines[i].replace(/^\s*([-*+]|\d+\.)\s+/, ''));
        i++;
      }
      const tag = ordered ? 'ol' : 'ul';
      out.push(`<${tag} class="md-list">${items.map((it) => `<li>${inline(it)}</li>`).join('')}</${tag}>`);
      continue;
    }

    if (/^\s*>\s?/.test(line)) {
      const quote = [];
      while (i < lines.length && /^\s*>\s?/.test(lines[i])) {
        quote.push(lines[i].replace(/^\s*>\s?/, ''));
        i++;
      }
      out.push(`<blockquote class="md-quote">${inline(quote.join(' '))}</blockquote>`);
      continue;
    }

    if (line.trim() === '') { i++; continue; }

    // Paragraph: consecutive non-blank lines join with a line break.
    const para = [];
    while (i < lines.length && lines[i].trim() !== ''
      && !/^\s*```/.test(lines[i]) && !/^\s*#/.test(lines[i])
      && !/^\s*([-*+]|\d+\.)\s+/.test(lines[i]) && !/^\s*>/.test(lines[i])
      && !/^\s*\|/.test(lines[i])) {
      para.push(lines[i]);
      i++;
    }
    if (para.length === 0) para.push(lines[i++]);
    out.push(`<p class="md-p">${para.map(inline).join('<br>')}</p>`);
  }

  return out.join('');

  // inline handles the constructs that live inside one line. The text is
  // already going through esc() at each substitution point.
  function inline(t) {
    return esc(t)
      .replace(/`([^`]+)`/g, '<code class="md-inline">$1</code>')
      .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
      .replace(/(^|[^*])\*([^*\s][^*]*)\*/g, '$1<em>$2</em>');
  }
}

// activityRow renders one trace entry. The grid is four columns defined by
// .evrow: time, kind, what ran, how long. Detail stays in the third column and
// truncates, with the full text in the title so nothing is lost.
function activityRow(a) {
  const kind = a.isError ? 'bad' : (a.kind === 'tool' ? 'ok' : '');
  const label = a.kind === 'tool' ? (a.name || 'tool') : (a.kind || 'event');
  const detail = a.detail ? `<span class="faint"> ${esc(a.detail)}</span>` : '';
  // The arguments wrap instead of truncating: they are the payload of the row,
  // and a cut-off command line tells the reader nothing.
  return `<div class="evrow">
      <span class="k">${ts(a.at)}</span>
      <span><span class="pill ${kind}">${esc(a.kind || '—')}</span></span>
      <span class="c">${esc(label)}${detail}</span>
      <span class="d">${a.durationMs == null ? '—' : fmtMs(a.durationMs)}</span>
    </div>`;
}

async function renderTurns() {
  const app = $('#app');
  let data;
  try { data = await api('/api/turns?hours=168&limit=100'); } catch (e) { app.innerHTML = `<div class="empty">加载失败：${esc(e.message)}</div>`; return; }
  const turns = data.turns || [];
  app.innerHTML = `<div class="row" style="justify-content:space-between;margin-bottom:12px">
      <span class="label">近 7 天轮次 · ${data.total ?? turns.length}</span>
      <span class="faint mono" style="font-size:12px">点击行查看轮次详情 · 最多显示 100 条</span>
    </div>
    <div class="panel table-overflow" tabindex="0" aria-label="轮次列表，可横向滚动">${turns.length ? `<table>
      <thead><tr><th>结束</th><th>会话</th><th class="r">耗时</th><th class="r">步数</th><th class="r">工具</th>
        <th class="r">输入</th><th class="r">缓存</th><th class="r">输出</th><th>状态</th></tr></thead>
      <tbody>${turns.map((t) => `<tr class="clickable" data-turn="${esc(t.id)}">
        <td class="mono">${dt(t.finishedAt)}</td>
        <td class="mono">${esc(t.chatId)}</td>
        <td class="num">${fmtMs(t.durationMs)}</td>
        <td class="num">${t.stepCount ?? 0}</td>
        <td class="num">${t.toolCalls ?? 0} / ${t.toolErrors ? `<span style="color:var(--red)">${t.toolErrors}✗</span>` : 0}</td>
        <td class="num">${fmtTokens(t.usage?.turnInput)}</td>
        <td class="num" style="color:var(--teal)">${fmtTokens(t.usage?.turnCached)}</td>
        <td class="num" style="color:var(--blue)">${fmtTokens(t.usage?.turnOutput)}</td>
        <td>${stopPill(t)}</td>
      </tr>`).join('')}</tbody></table>` : '<div class="empty">还没有轮次记录。</div>'}</div>`;

  // A row opens its own page: the turn's conversation and execution trace need
  // the whole width, and folding them into the list would push the table around.
  // One click, one destination: the whole row opens the turn's page. A link
  // inside the row would compete with the row for the same click, and which
  // page you got would depend on where exactly you hit — jump to the session
  // from the turn page instead, which links there explicitly.
  bindTurnRows(app);
}

/* ---------- events ---------- */
// Event kinds carry machine names; the log shows a label and a tone so the
// difference between a normal exit and a failure is visible at a glance.
const EVENT_KINDS = {
  session_started: { label: '进程启动', tone: 'ok' },
  session_start_failed: { label: '启动失败', tone: 'bad' },
  session_resume_failed: { label: '恢复失败', tone: 'bad' },
  session_reaped: { label: '空闲回收', tone: 'idle' },
  session_exited: { label: '进程退出', tone: '' },
};

async function renderEvents() {
  const app = $('#app');
  let data;
  try { data = await api('/api/events?limit=200'); } catch (e) { app.innerHTML = `<div class="empty">加载失败：${esc(e.message)}</div>`; return; }
  const events = data.events || [];
  const rows = events.map((e) => {
    const meta = EVENT_KINDS[e.kind] || { label: e.kind, tone: '' };
    return `<div class="evrow">
        <span class="k">${dt(e.at)}</span>
        <span class="pill ${meta.tone}">${esc(meta.label)}</span>
        <span class="c">${esc(e.chatId || '—')}</span>
        <span class="d" title="${esc(e.detail)}">${esc(e.detail || '')}</span>
      </div>`;
  }).join('');
  app.innerHTML = `<div class="row" style="justify-content:space-between;margin-bottom:12px">
      <span class="label">生命周期事件 · ${events.length}</span>
      <span class="faint mono" style="font-size:12px">最新在前</span>
    </div>
    ${events.length ? `<div class="evlist events-list">${rows}</div>` : '<div class="panel empty">还没有事件。</div>'}`;
}

/* ---------- boot ---------- */
document.addEventListener('DOMContentLoaded', async () => {
  await refreshHealth();
  connectStream();
  route();
  setInterval(refreshHealth, 15000);
  setInterval(() => {
    const tab = (location.hash || '#/overview').split('/')[1] || 'overview';
    if (tab === 'overview' || tab === 'sessions' || tab === 'turns' || tab === 'events') route();
  }, 15000);
});
