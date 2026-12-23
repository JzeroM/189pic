/* Quark2Tianyi CAS - admin UI */
(() => {
  'use strict';

  const state = {
    view: 'overview',
    jobs: [],
    runs: [],
    settings: null,
    status: null,
    stats: null,
    runId: null,
    runTimer: null,
    qrTimer: null,
    logSince: 0,
    overviewTimer: null,
    statsAt: 0,
    browse: null,
    // Per-job file queue UI state survives the 4s polling re-render.
    expandedJobs: {},
    queueTab: {},
    stoppingFiles: {},
    resumingFiles: {},
    lastItems: {},
    defaultExts: 'mp4,mkv,avi,ts,m2ts,rmvb,rm,wmv,mov,flv,webm,mpg,mpeg,vob,3gp,m4v,f4v,asf,iso',
  };

  const $ = (sel, root = document) => root.querySelector(sel);
  const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));

  // on() binds only when the element exists: one missing element must never
  // kill the whole script again (that froze the entire UI once).
  function on(sel, ev, fn, opts) {
    const el = $(sel);
    if (el && el.addEventListener) el.addEventListener(ev, fn, opts);
    return el;
  }

  // ---------- theme ----------
  // The inline script in index.html applies the saved/system theme before CSS
  // paints (no flash); these helpers keep the toggle in sync and persist only
  // explicit user choices.
  function currentTheme() {
    return document.documentElement.getAttribute('data-theme') === 'dark' ? 'dark' : 'light';
  }

  function syncThemeToggle() {
    const btn = $('#themeToggle');
    if (!btn) return;
    const dark = currentTheme() === 'dark';
    btn.textContent = dark ? '☀️ 明亮' : '🌙 暗色';
    btn.title = dark ? '切换到明亮主题' : '切换到暗色主题';
  }

  function applyTheme(theme, persist) {
    const next = theme === 'dark' ? 'dark' : 'light';
    document.documentElement.setAttribute('data-theme', next);
    if (persist) {
      try { localStorage.setItem('q2t-theme', next); } catch (_) {}
    }
    syncThemeToggle();
  }

  on('#themeToggle', 'click', () => {
    applyTheme(currentTheme() === 'dark' ? 'light' : 'dark', true);
  });

  if (window.matchMedia) {
    const mq = window.matchMedia('(prefers-color-scheme: dark)');
    const followSystem = ev => {
      let saved = null;
      try { saved = localStorage.getItem('q2t-theme'); } catch (_) {}
      if (saved !== 'light' && saved !== 'dark') {
        applyTheme(ev.matches ? 'dark' : 'light', false);
      }
    };
    if (mq.addEventListener) mq.addEventListener('change', followSystem);
    else if (mq.addListener) mq.addListener(followSystem);
  }
  syncThemeToggle();

  // Surface script errors instead of failing silently.
  window.addEventListener('error', ev => {
    try { toast('界面脚本错误：' + (ev.message || '未知错误'), true); } catch (_) {}
  });

  // ---------- helpers ----------
  function esc(s) {
    return String(s ?? '').replace(/[&<>"']/g, c => ({
      '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
    }[c]));
  }

  function fmtBytes(n) {
    n = Number(n) || 0;
    if (n < 1024) return n + ' B';
    const units = ['KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
    let i = -1;
    do { n /= 1024; i++; } while (n >= 1024 && i < units.length - 1);
    return n.toFixed(n >= 100 ? 0 : n >= 10 ? 1 : 2) + ' ' + units[i];
  }

  function fmtTime(ts) {
    if (!ts) return '—';
    const d = new Date(ts * 1000);
    if (isNaN(d.getTime())) return '—';
    const p = x => String(x).padStart(2, '0');
    return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
  }

  function fmtDuration(sec) {
    sec = Math.max(0, Math.floor(sec || 0));
    const d = Math.floor(sec / 86400);
    const h = Math.floor(sec % 86400 / 3600);
    const m = Math.floor(sec % 3600 / 60);
    if (d) return `${d} 天 ${h} 小时`;
    if (h) return `${h} 小时 ${m} 分`;
    if (m) return `${m} 分钟`;
    return `${sec} 秒`;
  }

  function statusLabel(s) {
    return ({
      running: '运行中', paused: '已停止', success: '成功', partial: '部分失败', failed: '失败',
      canceled: '已停止', skipped: '跳过', queued: '等待中',
    }[s] || s || '—');
  }

  function badge(s) {
    return `<span class="badge ${esc(s)}">${esc(statusLabel(s))}</span>`;
  }

  function toast(msg, isError = false) {
    const el = $('#toast');
    el.textContent = msg;
    el.className = 'toast' + (isError ? ' error' : '');
    clearTimeout(toast._t);
    toast._t = setTimeout(() => el.classList.add('hidden'), 3200);
  }

  async function api(path, opts = {}) {
    const options = { headers: {}, ...opts };
    if (options.body && typeof options.body !== 'string') {
      options.body = JSON.stringify(options.body);
      options.headers['Content-Type'] = 'application/json';
    }
    const res = await fetch(path, options);
    let data = null;
    try { data = await res.json(); } catch (_) { /* ignore */ }
    if (res.status === 401) {
      showLogin();
      throw new Error('未登录');
    }
    if (!res.ok) throw new Error((data && data.error) || `请求失败 (${res.status})`);
    return data;
  }

  // ---------- auth ----------
  function showLogin() {
    $('#loginPage').classList.remove('hidden');
    $('#app').classList.add('hidden');
    stopOverviewTimers();
  }

  function showApp() {
    $('#loginPage').classList.add('hidden');
    $('#app').classList.remove('hidden');
    refreshOverview();
    loadJobs();
    startOverviewTimers();
  }

  on('#loginForm', 'submit', async e => {
    e.preventDefault();
    $('#loginError').textContent = '';
    try {
      await api('/api/login', { method: 'POST', body: { password: $('#loginPassword').value } });
      $('#loginPassword').value = '';
      showApp();
    } catch (err) {
      $('#loginError').textContent = err.message || '登录失败';
    }
  });

  on('#speedTestBtn', 'click', async () => {
    const btn = $('#speedTestBtn');
    btn.disabled = true;
    btn.textContent = '测速中…（约 20 秒）';
    $('#speedTestResult').textContent = '正在测量夸克下载与天翼上传…';
    try {
      const r = await api('/api/speedtest', { method: 'POST' });
      $('#speedTestResult').innerHTML =
        `夸克下载：单连接 <b>${fmtSpeed(r.quarkSingle)}</b> · 4 连接 <b>${fmtSpeed(r.quarkMulti)}</b><br>` +
        `天翼上传：单连接 <b>${fmtSpeed(r.tianyiSingle)}</b> · 4 连接 <b>${fmtSpeed(r.tianyiMulti)}</b><br>` +
        `<b>瓶颈：${esc(r.bottleneck)}</b>${r.note ? '（' + esc(r.note) + '）' : ''}`;
    } catch (err) {
      $('#speedTestResult').textContent = '测速失败：' + err.message;
    } finally {
      btn.disabled = false;
      btn.textContent = '开始测速';
    }
  });

  on('#logoutBtn', 'click', async () => {
    try { await api('/api/logout', { method: 'POST' }); } catch (_) {}
    showLogin();
  });

  // ---------- navigation ----------
  function switchView(view) {
    state.view = view;
    $$('.tab').forEach(t => t.classList.toggle('active', t.dataset.view === view));
    $$('.view').forEach(v => v.classList.toggle('active', v.id === 'view-' + view));
    if (view === 'jobs') loadJobs();
    if (view === 'runs') loadRuns();
    if (view === 'settings') loadSettings();
    if (view === 'overview') refreshOverview();
  }
  $$('.tab').forEach(t => t.addEventListener('click', () => switchView(t.dataset.view)));
  document.addEventListener('click', e => {
    const go = e.target.closest('[data-goto]');
    if (go) switchView(go.dataset.goto);
  });

  // ---------- overview ----------
  async function refreshOverview(refreshStats = false) {
    if (state.view !== 'overview') return;
    try {
      const status = await api('/api/status');
      state.status = status;
      $('#healthDot').className = 'dot ok';
      $('#defaultPwdBanner').classList.toggle('hidden', !status.defaultPassword);
      $('#statFiles').textContent = status.summary?.files ?? 0;
      $('#statBytes').textContent = fmtBytes(status.summary?.bytes ?? 0);
      $('#statRuns').textContent = status.summary?.runs ?? 0;
      $('#uptime').textContent = '已运行 ' + fmtDuration(status.uptime);
      renderActive(status.active || []);
      renderRecentRuns(status.recentRuns || []);
      updateReadyBadges(status);
      if (refreshStats || !state.stats || Date.now() - state.statsAt > 60000) {
        loadStats();
      }
    } catch (err) {
      $('#healthDot').className = 'dot bad';
    }
  }

  async function loadStats() {
    state.statsAt = Date.now();
    try {
      const stats = await api('/api/stats');
      state.stats = stats;
      renderCapacity('quark', stats.quark);
      renderCapacity('tianyi', stats.tianyi);
    } catch (_) { /* keep previous */ }
  }

  function renderCapacity(cloud, cap) {
    const box = $(`#${cloud}Capacity`);
    if (!cap || (cap.error && !cap.total)) {
      box.innerHTML = `<span class="skeleton">${esc(cap?.error || '不可用')}</span>`;
      return;
    }
    const pct = cap.total > 0 ? Math.min(100, cap.used / cap.total * 100) : 0;
    box.innerHTML = `${fmtBytes(cap.used)} <small>/ ${fmtBytes(cap.total)}</small>
      <div class="bar"><i style="width:${pct.toFixed(1)}%"></i></div>
      <small>已用 ${pct.toFixed(1)}%</small>`;
  }

  function updateReadyBadges(status) {
    if (!state.settings) {
      $('#quarkBadge').textContent = status.quarkReady ? '已配置' : '未配置';
      $('#quarkBadge').className = 'badge ' + (status.quarkReady ? 'success' : '');
    }
    if (status.tianyiReady) {
      $('#tianyiBadge').textContent = '已登录';
      $('#tianyiBadge').className = 'badge success';
    } else if (!$('#tianyiBadge').dataset.busy) {
      $('#tianyiBadge').textContent = '未登录';
      $('#tianyiBadge').className = 'badge';
    }
  }

  // renderFiles renders the per-file live progress rows of a running job, so
  // parallel transfers show every file instead of only the last one updated.
  function renderFiles(files) {
    const list = (files || []).filter(f => f.status === 'running' || f.status === 'failed');
    if (list.length < 2) return '';
    return `<div class="file-rows">` + list.map(f => {
      const pct = Math.max(0, Math.min(100, f.progress || 0));
      const speeds = [];
      if (f.downSpeed > 0) speeds.push(`⬇ ${fmtSpeed(f.downSpeed)}`);
      if (f.upSpeed > 0) speeds.push(`⬆ ${fmtSpeed(f.upSpeed)}`);
      const state = f.status === 'failed'
        ? '<span class="speed-badge rapid">失败</span>'
        : phaseLabel(f.phase);
      const stall = f.stalled ? ' <span class="speed-badge rapid">⚠ 停滞·重试中</span>' : '';
      return `<div class="file-row${f.status === 'failed' ? ' bad' : ''}">
        <div class="file-row-head">
          <span class="file-name" title="${esc(f.path || f.name)}">${esc(f.name)}</span>
          <span class="file-pct">${pct}%</span>
        </div>
        <div class="progress thin"><i style="width:${pct}%"></i></div>
        <div class="file-row-meta">${state} ${speeds.join(' ')}${stall}${etaText(f.eta)}${f.detail ? ' · ' + esc(f.detail) : ''}</div>
      </div>`;
    }).join('') + `</div>`;
  }

  function renderActive(active) {
    const box = $('#activeList');
    if (!active.length) {
      box.className = 'active-list empty';
      box.textContent = '暂无运行中的任务';
      return;
    }
    box.className = 'active-list';
    box.innerHTML = active.map(a => `
      <div class="active-run">
        <div class="line1">
          <span class="name">${esc(a.jobName)}</span>
          <span class="pct">${a.progress || 0}%</span>
        </div>
        <div class="meta">${phaseLabel(a.phase)} ${esc(a.current || '准备中…')}</div>
        <div class="live-row">
          <div class="progress"><i style="width:${a.progress || 0}%"></i></div>
          ${speedBadge(a)}
        </div>
        ${renderFiles(a.files)}
        <div class="meta">成功 ${a.ok} · 跳过 ${a.skipped} · 失败 ${a.failed} · ${fmtBytes(a.bytes)}${etaText(a.eta)}</div>
      </div>`).join('');
  }

  function runTable(runs, compact = false) {
    if (!runs.length) return `<div class="empty-state">还没有运行记录</div>`;
    return `<table>
      <thead><tr>
        <th>任务</th><th>状态</th><th>开始时间</th>
        ${compact ? '' : '<th>耗时</th>'}
        <th>成功</th><th>跳过</th><th>失败</th><th>流量</th>
      </tr></thead>
      <tbody>${runs.map(r => {
        const dur = r.finishedAt ? (r.finishedAt - r.startedAt) : (r.live ? (Math.floor(Date.now() / 1000) - r.startedAt) : 0);
        return `<tr data-run="${r.id}" style="cursor:pointer">
          <td>${esc(r.jobName || ('#' + r.jobId))}</td>
          <td>${badge(r.live ? 'running' : r.status)}</td>
          <td class="num">${fmtTime(r.startedAt)}</td>
          ${compact ? '' : `<td class="num">${fmtDuration(dur)}</td>`}
          <td class="num">${r.ok}</td>
          <td class="num">${r.skipped}</td>
          <td class="num">${r.failed}</td>
          <td class="num">${fmtBytes(r.bytes)}</td>
        </tr>`;
      }).join('')}</tbody></table>`;
  }

  function renderRecentRuns(runs) {
    $('#recentRuns').innerHTML = runTable(runs.slice(0, 6), true);
  }

  on('#recentRuns', 'click', e => {
    const tr = e.target.closest('[data-run]');
    if (tr) openRun(Number(tr.dataset.run));
  });

  function startOverviewTimers() {
    stopOverviewTimers();
    state.overviewTimer = setInterval(() => {
      if (state.view === 'overview') refreshOverview(false);
      else if (state.view === 'jobs') loadJobs();
      else if (state.view === 'runs') loadRuns();
    }, 4000);
  }
  function stopOverviewTimers() {
    if (state.overviewTimer) clearInterval(state.overviewTimer);
    state.overviewTimer = null;
  }

  // ---------- jobs ----------
  async function loadJobs() {
    try {
      state.jobs = await api('/api/jobs');
      renderJobs();
      syncRunFilter();
    } catch (err) {
      toast(err.message, true);
    }
  }

  function scheduleLabel(j) {
    if (j.triggerMode === 'interval') {
      return j.intervalMinutes === 0 ? '全天不间断监控' : `每 ${j.intervalMinutes} 分钟`;
    }
    return j.cron || '不定时';
  }

  function fmtSpeed(bps) {
    return fmtBytes(bps) + '/s';
  }

  // Constant speed strip next to the progress bar (both directions at once
  // in the streamed pipeline).
  function speedBadge(a) {
    if (!a) return '';
    const parts = [];
    if (a.downSpeed > 0) parts.push(`<span class="speed-badge">⬇ ${fmtSpeed(a.downSpeed)}</span>`);
    if (a.upSpeed > 0) parts.push(`<span class="speed-badge">⬆ ${fmtSpeed(a.upSpeed)}</span>`);
    if (a.rapid) parts.push('<span class="speed-badge rapid">⚡ 秒传</span>');
    if (a.stalled) parts.push('<span class="speed-badge rapid">⚠ 停滞·重试中</span>');
    return parts.join(' ');
  }

  // Historical per-file transfer summary for the run detail table.
  function transferCell(it) {
    if (it.rapid) return '<span class="speed-badge rapid">⚡ 秒传</span>';
    const bits = [];
    if (it.downloadSpeed > 0) bits.push('⬇ ' + fmtSpeed(it.downloadSpeed));
    if (it.uploadSpeed > 0) bits.push('⬆ ' + fmtSpeed(it.uploadSpeed));
    return bits.length ? `<span class="mono small">${bits.join(' → ')}</span>` : '';
  }

  function phaseLabel(phase) {
    return {
      download: '⬇ 下载中', hash: '# 计算哈希', upload: '⬆ 上传中',
      stream: '⬇/⬆ 流式传输中', cas: '📝 生成 CAS',
      prepare: '🔍 准备中', link: '🔗 获取直链', retry: '⏳ 退避重试',
    }[phase] || '';
  }

  function etaText(eta) {
    if (eta === undefined || eta === null || eta < 0) return '';
    return ' · 剩余约 ' + fmtDuration(eta);
  }

  function triggerLabel(j) {
    if (j.triggerMode === 'interval') {
      return j.intervalMinutes === 0 ? '不间断监控' : '间隔调用';
    }
    return '定时调用';
  }

  const FILE_QUEUE_TABS = [
    // paused: stopped in place — keeps its row here so 续传 is one click away.
    { key: 'running', label: '进行中', statuses: ['running', 'paused'] },
    { key: 'queued', label: '等待中', statuses: ['queued'] },
    { key: 'success', label: '成功', statuses: ['success'] },
    { key: 'failed', label: '失败', statuses: ['failed'] },
    { key: 'other', label: '其他', statuses: ['skipped', 'canceled', 'cancelled', 'stopped'] },
  ];

  function fileQueueTab(status) {
    const st = String(status || '');
    const tab = FILE_QUEUE_TABS.find(t => t.statuses.includes(st));
    return tab ? tab.key : 'other';
  }

  function defaultQueueTab(files) {
    const counts = {};
    (files || []).forEach(f => {
      const key = fileQueueTab(f.status);
      counts[key] = (counts[key] || 0) + 1;
    });
    if (counts.running) return 'running';
    const first = FILE_QUEUE_TABS.find(t => counts[t.key]);
    return first ? first.key : 'running';
  }

  function historyFiles(items) {
    return (items || []).map(it => ({
      name: it.name,
      path: it.sourcePath || it.name,
      size: it.size,
      progress: it.progress || 0,
      status: it.status,
      rapid: it.rapid,
      downSpeed: it.downloadSpeed || 0,
      upSpeed: it.uploadSpeed || 0,
      detail: it.error || '',
      eta: -1,
      phase: '',
    }));
  }

  async function ensureLastItems(runId) {
    if (!runId || state.lastItems[runId]) return;
    state.lastItems[runId] = { loading: true, items: [] };
    try {
      const items = (await api(`/api/runs/${runId}/items`)) || [];
      state.lastItems[runId] = { loading: false, items };
    } catch (err) {
      state.lastItems[runId] = { loading: false, items: [], error: err.message || '加载失败' };
    }
    if (state.view === 'jobs') renderJobs();
  }

  function renderQueueRow(job, f) {
    const pct = Math.max(0, Math.min(100, f.progress || 0));
    const speeds = [];
    if (f.downSpeed > 0) speeds.push(`⬇ ${fmtSpeed(f.downSpeed)}`);
    if (f.upSpeed > 0) speeds.push(`⬆ ${fmtSpeed(f.upSpeed)}`);
    const group = fileQueueTab(f.status);
    const paused = f.status === 'paused';
    const stateText = group === 'running'
      ? (paused ? '已停止' : (phaseLabel(f.phase) || '传输中'))
      : statusLabel(f.status);
    const path = f.path || f.name;
    const key = job.id + '|' + path;
    const stopping = !!state.stoppingFiles[key];
    const resuming = !!state.resumingFiles[key];
    let actionBtn = '';
    if (paused) {
      // 停止态：按钮变成「续传」，点一下从检查点继续
      actionBtn = job.running
        ? `<button type="button" class="btn small file-resume-btn" data-action="resume-file" data-id="${job.id}" data-path="${esc(path)}" ${resuming ? 'disabled' : ''}>${resuming ? '续传中…' : '续传'}</button>`
        : '';
    } else if (group === 'running' && job.running) {
      actionBtn = `<button type="button" class="btn small danger file-stop-btn" data-action="stop-file" data-id="${job.id}" data-path="${esc(path)}" ${stopping ? 'disabled' : ''}>${stopping ? '停止中…' : '停止'}</button>`;
    }
    const stopBtn = actionBtn;
    const badgeClass = group === 'running' ? (paused ? 'paused' : 'running')
      : group === 'success' ? 'success'
        : group === 'failed' ? 'failed'
          : (f.status === 'canceled' ? 'canceled' : 'skipped');
    return `<div class="file-row queue-file${f.status === 'failed' ? ' bad' : ''}${paused ? ' paused' : ''}">
      <div class="file-row-head">
        <span class="file-name" title="${esc(path)}">${esc(f.name)}</span>
        <span class="file-row-actions">
          <span class="badge ${badgeClass}">${esc(paused ? '已停止' : statusLabel(f.status))}</span>
          <span class="file-pct">${pct}%</span>
          ${stopBtn}
        </span>
      </div>
      <div class="progress thin"><i style="width:${pct}%"></i></div>
      <div class="file-row-meta">${stateText} ${speeds.join(' ')}${f.stalled ? ' <span class="speed-badge rapid">⚠ 停滞·重试中</span>' : ''}${f.eta >= 0 ? etaText(f.eta) : ''}${f.detail ? ' · ' + esc(f.detail) : ''}</div>
    </div>`;
  }

  function renderFileQueue(job, files, opts = {}) {
    if (!state.expandedJobs[job.id]) return '';
    if (opts.loading) {
      return `<div class="job-queue"><div class="queue-empty muted small">加载文件记录中…</div></div>`;
    }
    if (opts.error) {
      return `<div class="job-queue"><div class="queue-empty muted small">加载文件记录失败：${esc(opts.error)}</div></div>`;
    }
    const list = files || [];
    const counts = {};
    list.forEach(f => {
      const key = fileQueueTab(f.status);
      counts[key] = (counts[key] || 0) + 1;
    });
    let tab = state.queueTab[job.id];
    if (!tab || !FILE_QUEUE_TABS.some(t => t.key === tab)) {
      tab = defaultQueueTab(list);
      state.queueTab[job.id] = tab;
    }
    const tabs = FILE_QUEUE_TABS.map(t => `<button type="button" class="queue-tab${t.key === tab ? ' active' : ''}" data-action="queue-tab" data-queue-tab="${t.key}" data-id="${job.id}">${t.label} <b>${counts[t.key] || 0}</b></button>`).join('');
    const shown = list.filter(f => fileQueueTab(f.status) === tab);
    const body = shown.length
      ? `<div class="file-rows">${shown.map(f => renderQueueRow(job, f)).join('')}</div>`
      : `<div class="queue-empty muted small">暂无该状态文件</div>`;
    // data-qid: 轮询重渲染时按任务恢复队列内滚动位置（4 秒一次的全量重建
    // 会把滚动条弹回顶部，长队列里「重置记录/删除」按钮因此永远够不着）。
    return `<div class="job-queue" data-qid="${job.id}"><div class="queue-tabs">${tabs}</div>${body}</div>`;
  }

  function renderJobs() {
    const box = $('#jobsList');
    if (!state.jobs.length) {
      box.innerHTML = `<div class="card empty-state">还没有任务。点击右上角「新建任务」，把夸克目录同步到天翼。</div>`;
      return;
    }
    // 轮询全量重建会重置滚动：先记下窗口与各展开队列的滚动位置，重建后恢复。
    const pageY = window.scrollY;
    const qScrolls = {};
    box.querySelectorAll('.job-queue[data-qid]').forEach(q => { qScrolls[q.dataset.qid] = q.scrollTop; });
    box.innerHTML = state.jobs.map(j => {
      const last = j.lastRun;
      const expanded = !!state.expandedJobs[j.id];
      let queueHtml = '';
      if (expanded) {
        if (j.running && j.live) {
          queueHtml = renderFileQueue(j, j.live.files || []);
        } else if (last) {
          const cache = state.lastItems[last.id];
          if (!cache) {
            ensureLastItems(last.id);
            queueHtml = renderFileQueue(j, [], { loading: true });
          } else if (cache.loading) {
            queueHtml = renderFileQueue(j, [], { loading: true });
          } else if (cache.error) {
            queueHtml = renderFileQueue(j, [], { error: cache.error });
          } else {
            queueHtml = renderFileQueue(j, historyFiles(cache.items));
          }
        } else {
          queueHtml = renderFileQueue(j, []);
        }
      }
      return `<div class="job-card">
        <div>
          <div class="job-title">
            ${esc(j.name)}
            ${badge(j.running ? 'running' : (last ? last.status : ''))}
            ${j.paused && !j.running ? '<span class="badge partial">⏸ 已暂停</span>' : ''}
            ${j.enabled && !j.paused ? `<span class="badge">${triggerLabel(j)}已启用</span>` : ''}
            ${!j.enabled && !j.paused ? '<span class="badge">手动</span>' : ''}
          </div>
          <div class="job-paths">
            <div><b>夸克</b> ${esc(j.sourcePath)}</div>
            <div><b>天翼</b> ${esc(j.targetPath)}</div>
          </div>
          <div class="job-meta">
            <span>⏱ ${esc(scheduleLabel(j))}</span>
            <span>🧵 ${j.threads} 线程</span>
            <span>🧩 ${j.fileParallel || 4} 并行文件</span>
            <span>${j.deleteSource ? '🗑 完成后删除源文件' : '📌 保留源文件'}</span>
            <span>${j.skipExistingCas ? '跳过已有 CAS' : '强制重新同步'}</span>
            ${j.includeRules ? `<span>🔎 包含：${esc(j.includeRules)}</span>` : ''}
            ${last ? `<span>上次：${fmtTime(last.startedAt)} · 成功 ${last.ok} / 失败 ${last.failed}</span>` : '<span>尚未运行</span>'}
          </div>
          ${j.running && j.live ? `<div class="live-row">
              <div class="progress" style="max-width:420px"><i style="width:${j.live.progress}%"></i></div>
              ${speedBadge(j.live)}
            </div>
            <div class="muted small">${phaseLabel(j.live.phase)} ${esc(j.live.current || '')} · ${j.live.progress}%${etaText(j.live.eta)}</div>` : ''}
          <div class="queue-toggle-row">
            <button class="btn small ghost" data-action="toggle-queue" data-id="${j.id}">${expanded ? '收起文件队列' : '展开文件队列'}</button>
          </div>
          ${queueHtml}
        </div>
        <div class="job-actions">
          ${j.running
            ? `<button class="btn small danger" data-action="stop" data-id="${j.id}">停止</button>`
            : (j.resumable
              ? `<button class="btn small primary" data-action="resume" data-id="${j.id}">续传</button>
                 <button class="btn small ghost" data-action="fresh" data-id="${j.id}" title="删除断点检查点，从头重新传输全部文件">从头开始</button>`
              : `<button class="btn small primary" data-action="run" data-id="${j.id}">立即运行</button>`)}
          <button class="btn small ghost" data-action="edit" data-id="${j.id}" ${j.running ? 'disabled title="运行中不可编辑，请先停止"' : ''}>编辑</button>
          <button class="btn small ghost" data-action="forget" data-id="${j.id}" title="清空已完成记录，下次重新扫描" ${j.running ? 'disabled title="运行中不可操作，请先停止"' : ''}>重置记录</button>
          <button class="btn small danger" data-action="delete" data-id="${j.id}" ${j.running ? 'disabled title="运行中不可删除，请先停止"' : ''}>删除</button>
        </div>
      </div>`;
    }).join('');
    // 恢复滚动位置（见上）：窗口 + 每个展开队列内部。
    box.querySelectorAll('.job-queue[data-qid]').forEach(q => {
      const v = qScrolls[q.dataset.qid];
      if (v) q.scrollTop = v;
    });
    if (pageY) window.scrollTo(0, pageY);
  }

  on('#jobsList', 'click', async e => {
    const btn = e.target.closest('[data-action]');
    if (!btn) return;
    const id = Number(btn.dataset.id);
    const job = state.jobs.find(j => j.id === id);
    try {
      if (btn.dataset.action === 'toggle-queue') {
        if (state.expandedJobs[id]) {
          delete state.expandedJobs[id];
        } else {
          state.expandedJobs[id] = true;
          if (job && !job.running && job.lastRun) ensureLastItems(job.lastRun.id);
        }
        renderJobs();
        return;
      }
      if (btn.dataset.action === 'queue-tab') {
        state.queueTab[id] = btn.dataset.queueTab;
        renderJobs();
        return;
      }
      if (btn.dataset.action === 'stop-file') {
        const filePath = btn.dataset.path;
        const key = id + '|' + filePath;
        if (state.stoppingFiles[key]) return;
        state.stoppingFiles[key] = true;
        renderJobs();
        try {
          await api(`/api/jobs/${id}/files/stop`, { method: 'POST', body: { path: filePath } });
          toast('已停止，点「续传」继续（已传分片保留）');
        } finally {
          delete state.stoppingFiles[key];
          loadJobs();
        }
        return;
      }
      if (btn.dataset.action === 'resume-file') {
        const filePath = btn.dataset.path;
        const key = id + '|' + filePath;
        if (state.resumingFiles[key]) return;
        state.resumingFiles[key] = true;
        renderJobs();
        try {
          await api(`/api/jobs/${id}/files/resume`, { method: 'POST', body: { path: filePath } });
          toast('已继续传输（断点续传）');
        } catch (err) {
          toast(err.message || '续传失败');
        } finally {
          delete state.resumingFiles[key];
          loadJobs();
        }
        return;
      }
      if (btn.dataset.action === 'run') {
        await api(`/api/jobs/${id}/run`, { method: 'POST', body: { mode: 'run' } });
        toast('任务已启动（恢复调度）');
        loadJobs();
      } else if (btn.dataset.action === 'resume') {
        await api(`/api/jobs/${id}/run`, { method: 'POST', body: { mode: 'resume' } });
        toast('已续传（已传分片不重传）');
        loadJobs();
      } else if (btn.dataset.action === 'fresh') {
        if (!confirm('从头开始：将删除该任务全部断点检查点，已传分片会作废，所有文件从头重新传输。确定吗？')) return;
        const res = await api(`/api/jobs/${id}/run`, { method: 'POST', body: { mode: 'fresh' } });
        toast(`已从头开始（清除 ${res && res.cleared ? res.cleared : 0} 个断点）`);
        loadJobs();
      } else if (btn.dataset.action === 'stop') {
        await api(`/api/jobs/${id}/stop`, { method: 'POST' });
        toast('已发送停止信号');
        loadJobs();
      } else if (btn.dataset.action === 'edit') {
        openJobModal(job);
      } else if (btn.dataset.action === 'delete') {
        if (!confirm(`确定删除任务「${job.name}」？运行记录会一并删除。`)) return;
        await api(`/api/jobs/${id}`, { method: 'DELETE' });
        toast('任务已删除');
        loadJobs();
      } else if (btn.dataset.action === 'forget') {
        if (!confirm('清空已完成记录？下次运行会重新扫描目标目录已有的 .cas 并跳过。')) return;
        await api(`/api/jobs/${id}/forget`, { method: 'POST' });
        toast('记录已清空');
      }
    } catch (err) {
      toast(err.message, true);
    }
  });

  function openJobModal(job) {
    $('#jobModalTitle').textContent = job ? '编辑任务' : '新建任务';
    $('#jobId').value = job ? job.id : '';
    $('#jobName').value = job ? job.name : '';
    $('#jobSource').value = job ? job.sourcePath : '';
    $('#jobTarget').value = job ? job.targetPath : '';
    $('#jobExts').value = job ? job.exts : state.defaultExts;
    $('#jobIncludeRules').value = job ? (job.includeRules || '') : '';
    $('#jobThreads').value = job ? job.threads : 8;
    $('#jobFileParallel').value = job && job.fileParallel ? job.fileParallel : 4;
    $('#jobMode').value = job && job.triggerMode ? job.triggerMode : (job ? 'cron' : 'interval');
    $('#jobInterval').value = job && typeof job.intervalMinutes === 'number' ? job.intervalMinutes : 60;
    $('#jobCron').value = job ? job.cron : '0 */6 * * *';
    toggleJobMode();
    $('#jobEnabled').checked = job ? job.enabled : true;
    $('#jobDeleteSource').checked = job ? job.deleteSource : true;
    $('#jobCleanupDirs').checked = job ? job.cleanupDirs !== false : true;
    $('#jobSkipExisting').checked = job ? job.skipExistingCas : true;
    $('#jobFormError').textContent = '';
    syncCronPreset();
    showModal('jobModal');
  }

  on('#addJobBtn', 'click', () => openJobModal(null));

  function toggleJobMode() {
    const intervalMode = $('#jobMode').value === 'interval';
    $('#jobIntervalField').classList.toggle('hidden', !intervalMode);
    $('#jobCronField').classList.toggle('hidden', intervalMode);
  }
  on('#jobMode', 'change', toggleJobMode);

  function syncCronPreset() {
    const val = $('#jobCron').value.trim();
    const opt = $$('#cronPreset option').find(o => o.value === val);
    $('#cronPreset').value = opt ? val : '';
  }
  on('#jobCron', 'input', syncCronPreset);
  on('#cronPreset', 'change', e => {
    if (e.target.value) $('#jobCron').value = e.target.value;
  });

  on('#jobForm', 'submit', async e => {
    e.preventDefault();
    const id = $('#jobId').value;
    const mode = $('#jobMode').value;
    const payload = {
      name: $('#jobName').value,
      sourcePath: $('#jobSource').value,
      targetPath: $('#jobTarget').value,
      exts: $('#jobExts').value,
      includeRules: $('#jobIncludeRules').value,
      threads: Number($('#jobThreads').value) || 8,
      fileParallel: Math.max(1, Math.floor(Number($('#jobFileParallel').value)) || 4),
      triggerMode: mode,
      cron: mode === 'cron' ? $('#jobCron').value : '',
      intervalMinutes: Math.max(0, Number($('#jobInterval').value) || 0),
      enabled: $('#jobEnabled').checked,
      deleteSource: $('#jobDeleteSource').checked,
      cleanupDirs: $('#jobCleanupDirs').checked,
      skipExistingCas: $('#jobSkipExisting').checked,
    };
    try {
      if (id) await api(`/api/jobs/${id}`, { method: 'PUT', body: payload });
      else await api('/api/jobs', { method: 'POST', body: payload });
      hideModal('jobModal');
      toast('已保存');
      loadJobs();
    } catch (err) {
      $('#jobFormError').textContent = err.message;
    }
  });

  // ---------- runs ----------
  function syncRunFilter() {
    const sel = $('#runFilter');
    const cur = sel.value;
    sel.innerHTML = '<option value="0">全部任务</option>' +
      state.jobs.map(j => `<option value="${j.id}">${esc(j.name)}</option>`).join('');
    sel.value = state.jobs.some(j => String(j.id) === cur) ? cur : '0';
  }

  on('#runFilter', 'change', loadRuns);

  async function loadRuns() {
    const jobId = Number($('#runFilter').value) || 0;
    try {
      state.runs = (await api(`/api/runs?jobId=${jobId}&limit=100`)) || [];
      $('#runsList').innerHTML = runTable(state.runs);
    } catch (err) {
      toast(err.message, true);
    }
  }

  on('#runsList', 'click', e => {
    const tr = e.target.closest('[data-run]');
    if (tr) openRun(Number(tr.dataset.run));
  });

  async function openRun(id) {
    state.runId = id;
    state.logSince = 0;
    $('#runItems').innerHTML = '<div class="empty-state">加载中…</div>';
    $('#runLogs').innerHTML = '';
    $('#runModalTitle').textContent = `运行详情 #${id}`;
    showModal('runModal');
    await refreshRun();
    clearInterval(state.runTimer);
    state.runTimer = setInterval(refreshRun, 2000);
  }

  async function refreshRun() {
    const id = state.runId;
    if (!id) return;
    try {
      const data = await api(`/api/runs/${id}`);
      const run = data.run;
      const live = data.live;
      state.runId = id;
      const dur = run.finishedAt ? (run.finishedAt - run.startedAt)
        : (live ? Math.floor(Date.now() / 1000) - run.startedAt : 0);
      $('#runModalTitle').textContent = `${run.jobName || '运行'} #${id}`;
      $('#runSummary').innerHTML = `
        <div><b>${badge(live ? 'running' : run.status)}</b><span>状态</span></div>
        <div><b>${fmtDuration(dur)}</b><span>耗时</span></div>
        <div><b>${run.total}</b><span>文件总数</span></div>
        <div><b>${run.ok}</b><span>成功</span></div>
        <div><b>${run.skipped}</b><span>跳过</span></div>
        <div><b>${run.failed}</b><span>失败</span></div>
        <div><b>${fmtBytes(run.bytes)}</b><span>流量</span></div>
        ${live ? `<div style="flex:1;min-width:180px"><b>${live.progress}%</b><span>${esc(live.current || '')}</span>
          <div class="live-row">
            <div class="progress"><i style="width:${live.progress}%"></i></div>
            ${speedBadge(live)}
          </div>
          ${renderFiles(live.files)}</div>` : ''}
        ${run.error ? `<div style="flex-basis:100%"><b class="error-text">${esc(run.error)}</b></div>` : ''}`;

      const items = (await api(`/api/runs/${id}/items`)) || [];
      renderRunItems(items);
      const logs = await api(`/api/logs?runId=${id}&since=${state.logSince}`);
      state.logSince = logs.last;
      appendLogs(logs.entries);
      if (!live) {
        clearInterval(state.runTimer);
        state.runTimer = null;
      }
    } catch (err) {
      clearInterval(state.runTimer);
      state.runTimer = null;
    }
  }

  function renderRunItems(items) {
    if (!items.length) {
      $('#runItems').innerHTML = '<div class="empty-state">暂无文件记录</div>';
      return;
    }
    $('#runItems').innerHTML = `<table>
      <thead><tr><th>文件</th><th>状态</th><th>大小</th><th>进度</th><th>传输</th><th>说明</th></tr></thead>
      <tbody>${items.map(it => `<tr>
        <td class="mono">${esc(it.name)}<div class="muted small">${esc(it.sourcePath)}</div></td>
        <td>${badge(it.status)}</td>
        <td class="num">${fmtBytes(it.size)}</td>
        <td class="num">${it.progress || 0}%</td>
        <td>${transferCell(it)}</td>
        <td class="muted small">${esc(it.error || '')}</td>
      </tr>`).join('')}</tbody></table>`;
  }

  function appendLogs(entries) {
    if (!entries || !entries.length) return;
    const el = $('#runLogs');
    const stick = el.scrollTop + el.clientHeight >= el.scrollHeight - 30;
    const html = entries.map(e => {
      const lv = (e.level || 'INFO').toLowerCase();
      const cls = lv === 'error' ? 'error' : lv === 'warn' ? 'warn' : '';
      const t = new Date(e.time * 1000);
      const p = x => String(x).padStart(2, '0');
      return `<span class="${cls}">[${p(t.getHours())}:${p(t.getMinutes())}:${p(t.getSeconds())}] ${esc(e.message)}</span>`;
    }).join('\n');
    el.innerHTML += (el.innerHTML ? '\n' : '') + html;
    if (stick) el.scrollTop = el.scrollHeight;
  }

  // ---------- settings ----------
  async function loadSettings() {
    try {
      const s = await api('/api/settings');
      state.settings = s;
      state.defaultExts = s.defaultExts || state.defaultExts;
      $('#quarkCookie').value = s.quarkCookie || '';
      $('#tianyiUsername').value = s.tianyiUsername || '';
      $('#tianyiPassword').value = s.tianyiPassword || '';
      $('#streamWindow').value = s.streamWindow || '';
      $('#memBudgetMB').value = s.memBudgetMB || '';
      $('#minFreeMemMB').value = s.minFreeMemMB || '';
      $('#maxConn').value = s.maxConn || '';
      $('#downLimitKbps').value = s.downLimitKbps || '';
      $('#upLimitKbps').value = s.upLimitKbps || '';
      $('#failCooldownMinutes').value = s.failCooldownMinutes || '';
      $('#readConcurrency').value = s.readConcurrency || '';
      $('#metaGating').checked = s.metaGating !== false;
      $('#doubanCookie').value = s.doubanCookie || '';
      $('#tmdbApiKey').value = s.tmdbApiKey || '';
      fillProxyForm(s.metaProxy || '');
      $('#washEnabled').checked = !!s.washEnabled;
      $('#washBytes').value = s.washBytes || 4096;
      $('#quarkBadge').textContent = s.quarkCookie ? '已配置' : '未配置';
      $('#quarkBadge').className = 'badge ' + (s.quarkCookie ? 'success' : '');
      $('#tianyiBadge').textContent = s.tianyiLoggedIn ? '已登录' : '未登录';
      $('#tianyiBadge').className = 'badge ' + (s.tianyiLoggedIn ? 'success' : '');
      $('#tianyiAccountLine').textContent = s.tianyiAccount
        ? `当前账号：${s.tianyiAccount}`
        : '登录后可查看个人云空间用量。';
    } catch (err) {
      toast(err.message, true);
    }
  }

  on('#saveQuarkBtn', 'click', async () => {
    try {
      await api('/api/settings', { method: 'PUT', body: { quarkCookie: $('#quarkCookie').value } });
      toast('夸克 Cookie 已保存');
      loadSettings();
    } catch (err) { toast(err.message, true); }
  });

  on('#testQuarkBtn', 'click', async () => {
    const btn = $('#testQuarkBtn');
    btn.disabled = true;
    btn.textContent = '测试中…';
    try {
      await api('/api/settings', { method: 'PUT', body: { quarkCookie: $('#quarkCookie').value } });
      const r = await api('/api/quark/test', { method: 'POST' });
      toast(`夸克连接成功，根目录 ${r.entries} 项${r.total ? '，容量 ' + fmtBytes(r.used) + ' / ' + fmtBytes(r.total) : ''}`);
      loadSettings();
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = '测试连接';
    }
  });

  async function doTianyiLogin() {
    const btn = $('#loginTianyiBtn');
    btn.disabled = true;
    $('#tianyiBadge').dataset.busy = '1';
    $('#tianyiBadge').textContent = '登录中…';
    $('#tianyiBadge').className = 'badge running';
    try {
      const res = await fetch('/api/tianyi/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          username: $('#tianyiUsername').value,
          password: $('#tianyiPassword').value,
          captcha: $('#tianyiCaptcha').value,
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        $('#tianyiCaptcha').value = '';
        const msg = data.error || '登录失败';
        if (data.captcha || /验证码|captcha/i.test(msg)) {
          showCaptcha(data.captcha || '', data.captcha
            ? '请输入图片验证码后再次点击「密码登录」'
            : msg + '（再次点击「密码登录」以获取新的验证码图片）');
          throw new Error(msg);
        }
        throw new Error(msg);
      }
      $('#captchaWrap').classList.add('hidden');
      $('#tianyiCaptcha').value = '';
      toast('天翼登录成功：' + (data.account || ''));
      loadSettings();
      refreshOverview(true);
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
      delete $('#tianyiBadge').dataset.busy;
    }
  }

  function showCaptcha(image, hint) {
    const img = $('#captchaImg');
    if (image) {
      img.src = image;
      img.classList.remove('hidden');
    } else {
      img.removeAttribute('src');
      img.classList.add('hidden');
    }
    $('#captchaHint').textContent = hint || '请输入图片验证码';
    const wrap = $('#captchaWrap');
    wrap.classList.remove('hidden');
    wrap.scrollIntoView({ behavior: 'smooth', block: 'center' });
    setTimeout(() => $('#tianyiCaptcha').focus(), 250);
  }

  on('#tianyiCaptcha', 'keydown', e => {
    if (e.key === 'Enter') {
      e.preventDefault();
      $('#loginTianyiBtn').click();
    }
  });

  on('#loginTianyiBtn', 'click', doTianyiLogin);

  let qrPolling = false;

  async function startTianyiQR() {
    try {
      $('#qrStatus').textContent = '正在获取二维码…';
      $('#qrStatus').className = 'qr-status';
      showModal('qrModal');
      const data = await api('/api/tianyi/qr/start', { method: 'POST' });
      $('#qrImg').src = data.image;
      $('#qrStatus').textContent = '请使用天翼云盘 App 扫码';
      startQRPolling();
    } catch (err) {
      $('#qrStatus').textContent = err.message;
      $('#qrStatus').className = 'qr-status error';
      stopQRPolling();
    }
  }

  function startQRPolling() {
    stopQRPolling();
    qrPolling = true;
    state.qrTimer = setInterval(pollTianyiQR, 2000);
  }

  function stopQRPolling() {
    qrPolling = false;
    if (state.qrTimer) clearInterval(state.qrTimer);
    state.qrTimer = null;
  }

  async function pollTianyiQR() {
    if (!qrPolling) return;
    try {
      const data = await api('/api/tianyi/qr/poll', { method: 'POST' });
      const status = data.status || '';
      if (status === 'success') {
        stopQRPolling();
        $('#qrStatus').textContent = '登录成功' + (data.account ? '：' + data.account : '');
        $('#qrStatus').className = 'qr-status done';
        toast('天翼扫码登录成功');
        setTimeout(() => hideModal('qrModal'), 900);
        loadSettings();
        refreshOverview(true);
      } else if (status === 'expired' || status === 'error') {
        stopQRPolling();
        $('#qrStatus').textContent = data.message || '二维码已失效，请刷新';
        $('#qrStatus').className = 'qr-status error';
      } else {
        $('#qrStatus').textContent = data.message || '等待扫码…';
        $('#qrStatus').className = 'qr-status';
      }
    } catch (err) {
      stopQRPolling();
      $('#qrStatus').textContent = err.message || '二维码已失效，请刷新';
      $('#qrStatus').className = 'qr-status error';
    }
  }

  on('#qrLoginBtn', 'click', startTianyiQR);
  on('#qrRefreshBtn', 'click', startTianyiQR);

  on('#saveTianyiBtn', 'click', async () => {
    try {
      await api('/api/settings', {
        method: 'PUT',
        body: {
          tianyiUsername: $('#tianyiUsername').value,
          tianyiPassword: $('#tianyiPassword').value,
        },
      });
      toast('天翼账号已保存，若修改了账号或密码需要重新登录');
      loadSettings();
    } catch (err) { toast(err.message, true); }
  });

  // ---------- metadata & TMDB proxy settings ----------
  function fillProxyForm(raw) {
    const blank = { proto: '', host: '', port: '', user: '', pass: '' };
    const p = raw ? parseProxy(raw) : blank;
    $('#metaProxyProto').value = p.proto || '';
    $('#metaProxyHost').value = p.host || '';
    $('#metaProxyPort').value = p.port || '';
    $('#metaProxyUser').value = p.user || '';
    $('#metaProxyPass').value = p.pass || '';
  }

  function parseProxy(raw) {
    try {
      const u = new URL(raw);
      let user = '';
      let pass = '';
      if (u.username) {
        user = decodeURIComponent(u.username);
        pass = u.password ? decodeURIComponent(u.password) : '';
      }
      const proto = u.protocol.replace(':', '').toUpperCase();
      return { proto, host: u.hostname, port: u.port, user, pass };
    } catch (_) {
      return { proto: '', host: '', port: '', user: '', pass: '' };
    }
  }

  function buildProxy() {
    const proto = $('#metaProxyProto').value;
    const host = $('#metaProxyHost').value.trim();
    if (!proto || !host) return '';
    const port = $('#metaProxyPort').value.trim();
    const user = $('#metaProxyUser').value;
    const pass = $('#metaProxyPass').value;
    let auth = '';
    if (user) auth = encodeURIComponent(user) + (pass ? ':' + encodeURIComponent(pass) : '') + '@';
    return `${proto.toLowerCase()}://${auth}${host}${port ? ':' + port : ''}`;
  }

  on('#saveMetaBtn', 'click', async () => {
    try {
      await api('/api/settings', {
        method: 'PUT',
        body: {
          metaGating: $('#metaGating').checked,
          doubanCookie: $('#doubanCookie').value,
          tmdbApiKey: $('#tmdbApiKey').value,
          metaProxy: buildProxy(),
        },
      });
      toast('元数据识别设置已保存');
      loadSettings();
    } catch (err) { toast(err.message, true); }
  });

  on('#saveWashBtn', 'click', async () => {
    try {
      await api('/api/settings', {
        method: 'PUT',
        body: {
          washEnabled: $('#washEnabled').checked,
          washBytes: Number($('#washBytes').value) || 4096,
        },
      });
      toast('洗码设置已保存；旧 .cas 需按提示手动重建');
      loadSettings();
    } catch (err) { toast(err.message, true); }
  });

  on('#saveGeneralBtn', 'click', async () => {
    try {
      await api('/api/settings', {
        method: 'PUT',
        body: {
          streamWindow: Number($('#streamWindow').value) || 0,
          memBudgetMB: Number($('#memBudgetMB').value) || 0,
          minFreeMemMB: Number($('#minFreeMemMB').value) || 0,
          maxConn: Number($('#maxConn').value) || 0,
          downLimitKbps: Number($('#downLimitKbps').value) || 0,
          upLimitKbps: Number($('#upLimitKbps').value) || 0,
          failCooldownMinutes: Number($('#failCooldownMinutes').value) || 0,
          readConcurrency: Number($('#readConcurrency').value) || 0,
        },
      });
      toast('设置已保存');
      loadSettings();
    } catch (err) { toast(err.message, true); }
  });

  on('#changePwdBtn', 'click', async () => {
    try {
      await api('/api/password', {
        method: 'POST',
        body: { current: $('#pwdCurrent').value, new: $('#pwdNew').value },
      });
      $('#pwdCurrent').value = '';
      $('#pwdNew').value = '';
      toast('密码已修改');
      $('#defaultPwdBanner').classList.add('hidden');
    } catch (err) { toast(err.message, true); }
  });

  // ---------- folder browser ----------
  function setDirError(inputId, msg) {
    const el = $('#' + inputId + 'Err');
    if (el) el.textContent = msg || '';
  }

  // Validate a typed directory immediately; empty dirs are valid, missing
  // dirs raise "目录不存在" right away instead of at save time.
  async function validateDirField(inputId, cloud) {
    const value = $('#' + inputId).value.trim();
    if (!value) {
      setDirError(inputId, '');
      return true;
    }
    try {
      await api(`/api/browse?cloud=${encodeURIComponent(cloud)}&path=${encodeURIComponent(value)}`);
      setDirError(inputId, '');
      return true;
    } catch (err) {
      setDirError(inputId, '目录不存在，请选择或输入已存在的目录（可为空目录）');
      return false;
    }
  }

  on('#jobSource', 'blur', () => validateDirField('jobSource', 'quark'));
  on('#jobTarget', 'blur', () => validateDirField('jobTarget', 'tianyi'));

  document.addEventListener('click', async e => {
    const btn = e.target.closest('[data-browse]');
    if (!btn) return;
    const inputId = btn.dataset.browse;
    // A typed path is checked before opening the picker.
    if ($('#' + inputId).value.trim() &&
        !(await validateDirField(inputId, btn.dataset.cloud))) {
      return;
    }
    openBrowse(btn.dataset.cloud, inputId);
  });

  function openBrowse(cloud, field) {
    state.browse = { cloud, field, stack: [], currentFid: null };
    showModal('browseModal');
    loadBrowse(null);
  }

  async function loadBrowse(fid) {
    const b = state.browse;
    if (!b) return;
    try {
      const entries = (await api(`/api/browse?cloud=${encodeURIComponent(b.cloud)}&fid=${encodeURIComponent(fid || '')}`)) || [];
      b.currentFid = fid || null;
      const dirs = entries.filter(x => x.isDir);
      renderBrowseCrumb();
      const list = $('#browseList');
      $('#browsePick').textContent = dirs.length ? '选择当前目录' : '选择当前空目录';
      if (!dirs.length) {
        list.innerHTML = '<div class="browse-empty">此目录为空（可直接选择）</div>';
      } else {
        list.innerHTML = dirs.map(d => `
          <div class="browse-item" data-dir="${esc(d.id)}" data-name="${esc(d.name)}">
            <span class="ic">📁</span><span>${esc(d.name)}</span>
          </div>`).join('');
      }
    } catch (err) {
      $('#browseList').innerHTML = '<div class="browse-empty">目录不存在</div>';
      $('#browsePick').disabled = true;
      return;
    }
    $('#browsePick').disabled = false;
  }

  function renderBrowseCrumb() {
    const b = state.browse;
    const parts = [`<button data-crumb="-1">根目录</button>`];
    b.stack.forEach((s, i) => {
      parts.push('<span>/</span>');
      parts.push(`<button data-crumb="${i}">${esc(s.name)}</button>`);
    });
    $('#browseCrumb').innerHTML = parts.join(' ');
  }

  on('#browseList', 'click', e => {
    const item = e.target.closest('[data-dir]');
    if (!item) return;
    const b = state.browse;
    b.stack.push({ fid: item.dataset.dir, name: item.dataset.name });
    loadBrowse(item.dataset.dir);
  });

  on('#browseCrumb', 'click', e => {
    const btn = e.target.closest('[data-crumb]');
    if (!btn) return;
    const b = state.browse;
    const idx = Number(btn.dataset.crumb);
    if (idx === -1) {
      b.stack = [];
      loadBrowse(null);
      return;
    }
    b.stack = b.stack.slice(0, idx + 1);
    loadBrowse(b.stack[idx].fid);
  });

  on('#browsePick', 'click', () => {
    const b = state.browse;
    if (!b) return;
    const value = '/' + b.stack.map(s => s.name).join('/');
    $('#' + b.field).value = value.replace(/\/+/g, '/');
    hideModal('browseModal');
  });

  // ---------- modal plumbing ----------
  function showModal(id) { $('#' + id).classList.remove('hidden'); }
  function hideModal(id) {
    $('#' + id).classList.add('hidden');
    if (id === 'runModal') {
      clearInterval(state.runTimer);
      state.runTimer = null;
      state.runId = null;
    }
    if (id === 'qrModal') {
      stopQRPolling();
    }
  }
  document.addEventListener('click', e => {
    const closer = e.target.closest('[data-close]');
    if (closer) hideModal(closer.dataset.close);
    if (e.target.classList.contains('modal')) e.target.classList.add('hidden');
  });
  document.addEventListener('keydown', e => {
    if (e.key === 'Escape') $$('.modal').forEach(m => hideModal(m.id));
  });

  // ---------- boot ----------
  (async () => {
    try {
      await api('/api/me');
      showApp();
    } catch (_) {
      showLogin();
    }
  })();
})();
