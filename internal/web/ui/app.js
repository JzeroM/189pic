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
    defaultExts: 'mp4,mkv,avi,ts,m2ts,rmvb,rm,wmv,mov,flv,webm,mpg,mpeg,vob,3gp,m4v,f4v,asf,iso',
    accounts: [],
    tianyiAccount: null,
    davDir: null,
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
    loadRunFilterJobs();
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
    if (view === 'runs') loadRuns();
    if (view === 'accounts') loadAccounts();
    if (view === 'settings') loadSettings();
    if (view === 'backup') loadBackupState();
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
      else if (state.view === 'runs') loadRuns();
    }, 4000);
  }
  function stopOverviewTimers() {
    if (state.overviewTimer) clearInterval(state.overviewTimer);
    state.overviewTimer = null;
  }

  // ---------- jobs (run filter) ----------
  async function loadRunFilterJobs() {
    try {
      state.jobs = (await api('/api/jobs')) || [];
      syncRunFilter();
    } catch (_) {}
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
      $('#integrationToken').value = s.integrationToken || '';
    } catch (err) {
      toast(err.message, true);
    }
  }

  on('#generateIntegrationTokenBtn', 'click', async () => {
    if (!(await uiConfirm({ title: '重置集成 Token', message: '生成新 Token 后，旧 Token 立即失效。', sub: '正在连接本模块的工作台节点需要更新 Token。', confirmText: '生成新 Token' }))) return;
    try {
      const res = await api('/api/integration/token', { method: 'POST' });
      $('#integrationToken').value = res.integrationToken || '';
      toast('集成 Token 已生成');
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

  // ---------- accounts (node-local Quark / Tianyi) ----------
  async function loadAccounts() {
    try {
      state.accounts = (await api('/api/accounts')) || [];
      renderAccounts();
    } catch (err) {
      state.accounts = [];
      renderAccounts();
      toast(err.message, true);
    }
  }
  function renderAccounts() {
    const qbox = $('#quarkAccounts'), tbox = $('#tianyiAccounts');
    if (!qbox || !tbox) return;
    const qa = state.accounts.filter(a => a.provider === 'quark');
    const ta = state.accounts.filter(a => a.provider === 'tianyi');
    qbox.innerHTML = qa.length ? qa.map(a => accountCardHtml(a)).join('') : '<div class="empty-card">还没有夸克账号。点击「添加夸克账号」配置源目录访问凭证。</div>';
    tbox.innerHTML = ta.length ? ta.map(a => accountCardHtml(a)).join('') : '<div class="empty-card">还没有天翼账号。点击「添加天翼账号」，保存后完成登录即可用于传输任务。</div>';
  }
  function accountCardHtml(a) {
    const provider = a.provider === 'tianyi' ? 'tianyi' : 'quark';
    const icon = provider === 'tianyi' ? '☁' : '🟦';
    let statusText = a.status || '';
    let badgeCls = 'logged_out';
    if (provider === 'quark') {
      if (a.status === 'ok') { statusText = '正常'; badgeCls = 'ok'; }
      else if (a.status === 'error') { statusText = 'Cookie 失效'; badgeCls = 'error'; }
      else statusText = a.hasCookie ? '未验证' : '未配置';
    } else {
      if (a.loggedIn) { statusText = '已登录'; badgeCls = 'logged_in'; }
      else if (a.status === 'need_captcha') { statusText = '需要验证码'; badgeCls = 'need_captcha'; }
      else if (a.status === 'error') { statusText = '会话失效'; badgeCls = 'error'; }
      else statusText = '未登录';
    }
    const act = (action) => `data-acct-act="${action}" data-id="${a.id}"`;
    let actions = `<button class="btn small ghost" ${act('test')}>${provider === 'quark' ? '测试连接' : '刷新会话'}</button>`;
    if (!a.isDefault) actions += `<button class="btn small ghost" ${act('default')}>设为默认</button>`;
    if (provider === 'tianyi') {
      actions += `<button class="btn small primary" ${act('qr')}>${a.loggedIn ? '重新扫码' : '扫码登录'}</button>`;
    }
    actions += `<button class="btn small ghost" ${act('edit')}>编辑</button><button class="btn small danger" ${act('delete')}>删除</button>`;
    const meta = [];
    if (a.remark) meta.push(`备注：${esc(a.remark)}`);
    if (provider === 'tianyi') {
      meta.push(`账号：${esc(a.username || '—')}`);
      meta.push(`最近登录/保活：${a.lastCheckAt ? fmtTime(a.lastCheckAt) : '—'}`);
    } else {
      meta.push(`最近验证：${a.lastCheckAt ? fmtTime(a.lastCheckAt) : '—'}`);
    }
    if (a.lastError) meta.push(`<span style="color:var(--danger)">最近错误：${esc(a.lastError)}</span>`);
    meta.push(`关联任务：${a.usageCount || 0} 个`);
    return `<div class="acct-card ${provider}${a.isDefault ? ' default-account' : ''}" data-acct-id="${a.id}">
      <div class="acct-card-head"><b title="${esc(a.name)}">${icon} ${esc(a.name)}</b><span class="acct-badges">${a.isDefault ? '<span class="badge default-account">默认</span>' : ''}<span class="badge ${badgeCls}">${esc(statusText)}</span></span></div>
      ${a.remark ? `<div class="acct-remark">${esc(a.remark)}</div>` : ''}
      <div class="acct-meta">${meta.join('<br>')}</div>
      <div class="acct-actions">${actions}</div>
    </div>`;
  }
  function openAccountModal(provider, account) {
    const p = provider === 'tianyi' || (account && account.provider === 'tianyi') ? 'tianyi' : 'quark';
    $('#accountModalTitle').textContent = account
      ? (p === 'tianyi' ? '编辑天翼账号' : '编辑夸克账号')
      : (p === 'tianyi' ? '添加天翼账号' : '添加夸克账号');
    $('#accountId').value = account ? account.id : '';
    $('#accountProvider').value = p;
    $('#accountName').value = account ? account.name : '';
    $('#accountRemark').value = account ? (account.remark || '') : '';
    $('#accountCookie').value = '';
    $('#accountCookieField').classList.toggle('hidden', p === 'tianyi');
    $('#accountTianyiHint').classList.toggle('hidden', p !== 'tianyi');
    $('#accountFormError').textContent = '';
    showModal('accountModal');
  }
  on('#addQuarkAccountBtn', 'click', () => openAccountModal('quark', null));
  on('#addTianyiAccountBtn', 'click', () => openAccountModal('tianyi', null));
  on('#accountForm', 'submit', async e => {
    e.preventDefault();
    const id = $('#accountId').value, provider = $('#accountProvider').value || 'quark';
    const payload = { provider, name: $('#accountName').value.trim(), remark: $('#accountRemark').value.trim() };
    if (provider === 'quark') payload.cookie = $('#accountCookie').value.trim();
    try {
      let savedId = Number(id) || 0;
      if (id) await api(`/api/accounts/${id}`, { method: 'PUT', body: payload });
      else { const res = await api('/api/accounts', { method: 'POST', body: payload }); savedId = Number(res && res.id) || 0; }
      hideModal('accountModal');
      toast(provider === 'tianyi' ? '天翼账号已保存，请扫码登录' : '账号已保存');
      await loadAccounts();
      if (provider === 'tianyi' && savedId) {
        const acct = state.accounts.find(x => Number(x.id) === savedId);
        if (acct) openTianyiLogin(acct);
      }
    } catch (err) { $('#accountFormError').textContent = err.message; }
  });
  document.addEventListener('click', async e => {
    const btn = e.target.closest('[data-acct-act]'); if (!btn || e.defaultPrevented) return;
    const id = Number(btn.dataset.id), act = btn.dataset.acctAct;
    const a = state.accounts.find(x => Number(x.id) === id);
    try {
      if (act === 'edit') openAccountModal(a && a.provider, a);
      else if (act === 'default') {
        await api(`/api/accounts/${id}/default`, { method: 'POST', body: {} });
        const label = a && a.provider === 'tianyi' ? '默认天翼账号' : '默认夸克账号';
        toast(`已将「${a ? a.name : id}」设为${label}`);
        await loadAccounts();
      } else if (act === 'delete') {
        if (!(await uiConfirm({ title: '删除账号', message: `确定删除账号「${a ? a.name : id}」？`, sub: '被传输任务引用时无法删除。', confirmText: '删除账号', danger: true }))) return;
        await api(`/api/accounts/${id}`, { method: 'DELETE' }); toast('账号已删除'); await loadAccounts();
      } else if (act === 'test') {
        toast('正在测试连接…');
        await api(`/api/accounts/${id}/test`, { method: 'POST', body: {} }); toast('账号连接正常'); await loadAccounts();
      } else if (act === 'qr') openTianyiLogin(a);
    } catch (err) { toast(err.message, true); await loadAccounts(); }
  });
  function openTianyiLogin(a) {
    if (!a) return;
    state.tianyiAccount = { id: a.id, name: a.name };
    $('#tianyiLoginTitle').textContent = '天翼账号扫码登录 · ' + (a.name || '');
    $('#tianyiLoginAccountId').value = a.id;
    $('#tianyiLoginError').textContent = '';
    stopTianyiTimer();
    showModal('tianyiLoginModal');
    startTianyiQR();
  }
  function stopTianyiTimer() { if (state.qrTimer) clearInterval(state.qrTimer); state.qrTimer = null; }
  async function rawJSON(url, opts = {}) {
    const options = { headers: {}, ...opts };
    if (options.body && typeof options.body !== 'string') { options.body = JSON.stringify(options.body); options.headers['Content-Type'] = 'application/json'; }
    const res = await fetch(url, options);
    let data = null; try { data = await res.json(); } catch (_) {}
    return { ok: res.ok, status: res.status, data };
  }
  async function startTianyiQR() {
    const a = state.tianyiAccount; if (!a) return;
    stopTianyiTimer();
    $('#tianyiLoginError').textContent = '';
    $('#tianyiQRImg').removeAttribute('src');
    const stEl = $('#tianyiQRStatus');
    stEl.textContent = '正在获取二维码…';
    stEl.classList.remove('error', 'done');
    try {
      const r = await rawJSON(`/api/accounts/${a.id}/tianyi/qr/start`, { method: 'POST', body: {} });
      if (!r.ok) throw new Error((r.data && r.data.error) || `获取二维码失败 (${r.status})`);
      $('#tianyiQRImg').src = r.data.image;
      stEl.textContent = '请使用天翼云盘 App 扫码登录';
      state.qrTimer = setInterval(async () => {
        try {
          const p = await rawJSON(`/api/accounts/${a.id}/tianyi/qr/poll`, { method: 'POST', body: {} });
          const st = p.data || {};
          stEl.textContent = st.message || (st.status === 'success' ? '登录成功' : (st.status === 'expired' ? '二维码已过期，请刷新' : '等待扫码…'));
          if (st.status === 'success') {
            stopTianyiTimer(); stEl.classList.add('done'); toast('天翼账号登录成功'); hideModal('tianyiLoginModal'); await loadAccounts();
          } else if (st.status === 'expired' || !p.ok) stopTianyiTimer();
        } catch (_) {}
      }, 2000);
    } catch (err) { stEl.textContent = err.message; stEl.classList.add('error'); }
  }
  on('#tianyiQRRefreshBtn', 'click', startTianyiQR);
  on('#tianyiLoginCloseBtn', 'click', stopTianyiTimer);

  // ---------- modal plumbing ----------
  const modalStack = [];
  function syncModalStack() {
    modalStack.forEach((id, i) => {
      const el = $('#' + id);
      if (el) el.style.zIndex = String(50 + i * 10);
    });
  }
  function showModal(id) {
    const el = $('#' + id); if (!el) return;
    el.classList.remove('hidden');
    const idx = modalStack.indexOf(id);
    if (idx >= 0) modalStack.splice(idx, 1);
    modalStack.push(id);
    syncModalStack();
  }
  function hideModal(id) {
    const el = $('#' + id); if (el) el.classList.add('hidden');
    const idx = modalStack.indexOf(id);
    if (idx >= 0) modalStack.splice(idx, 1);
    syncModalStack();
    if (id === 'runModal') {
      clearInterval(state.runTimer);
      state.runTimer = null;
      state.runId = null;
    }
    if (id === 'tianyiLoginModal') stopTianyiTimer();
  }
  function topModal() { return modalStack.length ? modalStack[modalStack.length - 1] : ''; }
  let confirmResolver = null;
  function finishConfirm(ok) {
    hideModal('confirmModal');
    const r = confirmResolver; confirmResolver = null;
    if (r) r(!!ok);
  }
  function uiConfirm(opts = {}) {
    if (confirmResolver) finishConfirm(false);
    return new Promise(resolve => {
      confirmResolver = resolve;
      $('#confirmTitle').textContent = opts.title || '确认操作';
      $('#confirmMessage').textContent = opts.message || '确定继续？';
      const sub = $('#confirmSub');
      if (sub) { sub.textContent = opts.sub || ''; sub.classList.toggle('hidden', !opts.sub); }
      const danger = !!opts.danger;
      const icon = $('#confirmIcon');
      if (icon) { icon.textContent = danger ? '⚠' : '?'; icon.className = 'confirm-icon' + (danger ? ' danger' : ''); }
      const ok = $('#confirmOkBtn');
      ok.textContent = opts.confirmText || (danger ? '确定删除' : '确定');
      ok.className = 'btn ' + (danger ? 'primary danger' : 'primary');
      $('#confirmCancelBtn').textContent = opts.cancelText || '取消';
      showModal('confirmModal');
      setTimeout(() => { const focusEl = danger ? $('#confirmCancelBtn') : $('#confirmOkBtn'); if (focusEl) focusEl.focus(); }, 0);
    });
  }
  on('#confirmOkBtn', 'click', () => finishConfirm(true));
  on('#confirmCancelBtn', 'click', () => finishConfirm(false));
  on('#confirmCloseBtn', 'click', () => finishConfirm(false));
  on('#confirmModal', 'click', e => { if (e.target && e.target.id === 'confirmModal') finishConfirm(false); });
  document.addEventListener('click', e => {
    const closer = e.target.closest('[data-close]');
    if (closer) { hideModal(closer.dataset.close); return; }
    if (e.target.classList.contains('modal') && e.target.id !== 'confirmModal' && e.target.id === topModal()) {
      hideModal(e.target.id);
    }
  });
  document.addEventListener('keydown', e => {
    if (e.key !== 'Escape') return;
    const top = topModal();
    if (!top) return;
    if (top === 'confirmModal') { finishConfirm(false); return; }
    hideModal(top);
  });


  // ---------- backup & restore / WebDAV ----------
  function backupFormPayload() {
    return {
      enabled: $('#backupDavEnabled').checked,
      url: $('#backupDavUrl').value.trim(),
      username: $('#backupDavUser').value.trim(),
      password: $('#backupDavPass').value,
      directory: $('#backupDavDir').value.trim() || '/',
      triggerMode: $('#backupDavMode').value,
      intervalMinutes: Math.max(1, Math.floor(Number($('#backupDavInterval').value) || 1440)),
      cron: $('#backupDavCron').value.trim(),
      retention: Math.max(0, Math.floor(Number($('#backupDavRetention').value) || 0)),
    };
  }
  function syncBackupDavModeUI() {
    const cron = $('#backupDavMode').value === 'cron';
    $('#backupDavIntervalField').classList.toggle('hidden', cron);
    $('#backupDavCronField').classList.toggle('hidden', !cron);
  }
  async function loadBackupState() {
    try {
      const c = await api('/api/backup/webdav');
      $('#backupDavUrl').value = c.url || '';
      $('#backupDavUser').value = c.username || '';
      $('#backupDavPass').value = '';
      $('#backupDavPass').placeholder = c.hasPassword ? '已保存，留空保持' : 'WebDAV 密码';
      $('#backupDavDir').value = c.directory || '/';
      $('#backupDavEnabled').checked = !!c.enabled;
      $('#backupDavMode').value = c.triggerMode === 'cron' ? 'cron' : 'interval';
      $('#backupDavInterval').value = c.intervalMinutes || 1440;
      $('#backupDavCron').value = c.cron || '';
      $('#backupDavRetention').value = c.retention ?? 10;
      syncBackupDavModeUI();
      const meta = $('#backupMetaInfo');
      if (meta) meta.textContent = `当前模块：${c.module === 'bench' ? '工作台 (bench)' : '传输模块 (transfer)'} · 版本 ${c.version || 'dev'}`;
      const st = $('#backupDavStatus');
      if (st) {
        const parts = [];
        if (c.lastSyncAt) parts.push('最近同步：' + fmtTime(c.lastSyncAt));
        if (c.lastStatus) parts.push('状态：' + ({ success: '成功', failed: '失败', running: '同步中' }[c.lastStatus] || c.lastStatus));
        if (c.lastFile) parts.push('文件：' + c.lastFile);
        if (c.lastError) parts.push('错误：' + c.lastError);
        if (c.nextSyncAt) parts.push('下次计划：' + fmtTime(c.nextSyncAt));
        if (c.nextSyncError) parts.push('计划错误：' + c.nextSyncError);
        st.textContent = parts.join(' · ') || '尚未同步';
      }
    } catch (err) { toast(err.message, true); }
  }
  on('#backupExportBtn', 'click', async () => {
    try {
      const res = await fetch('/api/backup/export');
      if (res.status === 401) { showLogin(); return; }
      if (!res.ok) { let msg = '导出失败'; try { const j = await res.json(); msg = j.error || msg; } catch (_) {} throw new Error(msg); }
      const blob = await res.blob();
      const cd = res.headers.get('Content-Disposition') || '';
      const m = /filename="([^"]+)"/.exec(cd);
      const a = document.createElement('a');
      a.href = URL.createObjectURL(blob);
      a.download = m ? m[1] : '189pic-backup.zip';
      document.body.appendChild(a); a.click(); a.remove();
      setTimeout(() => URL.revokeObjectURL(a.href), 1500);
      toast('备份已导出');
    } catch (err) { toast(err.message, true); }
  });
  on('#backupImportBtn', 'click', async () => {
    const file = $('#backupImportFile').files[0];
    const hint = $('#backupImportHint');
    if (!file) { toast('请选择备份文件', true); return; }
    const ok = await uiConfirm({
      title: '导入并还原备份',
      message: `确定导入「${file.name}」？`,
      sub: '将覆盖当前全部配置、账号、任务和记录，正在运行的任务会中断；导入成功后服务自动重启，需使用备份中的管理密码重新登录。',
      confirmText: '导入并还原', danger: true,
    });
    if (!ok) return;
    try {
      hint.textContent = '正在上传并校验备份…';
      const res = await fetch('/api/backup/import', { method: 'POST', headers: { 'Content-Type': 'application/zip' }, body: file });
      let data = null; try { data = await res.json(); } catch (_) {}
      if (res.status === 401) { showLogin(); return; }
      if (!res.ok) throw new Error((data && data.error) || `导入失败 (${res.status})`);
      hint.textContent = '导入成功，服务正在重启，请稍后使用备份中的管理密码重新登录…';
      toast('导入成功，服务正在重启…');
      setTimeout(() => location.reload(), 2800);
    } catch (err) { hint.textContent = ''; toast(err.message, true); }
  });
  on('#backupDavMode', 'change', syncBackupDavModeUI);
  on('#saveBackupDavBtn', 'click', async () => {
    try {
      await api('/api/backup/webdav', { method: 'PUT', body: backupFormPayload() });
      toast('WebDAV 同步配置已保存');
      await loadBackupState();
    } catch (err) { toast(err.message, true); }
  });
  on('#testBackupDavBtn', 'click', async () => {
    try {
      await api('/api/backup/webdav/test', { method: 'POST', body: backupFormPayload() });
      toast('WebDAV 连接成功，目标目录可用');
    } catch (err) { toast(err.message, true); }
  });
  on('#syncBackupDavBtn', 'click', async () => {
    const btn = $('#syncBackupDavBtn');
    btn.disabled = true; btn.textContent = '同步中…';
    try {
      const r = await api('/api/backup/webdav/sync', { method: 'POST' });
      toast('备份已同步：' + ((r.result && r.result.file) || ''));
      await loadBackupState();
    } catch (err) { toast(err.message, true); await loadBackupState(); }
    finally { btn.disabled = false; btn.textContent = '立即同步'; }
  });
  on('#backupDavBrowseBtn', 'click', () => {
    const p = backupFormPayload();
    if (!p.url) { toast('请先填写 WebDAV 地址', true); return; }
    state.davDir = { url: p.url, username: p.username, password: p.password, path: p.directory || '/', parent: '/', dirs: [] };
    showModal('davDirModal');
    loadDavDir(state.davDir.path);
  });
  async function loadDavDir(dir) {
    const d = state.davDir; if (!d) return;
    d.path = dir || '/';
    $('#davDirError').textContent = '';
    $('#davDirList').innerHTML = '<div class="empty-state muted small" style="padding:16px">读取中…</div>';
    try {
      const r = await api('/api/backup/webdav/list', { method: 'POST', body: { url: d.url, username: d.username, password: d.password, directory: d.path } });
      d.path = r.path || d.path;
      d.parent = r.parent || '/';
      d.dirs = r.dirs || [];
      renderDavDir();
    } catch (err) {
      $('#davDirList').innerHTML = '';
      $('#davDirError').textContent = err.message;
    }
  }
  function renderDavDir() {
    const d = state.davDir; if (!d) return;
    const parts = [''];
    d.path.split('/').filter(Boolean).forEach(seg => parts.push(seg));
    $('#davDirCrumb').innerHTML = parts.map((seg, i) => {
      const p = '/' + parts.slice(1, i + 1).join('/');
      return `<button type="button" data-dav-crumb="${esc(p || '/')}">${esc(seg || '根目录')}</button>`;
    }).join('<span>/</span>');
    $('#davDirList').innerHTML = d.dirs.length
      ? d.dirs.map(x => `<div class="dir-row"><span>📁</span><span class="dname" data-dav-enter="${esc(x.path)}">${esc(x.name)}</span></div>`).join('')
      : '<div class="empty-state muted small" style="padding:16px">此目录下没有子目录</div>';
  }
  on('#davDirCrumb', 'click', e => { const b = e.target.closest('[data-dav-crumb]'); if (b) loadDavDir(b.dataset.davCrumb); });
  on('#davDirList', 'click', e => { const el = e.target.closest('[data-dav-enter]'); if (el) loadDavDir(el.dataset.davEnter); });
  on('#davMkdirBtn', 'click', async () => {
    const d = state.davDir; if (!d) return;
    const name = $('#davNewDirName').value.trim();
    if (!name) { toast('请输入目录名称', true); return; }
    try {
      const r = await api('/api/backup/webdav/mkdir', { method: 'POST', body: { url: d.url, username: d.username, password: d.password, directory: d.path, name } });
      $('#davNewDirName').value = '';
      toast('目录已创建');
      await loadDavDir(r.path || d.path);
    } catch (err) { $('#davDirError').textContent = err.message; toast(err.message, true); }
  });
  on('#davDirPick', 'click', () => {
    const d = state.davDir; if (!d) return;
    $('#backupDavDir').value = d.path || '/';
    hideModal('davDirModal');
    toast('已选择目录：' + $('#backupDavDir').value);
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
