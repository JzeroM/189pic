/* 189pic 工作台 admin UI */
(() => {
  'use strict';
  const state = {
    view: 'jobs', shares: [], templates: [], snapshots: [], archive: false,
    shareView: localStorage.getItem('q2s-share-view') || 'card',
    sharesLoaded: false, shareLoading: false, shareReqSeq: 0, shareStatusSeq: 0,
    defaultExts: 'mp4,mkv,avi,ts,m2ts,rmvb,rm,wmv,mov,flv,webm,mpg,mpeg,vob,3gp,m4v,f4v,asf,iso',
    picker: null, tmdb: null, dir: null,
    snapshot: null, templatePreviewTimer: null, nameSuggested: '', globalCron: '',
    washBytes: 4096,
    nodes: [], jobs: [], jobNodeFilter: 0, jobTimer: null, shareTimer: null, snapshotNodeFilter: 0,
    snapshots: [], snapshotSelected: new Set(), snapshotDetail: null, jobRuns: null,
    resourceSources: [], resourceResults: [],
    expandedJobs: {}, queueTab: {}, queuePager: {}, lastItems: {}, loadingHistory: {}, pendingFileActions: {},
    queueDefaultPageSize: (() => { try { const v = Number(localStorage.getItem('q2s-queue-page-size')); return [10,20,50,100].includes(v) ? v : 10; } catch (_) { return 10; } })(),
    accounts: [],
    transferJobs: [], remoteDir: null, tianyiTimer: null, tianyiAccount: null,
    priority: null, priorityDirty: false, priorityDrag: null, dirName: null, davDir: null,
  };
  const $ = (s, r = document) => r.querySelector(s);
  const $$ = (s, r = document) => Array.from(r.querySelectorAll(s));
  const DEFAULT_CRON = '0 1,4,7,10,13,16,19,20,21,22,23 * * *';
  const BROWSE_TIMEOUT_MS = 30000;
  function on(sel, ev, fn) { const el = $(sel); if (el) el.addEventListener(ev, fn); return el; }
  // ---------- theme ----------
  function currentTheme() { return document.documentElement.getAttribute('data-theme') === 'dark' ? 'dark' : 'light'; }
  function syncThemeToggle() {
    const btn = $('#themeToggle'); if (!btn) return;
    const dark = currentTheme() === 'dark';
    btn.textContent = dark ? '☀️ 明亮' : '🌙 暗色';
    btn.title = dark ? '切换到明亮主题' : '切换到暗色主题';
  }
  function applyTheme(theme, persist) {
    const next = theme === 'dark' ? 'dark' : 'light';
    document.documentElement.setAttribute('data-theme', next);
    if (persist) { try { localStorage.setItem('q2s-theme', next); } catch (_) {} }
    syncThemeToggle();
  }
  on('#themeToggle', 'click', () => applyTheme(currentTheme() === 'dark' ? 'light' : 'dark', true));
  if (window.matchMedia) {
    const mq = window.matchMedia('(prefers-color-scheme: dark)');
    const followSystem = ev => {
      let saved = null;
      try { saved = localStorage.getItem('q2s-theme'); } catch (_) {}
      if (saved !== 'light' && saved !== 'dark') applyTheme(ev.matches ? 'dark' : 'light', false);
    };
    if (mq.addEventListener) mq.addEventListener('change', followSystem);
    else if (mq.addListener) mq.addListener(followSystem);
  }
  syncThemeToggle();

  function esc(s) { return String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c])); }
  function fmtBytes(n) { n = Number(n) || 0; if (n < 1024) return n + ' B'; const u = ['KiB', 'MiB', 'GiB', 'TiB']; let i = -1; do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1); return n.toFixed(n >= 10 ? 1 : 2) + ' ' + u[i]; }
  function fmtTime(ts) { if (!ts) return '—'; const d = new Date(ts * 1000); if (isNaN(d.getTime())) return '—'; const p = x => String(x).padStart(2, '0'); return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`; }
  function fmtDuration(sec) { sec = Math.max(0, Math.floor(sec || 0)); const d = Math.floor(sec / 86400); const h = Math.floor(sec % 86400 / 3600); const m = Math.floor(sec % 3600 / 60); if (d) return `${d} 天 ${h} 小时`; if (h) return `${h} 小时 ${m} 分`; if (m) return `${m} 分钟`; return `${sec} 秒`; }
  function fmtSpeed(bps) { return fmtBytes(bps) + '/s'; }
  function phaseLabel(phase) { return ({ download: '⬇ 下载中', hash: '# 计算哈希', upload: '⬆ 上传中', stream: '⬇/⬆ 流式传输中', cas: '📝 生成 CAS', prepare: '🔍 准备中', link: '🔗 获取直链', retry: '⏳ 退避重试' }[phase] || ''); }
  function etaText(eta) { if (eta === undefined || eta === null || eta < 0) return ''; return ' · 剩余约 ' + fmtDuration(eta); }

  function statusLabel(s) { return ({ running: '运行中', success: '成功', partial: '部分失败', failed: '失败', canceled: '已停止', cancelled: '已停止', skipped: '跳过', queued: '等待中', paused: '暂停', resumable: '可续传', config: '配置快照', complete: '追更完成', following: '追更中', link_invalid: '链接失效', blocked: '校验阻塞', pending: '待清理', abandoned: '已放弃', online: '在线', offline: '离线', unauthorized: 'Token 无效', error: '异常', ok: '正常', logged_in: '已登录', logged_out: '未登录', need_captcha: '需要验证码' }[s] || s || '—'); }
  function badge(s) { return `<span class="badge ${esc(s)}">${esc(statusLabel(s))}</span>`; }
  function toast(msg, isError = false) { const el = $('#toast'); el.textContent = msg; el.className = 'toast' + (isError ? ' error' : ''); clearTimeout(toast._t); toast._t = setTimeout(() => el.classList.add('hidden'), 3500); }
  async function api(path, opts = {}) {
    const { timeoutMs, ...fetchOpts } = opts;
    const options = { headers: {}, ...fetchOpts };
    if (options.body && typeof options.body !== 'string') { options.body = JSON.stringify(options.body); options.headers['Content-Type'] = 'application/json'; }
    let timer = null, controller = null;
    if (timeoutMs) {
      controller = new AbortController();
      options.signal = controller.signal;
      timer = setTimeout(() => controller.abort(), timeoutMs);
    }
    let res;
    try {
      res = await fetch(path, options);
    } catch (err) {
      if (err && err.name === 'AbortError') throw new Error('请求超时，请重试');
      throw err;
    } finally { if (timer) clearTimeout(timer); }
    let data = null; try { data = await res.json(); } catch (_) {}
    if (res.status === 401) { showLogin(); throw new Error('未登录'); }
    if (!res.ok) throw new Error((data && data.error) || `请求失败 (${res.status})`);
    return data;
  }
  function browseRetryable(err) {
    const m = String((err && err.message) || err || '');
    if (/失效|过期|目录不存在|不存在|未配置|未登录|账号|权限|非法|无效|已取消/.test(m)) return false;
    return true;
  }
  async function apiWithRetry(path, opts = {}, retries = 2) {
    let lastErr = null;
    for (let attempt = 0; attempt <= retries; attempt++) {
      try { return await api(path, opts); }
      catch (err) {
        lastErr = err;
        if (attempt >= retries || !browseRetryable(err)) throw err;
        await new Promise(resolve => setTimeout(resolve, attempt === 0 ? 400 : 900));
      }
    }
    throw lastErr;
  }
  function showLogin() { $('#loginPage').classList.remove('hidden'); $('#app').classList.add('hidden'); }
  function showApp() { $('#loginPage').classList.add('hidden'); $('#app').classList.remove('hidden'); loadNodes(); loadJobs(); loadAccounts(); loadShares(); loadSettings(); startJobTimer(); }
  on('#loginForm', 'submit', async e => {
    e.preventDefault(); $('#loginError').textContent = '';
    try { await api('/api/login', { method: 'POST', body: { password: $('#loginPassword').value } }); showApp(); } catch (err) { $('#loginError').textContent = err.message; }
  });
  on('#logoutBtn', 'click', async () => { try { await api('/api/logout', { method: 'POST' }); } catch (_) {} stopShareTimer(); showLogin(); });

  async function switchView(v) {
    if (state.view === 'priority' && v !== 'priority' && state.priorityDirty) {
      const leave = await uiConfirm({ title: '未保存修改', message: '重复优先级有未保存修改，确定离开？', confirmText: '离开页面', cancelText: '继续编辑' });
      if (!leave) return;
      state.priorityDirty = false;
    }
    state.view = v;
    $$('.tab').forEach(t => t.classList.toggle('active', t.dataset.view === v));
    $$('.view').forEach(x => x.classList.toggle('active', x.id === 'view-' + v));
    if (v === 'shares') { if (!state.archive) renderShares(); loadShares(); startShareTimer(); } else stopShareTimer();
    if (v === 'resources') loadResourceSources();
    if (v === 'priority') loadPriority();
    if (v === 'templates') loadTemplates();
    if (v === 'nodes') { loadSettings(); loadNodes(); }
    if (v === 'snapshots') { loadNodes(); loadSnapshots(); }
    if (v === 'settings') { loadSettings(); }
    if (v === 'backup') { loadBackupState(); }
    if (v === 'jobs') { loadNodes(); loadJobs(); startJobTimer(); } else { stopJobTimer(); }
    if (v === 'accounts') { loadNodes(); loadAccounts(); }
  }
  $$('.tab').forEach(t => t.addEventListener('click', () => switchView(t.dataset.view)));

  // ---------- modal plumbing ----------
  // A single modal stack guarantees nested dialogs always layer above the
  // dialog that opened them, independent of DOM order.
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
    if (id === 'jobRunsModal') closeJobRuns();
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
    const c = e.target.closest('[data-close]'); if (c) { hideModal(c.dataset.close); return; }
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

  // ---------- shares ----------
  function startShareTimer() { if (state.shareTimer) return; state.shareTimer = setInterval(() => { if (state.view === 'shares' && !state.archive && !state.shareLoading && !document.hidden) loadShares(); }, 4000); }
  function stopShareTimer() { if (state.shareTimer) clearInterval(state.shareTimer); state.shareTimer = null; }
  function shareRemoteFields(t) {
    const out = {};
    if (!t) return out;
    ['gateMatched','matchedJobs','casHave','casTotal','casPercent','casComplete','transferring'].forEach(k => { if (k in t) out[k] = t[k]; });
    return out;
  }
  async function loadShares(opts = {}) {
    if (state.shareLoading && !opts.force) return;
    state.shareLoading = true;
    const seq = ++state.shareReqSeq;
    try {
      if (state.archive) {
        state.snapshots = (await api('/api/snapshots', { timeoutMs: 15000 })) || [];
        if (seq === state.shareReqSeq) renderArchive();
        return;
      }
      const local = (await api('/api/shares', { timeoutMs: 10000 })) || [];
      if (seq !== state.shareReqSeq) return;
      const prev = new Map((state.shares || []).map(t => [Number(t.id), t]));
      state.shares = local.map(t => ({ ...t, ...shareRemoteFields(prev.get(Number(t.id))) }));
      state.sharesLoaded = true;
      renderShares();
      // Remote gate status is fetched separately so slow/offline nodes never
      // block the follow list from rendering.
      const statusSeq = ++state.shareStatusSeq;
      api('/api/shares/gate-status', { timeoutMs: 25000 }).then(statuses => {
        if (seq !== state.shareReqSeq || statusSeq !== state.shareStatusSeq) return;
        const byId = new Map((statuses || []).map(s => [Number(s.id), s]));
        state.shares = state.shares.map(t => ({ ...t, ...(byId.get(Number(t.id)) || {}) }));
        renderShares();
      }).catch(() => {});
    } catch (err) {
      if (seq === state.shareReqSeq) {
        if (!state.shares.length) { const box = $('#sharesList'); if (box) box.innerHTML = `<div class="card empty-state">${esc(err.message)}</div>`; }
        toast(err.message, true);
      }
    } finally { if (seq === state.shareReqSeq) state.shareLoading = false; }
  }
  function setShareView(v) {
    state.shareView = v; localStorage.setItem('q2s-share-view', v);
    $('#shareViewList').className = 'btn small ' + (v === 'list' ? 'primary' : 'ghost');
    $('#shareViewCard').className = 'btn small ' + (v === 'card' ? 'primary' : 'ghost');
    if (state.archive) renderArchive(); else renderShares();
  }
  on('#shareViewList', 'click', () => setShareView('list'));
  on('#shareViewCard', 'click', () => setShareView('card'));
  on('#shareArchiveBtn', 'click', () => {
    state.archive = !state.archive;
    $('#shareArchiveBtn').className = 'btn small ' + (state.archive ? 'primary' : 'ghost');
    $('#shareArchiveBtn').textContent = state.archive ? '返回追更任务' : '已完成归档';
    if (state.archive && state.view !== 'shares') switchView('shares');
    loadShares();
  });

  function posterUrl(p) { return p ? `/api/tmdb/image?size=w342&path=${encodeURIComponent(p)}` : ''; }
  function posterCard(p, mediaType) {
    if (p) return `<img class="share-poster" loading="lazy" src="${posterUrl(p)}" alt="封面">`;
    return `<div class="share-poster">${mediaType === 'movie' ? '🎬' : '📺'}</div>`;
  }
  function progressBarHtml(label, pct, complete, big) {
    const cls = complete ? 'complete' : 'following';
    const width = Math.max(0, Math.min(100, pct || 0));
    if (big) {
      return `<div class="card-progress">
        <div class="progress-row"><span class="progress-label ${cls}">${esc(label)}</span><b class="progress-pct ${cls}">${Math.round(width)}%</b></div>
        <div class="progress season big ${cls}"><i style="width:${width}%"></i></div>
      </div>`;
    }
    return `<div class="progress-label ${cls}">${esc(label)}</div>
      <div class="progress season ${cls}"><i style="width:${width}%"></i></div>`;
  }
  function progressHtml(t, big = false) {
    const p = t.progress || {};
    if (p.mode === 'files' || !p.total) {
      let html = `<div class="card-progress"><div class="progress-label">${esc(p.label || '已转存 0 个文件')}</div></div>`;
      if (t.gateMatched && t.casTotal > 0) {
        html += progressBarHtml(`CAS 生成 已生成 CAS ${t.casHave || 0} / ${t.casTotal} 集`, t.casPercent || 0, !!t.casComplete, big);
      }
      return html;
    }
    const pct = Math.max(0, Math.min(100, p.percent || 0));
    let html = progressBarHtml(p.label || '', pct, !!p.complete, big);
    if (t.gateMatched && t.casTotal > 0) {
      html += progressBarHtml(`CAS 生成 已生成 CAS ${t.casHave || 0} / ${t.casTotal} 集`, t.casPercent || 0, !!t.casComplete, big);
    }
    return html;
  }
  function relativeUpdateLabel(ts) {
    const t = Number(ts) || 0;
    if (!t) return '今天更新';
    const d = new Date(t * 1000);
    const now = new Date();
    const a = new Date(d.getFullYear(), d.getMonth(), d.getDate());
    const b = new Date(now.getFullYear(), now.getMonth(), now.getDate());
    const days = Math.max(0, Math.round((b - a) / 86400000));
    return days <= 0 ? '今天更新' : `${days} 天前更新`;
  }
  function linkInvalidBanner(t) {
    if (!t.linkInvalid) return '';
    return `<div class="link-invalid-warning">⚠ 分享链接已失效：${esc(t.linkInvalidReason || '请更换链接')} <button type="button" class="btn small danger" data-share-action="edit" data-id="${t.id}">编辑更换链接</button></div>`;
  }
  function cleanupLabel(s) {
    return ({ pending: '待清理', running: '清理中', success: '已清理', blocked: '校验阻塞', failed: '清理失败', cancelled: '已取消', reported: '已上报', not_linked: '未关联传输任务' }[s] || s || '');
  }
  function archiveCleanupText(d) {
    const status = d && d.cleanupStatus;
    if (!status) return '—';
    let text = cleanupLabel(status);
    if (status === 'success') {
      const parts = [];
      if (d.cleanupDeletedFiles) parts.push(`${d.cleanupDeletedFiles} 个文件`);
      if (d.cleanupDeletedDirs) parts.push(`${d.cleanupDeletedDirs} 个目录`);
      if (parts.length) text += `（删除 ${parts.join(' / ')}）`;
    } else if (d.cleanupError) {
      text += `：${d.cleanupError}`;
    }
    return text;
  }
  function cleanupSummary(t) {
    if (!t.gateMatched) return '';
    const parts = [];
    if (t.cleanupStatus) {
      let line = `🧹 门控清理：${cleanupLabel(t.cleanupStatus)}`;
      const last = (t.cleanups || []).slice().reverse().find(x => x.status === t.cleanupStatus) || (t.cleanups || []).slice(-1)[0];
      if (last) {
        if (last.status === 'success') line += `（删除 ${last.deletedFiles} 个文件 / ${last.deletedDirs} 个目录）`;
        else if (last.error) line += `：${last.error}`;
      }
      parts.push(`<div class="muted small">${esc(line)}</div>`);
    }
    return parts.join('');
  }
  function scheduleLabel(t) {
    const mode = t.triggerMode || 'interval';
    if (mode === 'cron') return 'cron: ' + (t.cron || '—');
    if (mode === 'global') return '全局 cron: ' + (state.globalCron || '未配置（回退间隔）');
    return '每 ' + (t.intervalMinutes || 30) + ' 分钟';
  }
  function shareActions(t) {
    const runBtn = t.running
      ? `<button class="btn small danger" data-share-action="stop" data-id="${t.id}">停止</button>`
      : `<button class="btn small primary" data-share-action="check" data-id="${t.id}">立即检查</button>`;
    const completeBtn = t.progress && t.progress.complete
      ? `<button class="btn small ghost" data-share-action="reopen" data-id="${t.id}">重新追更</button>`
      : `<button class="btn small ghost" data-share-action="complete" data-id="${t.id}">标记完成</button>`;
    return `${runBtn}${completeBtn}
      <button class="btn small ghost" data-share-action="edit" data-id="${t.id}" ${t.running ? 'disabled' : ''}>编辑</button>
      <button class="btn small ghost" data-share-action="reset" data-id="${t.id}" title="清空已转存记录、进度归零以便重新转存（保留归档快照与任务配置）" ${t.running ? 'disabled' : ''}>重置转存记录</button>
      <button class="btn small danger" data-share-action="delete" data-id="${t.id}" ${t.running ? 'disabled' : ''}>删除</button>`;
  }
  function selectedSummary(t) {
    const items = t.selectedItems || [];
    if (!items.length) return '<span class="muted small">全部内容</span>';
    return items.slice(0, 6).map(it => `<span class="share-chip">${it.isDir ? '📁 ' : '🎬 '}${esc(it.path)}${it.number !== undefined && it.number !== null ? ' → Season ' + it.number : ''}</span>`).join('') + (items.length > 6 ? `<span class="share-chip">+${items.length - 6}</span>` : '');
  }
  function tmdbSummary(t) {
    if (!t.tmdbId) return '未匹配 TMDB';
    const seasons = t.tmdbSeasons || [];
    let extra = '';
    if (t.tmdbMediaType === 'tv' && seasons.length) {
      extra = ' · ' + seasons.map(s => 'S' + String(s.seasonNumber).padStart(2, '0') + '(' + s.episodeCount + '集)').join('、');
    }
    return `${t.tmdbTitle || ''}${t.tmdbYear ? ' (' + t.tmdbYear + ')' : ''} · ${t.tmdbMediaType === 'tv' ? '剧集' : '电影'}${extra}`;
  }
  function transferringHtml(t) {
    return t && t.transferring ? '<span class="share-transferring">正在传输</span>' : '';
  }
  function shareCardMeta(t) {
    const acc = t.quarkAccountName ? '☁ ' + esc(t.quarkAccountName) : '';
    const node = t.transferNodeName ? '🖥 ' + esc(t.transferNodeName) : '';
    const last = t.lastCheckAt ? fmtTime(t.lastCheckAt) + (t.lastMessage ? ' · ' + t.lastMessage : '') : '尚未检查';
    return { acc, node, last };
  }
  function renderShares() {
    const box = $('#sharesList');
    if (!box) return;
    if (!state.sharesLoaded) { box.innerHTML = '<div class="card empty-state">正在加载追更任务…</div>'; return; }
    if (!state.shares.length) { box.innerHTML = '<div class="card empty-state">还没有追更任务。点击「新建追更任务」，粘贴分享链接并选择要转存的目录。</div>'; return; }
    if (state.shareView === 'list') {
      box.innerHTML = `<div class="table-wrap card share-list-wrap"><table class="share-list-table"><thead><tr><th>任务 / TMDB</th><th>追更进度</th><th>状态</th><th>上次检查</th><th>操作</th></tr></thead><tbody>${state.shares.map(t => {
        const m = shareCardMeta(t);
        const sub = [tmdbSummary(t), scheduleLabel(t), t.ignoreYear ? '忽略年份' : '', '更新：' + relativeUpdateLabel(t.lastUpdateAt), m.acc, m.node].filter(Boolean).join(' · ');
        return `
        <tr>
          <td class="share-list-task"><div class="share-list-title"><b>${esc(t.name)}</b></div><div class="share-list-sub" title="${esc(sub)}">${esc(sub)}</div>${linkInvalidBanner(t)}${cleanupSummary(t)}</td>
          <td class="share-list-progress">${progressHtml(t, false)}</td>
          <td>${badge(t.running ? 'running' : (t.linkInvalid ? 'link_invalid' : (t.lastStatus || '')))}${t.reopenPending ? ' <span class="badge following">等待新集</span>' : ''}${transferringHtml(t)}</td>
          <td><span class="muted small share-list-last" title="${esc(m.last)}">${esc(m.last)}</span></td>
          <td><div class="share-list-actions">${shareActions(t)}</div></td>
        </tr>`;
      }).join('')}</tbody></table></div>`;
      return;
    }
    box.innerHTML = `<div class="share-grid">${state.shares.map(t => {
      const m = shareCardMeta(t);
      const line1 = `更新：${relativeUpdateLabel(t.lastUpdateAt)} · ${scheduleLabel(t)} · 已转存 ${t.savedCount || 0} 个${t.templateId ? ' · 模板 #' + t.templateId : ''}${t.renameTemplate ? ' · 临时模板' : ''}${t.ignoreExtension ? ' · 忽略扩展名' : ''}${t.ignoreYear ? ' · 忽略年份' : ''}`;
      const line2 = [m.acc, m.node, '上次：' + m.last].filter(Boolean).join(' · ');
      return `
      <div class="card share-card${t.linkInvalid ? ' link-invalid' : ''}">
        ${posterCard(t.tmdbPosterPath, t.tmdbMediaType)}
        <div class="share-card-body">
          <div class="job-title">${esc(t.name)} ${badge(t.running ? 'running' : (t.linkInvalid ? 'link_invalid' : (t.lastStatus || '')))}${t.reopenPending ? ' <span class="badge following">等待新集</span>' : ''}${transferringHtml(t)}</div>
          <div class="muted small share-ellipsis" title="${esc(tmdbSummary(t))}">${esc(tmdbSummary(t))}</div>
          ${linkInvalidBanner(t)}
          ${progressHtml(t, true)}
          ${cleanupSummary(t)}
          <div class="muted small share-ellipsis" title="${esc(line1)}">${esc(line1)}</div>
          <div class="muted small share-ellipsis" title="${esc(line2)}">${esc(line2)}</div>
        </div>
        <div class="share-card-actions">${shareActions(t)}</div>
      </div>`;
    }).join('')}</div>`;
  }
  function renderArchive() {
    const box = $('#sharesList');
    if (!box) return;
    if (!state.snapshots.length) { box.innerHTML = '<div class="card empty-state">暂无已完成追更快照。追更自动完成或手动标记完成后会在此归档，删除源文件后仍可复盘。</div>'; return; }
    if (state.shareView === 'list') {
      box.innerHTML = `<div class="table-wrap card share-list-wrap"><table class="share-list-table"><thead><tr><th>任务</th><th>完成时间</th><th>完成方式</th><th>追更进度</th><th>文件数</th><th>清理状态</th><th>操作</th></tr></thead><tbody>${state.snapshots.map(s => {
        const d = s.data || {}; const tm = d.tmdb || {}; const p = d.progress || {};
        return `<tr>
          <td class="share-list-task"><b>${esc(s.taskName)}</b><br><span class="muted small">${esc(tm.title || '')}</span></td>
          <td>${fmtTime(s.completedAt)}</td>
          <td>${s.completionType === 'manual' ? '手动标记' : '自动完成'}</td>
          <td>${esc(p.label || '')}</td>
          <td>${(d.files || []).length}</td>
          <td>${esc(archiveCleanupText(d))}</td>
          <td><button class="btn small ghost" data-snapshot-open="${s.id}">查看 / 导出</button></td>
        </tr>`; }).join('')}</tbody></table></div>`;
      return;
    }
    box.innerHTML = `<div class="share-grid">${state.snapshots.map(s => {
      const d = s.data || {}; const tm = d.tmdb || {}; const p = d.progress || {};
      const cls = p.complete ? 'complete' : '';
      return `<div class="card share-card" data-snapshot-open="${s.id}" style="cursor:pointer">
        ${posterCard(tm.posterPath, tm.mediaType)}
        <div class="share-card-body">
          <div class="job-title">${esc(s.taskName)} <span class="badge complete">已完成归档</span></div>
          <div class="muted small share-ellipsis">${esc(tm.title || '')}${tm.year ? ' (' + tm.year + ')' : ''} · ${s.completionType === 'manual' ? '手动完成' : '自动完成'}</div>
          <div class="progress-label ${cls}">${esc(p.label || '')}</div>
          ${p.total ? `<div class="progress season complete"><i style="width:100%"></i></div>` : ''}
          <div class="muted small share-ellipsis">完成时间：${fmtTime(s.completedAt)} · 已转存 ${(d.files || []).length} 个文件 · 清理状态：${esc(archiveCleanupText(d))}</div>
        </div>
      </div>`; }).join('')}</div>`;
  }
  on('#addShareBtn', 'click', () => openShareModal(null));
  on('#sharesList', 'click', async e => {
    const snapEl = e.target.closest('[data-snapshot-open]');
    if (snapEl) { openSnapshot(Number(snapEl.dataset.snapshotOpen)); return; }
    const btn = e.target.closest('[data-share-action]'); if (!btn) return;
    const id = Number(btn.dataset.id); const t = state.shares.find(x => x.id === id);
    try {
      const act = btn.dataset.shareAction;
      if (act === 'edit') openShareModal(t);
      else if (act === 'check') { await api(`/api/shares/${id}/check`, { method: 'POST' }); toast('已开始检查'); loadShares(); }
      else if (act === 'stop') { await api(`/api/shares/${id}/stop`, { method: 'POST' }); toast('已发送停止信号'); loadShares(); }
      else if (act === 'complete' || act === 'reopen') {
        if (act === 'reopen') {
          if (!(await uiConfirm({ title: '重新追更', message: '重新追更会检查夸克目标目录；若目录/文件已被删除会自动重建并重新转存缺失文件，已有文件不重复转存。继续？', confirmText: '重新追更' }))) return;
        } else if (t && t.gateMatched) {
          const jobs = (t.matchedJobs || []).map(x => '• ' + x).join('\n');
          const ok = await uiConfirm({
            title: '⚠ 手动标记完成并清理夸克源文件', danger: true, confirmText: '确认完成并清理',
            message: `将跳过集数校验，直接清理自动匹配到的门控任务下已经生成 CAS 的夸克源文件：\n${jobs}\n\n风险提示：\n• 已删除的夸克源文件无法恢复\n• 未生成 CAS 的源文件不会被删除\n• 未转存完成的子目录会保留`,
          });
          if (!ok) return;
        } else {
          if (!(await uiConfirm({ title: '手动标记完成', message: `确定将追更任务「${t ? t.name : id}」标记为完成？`, confirmText: '标记完成' }))) return;
        }
        const res = await api(`/api/shares/${id}/complete`, { method: 'POST', body: { complete: act === 'complete' } });
        if (act === 'complete') {
          toast(res.warning || '已标记追更完成并归档快照');
        } else {
          let msg = '已重新追更';
          if (res.recreated) msg += '：目标目录已重建';
          else if (res.clearedRecords) msg += `：清理 ${res.clearedRecords} 条失效记录`;
          else msg += '：目标文件均存在，进入等待新集';
          if (res.warning) msg += '（' + res.warning + '）';
          toast(msg);
        }
        loadShares();
      } else if (act === 'reset') {
        if (!(await uiConfirm({ title: '重置转存记录', message: '重置转存记录后将清空已转存记录，追更进度归零，下次检查重新判断。', sub: '任务配置、目录编号和归档快照会保留。', confirmText: '重置记录' }))) return;
        const res = await api(`/api/shares/${id}/reset`, { method: 'POST' }); toast(`已重置转存记录（清除 ${res.cleared || 0} 条）`); loadShares();
      } else if (act === 'delete') {
        let msg = `确认删除追更任务「${t ? t.name : id}」？`;
        let sub = '已转存记录和清理日志保留，归档快照保留。';
        if (t && t.gateMatched) {
          const jobs = (t.matchedJobs || []).map(x => '• ' + x).join('\n');
          msg = `⚠ 删除追更任务「${t.name}」\n\n该追更任务已自动匹配门控任务：\n${jobs}\n\n删除后将：\n• 取消该追更任务所有尚未执行的清理任务\n• 后续不再触发该追更任务的按季清理\n• 已执行的清理无法恢复，已删除的夸克源文件不会恢复\n• 普通传输任务的删源逻辑不受影响`;
          sub = '追更任务配置会被删除，已转存记录与清理日志保留。';
        }
        if (!(await uiConfirm({ title: '删除追更任务', message: msg, sub, confirmText: '确认删除', danger: true }))) return;
        await api(`/api/shares/${id}`, { method: 'DELETE' }); toast('已删除（转存记录与清理日志保留）'); loadShares();
      }
    } catch (err) { toast(err.message, true); }
  });

  // selected share content picker
  function selKey(it) { return it.fid || it.path; }
  function isChecked(it) { return state.picker.selected.has(selKey(it)); }
  function currentShareAccountId() { return Number(($('#shareQuarkAccount') && $('#shareQuarkAccount').value) || 0); }
  function initPicker(url, passcode, selected, accountId) {
    state.picker = { url: url || '', passcode: passcode || '', quarkAccountId: Number(accountId || 0), root: [], children: {}, errors: {}, expanded: {}, loading: {}, selected: new Map(), onlyDirs: false, backup: null };
    (selected || []).forEach(it => state.picker.selected.set(selKey(it), {
      fid: it.fid, path: it.path, name: it.name, isDir: !!it.isDir,
      number: (it.number === undefined || it.number === null) ? null : Number(it.number),
    }));
  }
  function selectedDuplicateNumbers() {
    const p = state.picker; const dup = new Set(); const seen = new Set();
    if (!p) return dup;
    for (const it of p.selected.values()) {
      if (it.isDir && it.number !== null && it.number !== undefined) {
        if (seen.has(it.number)) dup.add(it.number);
        seen.add(it.number);
      }
    }
    return dup;
  }
  function renderPickSummary() {
    const p = state.picker; if (!p) return;
    const items = Array.from(p.selected.values());
    const dup = selectedDuplicateNumbers();
    const box = $('#sharePickSummary');
    if (box) {
      box.innerHTML = `<span class="badge">${items.length}</span>` + (items.length
        ? items.slice(0, 4).map(it => `<span class="share-chip">${it.isDir ? '📁 ' : '🎬 '}${esc(it.name)}${it.isDir && it.number !== null ? ' → Season ' + it.number : ''}</span>`).join('') + (items.length > 4 ? `<span class="share-chip">+${items.length - 4}</span>` : '')
        : '<span class="muted small">尚未选择（留空按全部内容转存；建议勾选目录并填编号）</span>');
    }
    const countEl = $('#pickerSelectedCount'); if (countEl) countEl.textContent = String(items.length);
    const list = $('#pickerSelectedList');
    if (list) {
      list.innerHTML = items.length ? items.map(it => {
        const key = selKey(it);
        const num = it.number;
        const isDup = it.isDir && num !== null && num !== undefined && dup.has(num);
        const map = it.isDir
          ? (num !== null && num !== undefined ? `→ 保存目录/Season ${num}` : '未填编号（直接保存到目标目录，不保留父路径和所选目录名）')
          : '→ 保存目录下原文件名';
        return `<div class="picker-sel-item${isDup ? ' dup' : ''}">
          <div class="psi-top"><span>${it.isDir ? '📁' : '🎬'}</span><b title="${esc(it.name)}">${esc(it.name)}</b><button type="button" class="icon-btn" data-unselect="${esc(key)}" title="移除">×</button></div>
          <div class="psi-path muted small" title="${esc(it.path)}">${esc(it.path)}</div>
          ${it.isDir ? `<div class="psi-num"><input type="number" min="0" step="1" data-sel-number="${esc(key)}" value="${num !== null && num !== undefined ? num : ''}" placeholder="编号"><span class="psi-map ${isDup ? 'error-text' : ''}">${isDup ? '编号 ' + num + ' 重复！' : esc(map)}</span></div>` : `<div class="psi-map muted small">${esc(map)}</div>`}
        </div>`;
      }).join('') : '<div class="muted small" style="padding:10px 0">还没有选择内容</div>';
    }
  }
  async function loadPickerRoot(force) {
    const p = state.picker; if (!p) return;
    p.rootSeq = (p.rootSeq || 0) + 1;
    const seq = p.rootSeq;
    const list = $('#pickerList'); if (list) list.innerHTML = '<span class="muted small">读取中…（目录较大时可能需要几秒）</span>';
    try {
      const entries = await apiWithRetry('/api/shares/browse' + (force ? '?refresh=1' : ''), { method: 'POST', timeoutMs: BROWSE_TIMEOUT_MS, body: { shareUrl: p.url, passcode: p.passcode, quarkAccountId: p.quarkAccountId || 0 } });
      if (state.picker !== p || seq !== p.rootSeq) return;
      p.root = (entries || []).map(e => ({ fid: e.fid, name: e.name, isDir: e.isDir, size: e.size, path: '/' + e.name }));
      p.children = {}; p.errors = {}; p.expanded = {}; p.loading = {}; p.childSeq = {};
      renderTree();
      if (p.root.length && !(state.tmdb && state.tmdb.selected) && (!$('#shareName').value || $('#shareName').value === state.nameSuggested)) {
        try {
          const r = await api('/api/media/recognize', { method: 'POST', body: { name: p.root[0].name, relPath: '/' + p.root[0].name, rootName: '', taskName: '' } });
          if (r && r.title) { state.nameSuggested = r.title; $('#shareName').value = r.title; updateTitleSourceHint(); }
        } catch (_) {}
      }
    } catch (err) {
      if (state.picker !== p || seq !== p.rootSeq) return;
      if (list) list.innerHTML = `<span class="error-text">${esc(err.message)}</span> <button type="button" class="btn small ghost" id="pickerRootRetry">重试</button>`;
    }
  }
  function findItemByKey(key) {
    const p = state.picker; if (!p) return null;
    const stack = [...p.root];
    for (const items of Object.values(p.children)) stack.push(...items);
    return stack.find(it => (it.fid || it.path) === key) || null;
  }
  async function loadPickerChildren(fid) {
    const p = state.picker; if (!p || p.loading[fid] || p.children[fid]) return;
    p.loading[fid] = true;
    p.childSeq = p.childSeq || {};
    const seq = (p.childSeq[fid] = (p.childSeq[fid] || 0) + 1);
    renderTree();
    p.errors = p.errors || {};
    delete p.errors[fid];
    try {
      const entries = await apiWithRetry('/api/shares/browse', { method: 'POST', timeoutMs: BROWSE_TIMEOUT_MS, body: { shareUrl: p.url, passcode: p.passcode, pdirFid: fid, quarkAccountId: p.quarkAccountId || 0 } });
      if (state.picker !== p || seq !== p.childSeq[fid]) return;
      const all = [...p.root]; for (const items of Object.values(p.children)) all.push(...items);
      const parent = all.find(x => x.fid === fid);
      const base = parent ? parent.path : '';
      p.children[fid] = (entries || []).map(x => ({ fid: x.fid, name: x.name, isDir: x.isDir, size: x.size, path: base + '/' + x.name }));
    } catch (err) { if (state.picker === p && seq === p.childSeq[fid]) { p.errors[fid] = err.message; } }
    if (state.picker === p && seq === p.childSeq[fid]) { delete p.loading[fid]; renderTree(); }
  }
  function treeRows(items, depth) {
    const p = state.picker;
    return items.map(it => {
      if (p.onlyDirs && !it.isDir) return '';
      const key = it.fid || it.path;
      const checked = isChecked(it);
      const exp = p.expanded[it.fid];
      const selectedDirect = p.selected.has(key);
      const selItem = p.selected.get(key);
      const errMsg = p.errors && p.errors[it.fid];
      const kids = it.isDir && exp ? (p.loading[it.fid] ? `<div class="picker-row loading" style="--depth:${depth + 1}"><span class="muted small">加载目录中…</span></div>` : (errMsg ? `<div class="picker-row loading" style="--depth:${depth + 1}"><span class="error-text">${esc(errMsg)}</span> <button type="button" class="btn small ghost" data-picker-retry="${esc(it.fid)}">重试</button></div>` : (p.children[it.fid] ? treeRows(p.children[it.fid], depth + 1) : ''))) : '';
      const numInput = it.isDir && selectedDirect
        ? `<input type="number" min="0" step="1" class="tree-num" data-tree-num="${esc(key)}" value="${selItem && selItem.number !== null && selItem.number !== undefined ? selItem.number : ''}" placeholder="编号" title="编号 N → 保存目录/Season N">`
        : '<span class="pr-num-empty"></span>';
      const childCount = it.isDir && p.children[it.fid] ? p.children[it.fid].length + ' 项' : (it.isDir ? '目录' : fmtBytes(it.size));
      return `<div class="picker-row ${it.isDir ? 'dir' : 'file'}${checked ? ' selected' : ''}" style="--depth:${depth}" data-row-key="${esc(key)}">
        <div class="pr-num">${numInput}</div>
        <div class="pr-check"><input type="checkbox" data-tree-check="${esc(key)}" ${checked ? 'checked' : ''}></div>
        <div class="pr-exp">${it.isDir ? `<button type="button" class="icon-btn tree-toggle" data-tree-toggle="${esc(key)}" title="${exp ? '收起' : '展开'}">${exp ? '▾' : '▸'}</button>` : '<span class="file-ic">🎬</span>'}</div>
        <button type="button" class="pr-name" data-tree-toggle="${esc(key)}" title="${esc(it.path)}"><span class="pr-icon">${it.isDir ? '📁' : ''}</span><span class="pr-name-text">${esc(it.name)}</span></button>
        <div class="pr-size">${esc(childCount)}</div>
      </div>${kids}`;
    }).join('');
  }
  function renderTree() {
    const p = state.picker; if (!p) return;
    const list = $('#pickerList');
    if (list) list.innerHTML = p.root.length ? treeRows(p.root, 0) : '<span class="muted small">分享内没有内容</span>';
    const stats = $('#pickerStats');
    if (stats) {
      const all = [...p.root]; for (const items of Object.values(p.children)) all.push(...items);
      const dirs = all.filter(x => x.isDir).length, files = all.filter(x => !x.isDir).length;
      stats.textContent = `已加载 ${dirs} 个目录、${files} 个文件 · 已选 ${p.selected.size} 项${p.onlyDirs ? ' · 仅看目录' : ''}`;
    }
    const pathEl = $('#pickerPath'); if (pathEl) pathEl.textContent = p.url ? ('分享：' + p.url) : '未读取分享';
    renderPickSummary();
  }
  function togglePickerItem(it, force) {
    const p = state.picker; if (!p || !it) return;
    const key = selKey(it);
    const checked = force !== undefined ? force : !isChecked(it);
    if (checked) {
      p.selected.set(key, { fid: it.fid, path: it.path, name: it.name, isDir: it.isDir, number: it.isDir ? null : undefined });
    } else {
      p.selected.delete(key);
    }
  }
  on('#pickerList', 'click', e => {
    const retry = e.target.closest('[data-picker-retry]');
    if (retry && state.picker) { const fid = retry.dataset.pickerRetry; if (state.picker.errors) delete state.picker.errors[fid]; state.picker.expanded[fid] = true; loadPickerChildren(fid); return; }
    const cb = e.target.closest('[data-tree-check]');
    if (cb) { const it = findItemByKey(cb.dataset.treeCheck); togglePickerItem(it, cb.checked); renderTree(); return; }
    const tog = e.target.closest('[data-tree-toggle]');
    if (!tog) return;
    const it = findItemByKey(tog.dataset.treeToggle); if (!it) return;
    if (!it.isDir) { togglePickerItem(it); renderTree(); return; }
    const p = state.picker;
    if (p.expanded[it.fid]) { delete p.expanded[it.fid]; renderTree(); }
    else { p.expanded[it.fid] = true; if (!p.children[it.fid]) loadPickerChildren(it.fid); else renderTree(); }
  });
  function handleSelNumberChange(inp) {
    const p = state.picker; if (!p) return;
    const key = inp.dataset.treeNum || inp.dataset.selNumber;
    const item = key ? p.selected.get(key) : null;
    if (!item) return;
    const v = inp.value.trim();
    if (v === '') item.number = null;
    else {
      const n = Number(v);
      if (!Number.isInteger(n) || n < 0) { toast('编号必须是非负整数', true); inp.value = item.number !== null && item.number !== undefined ? item.number : ''; return; }
      item.number = n;
    }
    renderTree();
  }
  on('#pickerList', 'change', e => { const inp = e.target.closest('[data-tree-num]'); if (inp) handleSelNumberChange(inp); });
  on('#pickerSelectedList', 'change', e => { const inp = e.target.closest('[data-sel-number]'); if (inp) handleSelNumberChange(inp); });
  on('#pickerSelectedList', 'click', e => {
    const b = e.target.closest('[data-unselect]'); if (!b || !state.picker) return;
    state.picker.selected.delete(b.dataset.unselect); renderTree();
  });

  function openSharePickerModal() {
    const url = $('#shareUrl').value.trim(), pass = $('#sharePasscode').value.trim();
    if (!url) { toast('请先填写分享链接', true); return; }
    const aid = currentShareAccountId();
    if (!state.picker || state.picker.url !== url || state.picker.passcode !== pass || Number(state.picker.quarkAccountId || 0) !== aid) initPicker(url, pass, [], aid);
    state.picker.backup = new Map(state.picker.selected);
    $('#pickerUrlLine').textContent = url;
    $('#openSharePickerBtn').classList.remove('hidden');
    showModal('sharePickerModal');
    if (!state.picker.root.length) loadPickerRoot(); else renderTree();
  }
  function cancelSharePicker() {
    if (state.picker && state.picker.backup) {
      state.picker.selected = new Map(state.picker.backup);
      state.picker.backup = null;
    }
    hideModal('sharePickerModal');
    renderPickSummary();
  }
  on('#openSharePickerBtn', 'click', openSharePickerModal);
  on('#pickerCancelBtn', 'click', cancelSharePicker);
  on('#pickerCloseBtn', 'click', cancelSharePicker);
  on('#sharePickerModal', 'click', e => { if (e.target.id === 'sharePickerModal') cancelSharePicker(); });
  on('#pickerConfirmBtn', 'click', () => {
    const dup = selectedDuplicateNumbers();
    if (dup.size) { toast('目录编号重复：' + Array.from(dup).join(', '), true); return; }
    if (state.picker) state.picker.backup = null;
    hideModal('sharePickerModal');
    renderPickSummary();
  });
  on('#pickerOnlyDirsBtn', 'click', () => {
    if (!state.picker) return;
    state.picker.onlyDirs = !state.picker.onlyDirs;
    $('#pickerOnlyDirsBtn').className = 'btn small ' + (state.picker.onlyDirs ? 'primary' : 'ghost');
    renderTree();
  });
  on('#pickerClearBtn', 'click', () => { if (!state.picker) return; state.picker.selected.clear(); renderTree(); });
  on('#pickerSelectAllBtn', 'click', () => {
    const p = state.picker; if (!p) return;
    p.selected.clear();
    p.root.forEach(it => p.selected.set(selKey(it), { fid: it.fid, path: it.path, name: it.name, isDir: it.isDir, number: it.isDir ? null : undefined }));
    renderTree();
  });
  on('#pickerRefreshBtn', 'click', () => { if (state.picker) loadPickerRoot(true); });
  on('#pickerList', 'click', e => { if (e.target.closest('#pickerRootRetry')) loadPickerRoot(true); });
  on('#pickerExpandAllBtn', 'click', async () => {
    const p = state.picker; if (!p) return;
    const queue = p.root.filter(x => x.isDir);
    let steps = 0;
    while (queue.length && steps < 200) {
      const d = queue.shift(); steps++;
      p.expanded[d.fid] = true;
      if (!p.children[d.fid]) await loadPickerChildren(d.fid);
      else renderTree();
      const kids = p.children[d.fid] || [];
      kids.filter(x => x.isDir).forEach(x => queue.push(x));
    }
    renderTree();
  });
  on('#shareQuarkAccount', 'change', () => {
    const p = state.picker;
    if (p) { p.quarkAccountId = currentShareAccountId(); p.root = []; p.children = {}; p.errors = {}; p.expanded = {}; p.selected.clear(); p.loading = {}; renderTree(); renderPickSummary(); }
  });
  on('#loadShareBtn', 'click', () => {
    const url = $('#shareUrl').value.trim(), pass = $('#sharePasscode').value.trim();
    if (!url) { toast('请填写分享链接', true); return; }
    const aid = currentShareAccountId();
    if (state.picker && (state.picker.url !== url || state.picker.passcode !== pass || Number(state.picker.quarkAccountId || 0) !== aid)) state.picker.selected.clear();
    if (!state.picker || state.picker.url !== url || state.picker.passcode !== pass || Number(state.picker.quarkAccountId || 0) !== aid) initPicker(url, pass, [], aid);
    openSharePickerModal();
  });

  // ---------- directory picker ----------
  function dirPath() { return '/' + state.dir.stack.map(x => x.name).join('/'); }
  function dirParentPath(stack) { return '/' + stack.slice(0, -1).map(x => x.name).join('/'); }
  async function openDirPicker(fieldId) {
    state.dir = { stack: [], fieldId, quarkAccountId: (fieldId === 'shareSavePath') ? currentShareAccountId() : 0, entries: [], highlight: '', pin: null };
    $('#dirModalTitle').textContent = '选择夸克目录';
    showModal('dirModal');
    loadDirCurrent();
  }
  async function loadDirCurrent() {
    const d = state.dir; if (!d) return;
    const seq = (state.dirSeq = (state.dirSeq || 0) + 1);
    const fid = d.stack.length ? d.stack[d.stack.length - 1].fid : '';
    const listEl = $('#dirList');
    $('#dirError').textContent = '';
    if (listEl) listEl.innerHTML = '<div class="muted small" style="padding:16px">加载中…（目录较大时可能需要几秒）</div>';
    try {
      const entries = await apiWithRetry('/api/browse?cloud=quark' + (fid ? '&fid=' + encodeURIComponent(fid) : '') + (d.quarkAccountId ? '&accountId=' + encodeURIComponent(d.quarkAccountId) : ''), { timeoutMs: BROWSE_TIMEOUT_MS });
      if (state.dir !== d || seq !== state.dirSeq) return;
      let list = (entries || []).filter(x => x.isDir);
      if (d.pin) {
        const idx = list.findIndex(e => (d.pin.id && String(e.id) === String(d.pin.id)) || e.name === d.pin.name);
        if (idx >= 0) {
          const item = list.splice(idx, 1)[0];
          list.unshift(item);
          d.pin = { id: item.id, name: item.name };
        } else {
          list.unshift({ id: d.pin.id || ('new-' + Date.now()), name: d.pin.name, isDir: true });
        }
      }
      d.entries = list;
      $('#dirError').textContent = '';
      renderDir();
    } catch (err) {
      if (state.dir !== d || seq !== state.dirSeq) return;
      $('#dirError').textContent = err.message;
      if (listEl) listEl.innerHTML = `<div class="muted small" style="padding:16px">${esc(err.message)} <button type="button" class="btn small ghost" id="dirRetryBtn">重试</button></div>`;
    }
  }
  function renderDir() {
    const d = state.dir; if (!d) return;
    const cur = dirPath();
    const parts = ['<button type="button" data-crumb="-1">根目录</button>'];
    d.stack.forEach((s, i) => { parts.push('<span>/</span>', `<button type="button" data-crumb="${i}">${esc(s.name)}</button>`); });
    parts.push('<span class="muted small">（当前：' + esc(cur) + '）</span>');
    $('#dirCrumb').innerHTML = parts.join('');
    $('#dirRenameCurrentBtn').disabled = d.stack.length === 0;
    const items = d.entries || [];
    const listEl = $('#dirList');
    listEl.innerHTML = items.length ? items.map(e => {
      const hl = d.highlight && (String(e.id) === String(d.highlight) || e.name === d.highlight);
      return `<div class="dir-row${hl ? ' highlight' : ''}" data-dir-row-id="${esc(e.id)}">
        <span class="dir-ic">📁</span><span class="dname" data-dir-enter="${esc(e.id)}" data-dir-name="${esc(e.name)}">${esc(e.name)}</span>
        <button type="button" class="btn ghost small" data-dir-rename="${esc(e.id)}" data-dir-name="${esc(e.name)}">重命名</button>
      </div>`;
    }).join('') : '<div class="empty-state muted small" style="padding:16px">此目录为空，可点击下方「新建文件夹」</div>';
    if (d.highlight) setTimeout(() => { const el = listEl.querySelector('.dir-row.highlight'); if (el && el.scrollIntoView) el.scrollIntoView({ block: 'nearest' }); }, 0);
  }
  function updateFormPath(oldPrefix, newPath) {
    if (!state.dir || !state.dir.fieldId) return;
    const el = $('#' + state.dir.fieldId); if (!el) return;
    const v = el.value.trim();
    if (!v) { if (state.dir.fieldId === 'shareSavePath') el.value = newPath; return; }
    if (v === oldPrefix || v.startsWith(oldPrefix + '/')) el.value = newPath + v.slice(oldPrefix.length);
  }
  on('#dirCrumb', 'click', e => { const b = e.target.closest('[data-crumb]'); if (!b) return; const i = Number(b.dataset.crumb); state.dir.pin = null; state.dir.stack = i < 0 ? [] : state.dir.stack.slice(0, i + 1); loadDirCurrent(); });
  on('#dirList', 'click', e => {
    if (e.target.closest('#dirRetryBtn')) { loadDirCurrent(); return; }
    const enter = e.target.closest('[data-dir-enter]');
    if (enter) { state.dir.pin = null; state.dir.stack.push({ fid: enter.dataset.dirEnter, name: enter.dataset.dirName }); loadDirCurrent(); return; }
    const ren = e.target.closest('[data-dir-rename]');
    if (ren) openDirNameModal({ mode: 'renameRow', fid: ren.dataset.dirRename, oldName: ren.dataset.dirName });
  });
  function validateDirNameClient(name) {
    const v = String(name || '').trim();
    if (!v) return '文件夹名称不能为空';
    if (v === '.' || v === '..') return '文件夹名称不能为 . 或 ..';
    if (/[\/\\:*?"<>|]/.test(v)) return '文件夹名称不能包含 / \\ : * ? " < > |';
    if (v.length > 120) return '文件夹名称过长（最多 120 个字符）';
    return '';
  }
  function openDirNameModal(opts) {
    const d = state.dir; if (!d) return;
    let basePath = dirPath();
    let title = '新建文件夹', confirmLabel = '创建文件夹', initial = '';
    if (opts.mode === 'renameRow') {
      title = '重命名文件夹'; confirmLabel = '保存修改'; initial = opts.oldName || '';
    } else if (opts.mode === 'renameCurrent') {
      const last = d.stack[d.stack.length - 1];
      if (!last) return;
      basePath = dirParentPath(d.stack);
      opts = { mode: 'renameCurrent', fid: last.fid, oldName: last.name };
      title = '重命名当前目录'; confirmLabel = '保存修改'; initial = last.name;
    }
    state.dirName = { ...opts, basePath };
    $('#dirNameTitle').textContent = title;
    $('#dirNamePath').textContent = basePath;
    $('#dirNameInput').value = initial;
    $('#dirNameInput').placeholder = opts.mode === 'create' ? '请输入文件夹名称' : '请输入新的文件夹名称';
    $('#dirNameSubmitBtn').textContent = confirmLabel;
    $('#dirNameSubmitBtn').disabled = false;
    $('#dirNameError').textContent = '';
    showModal('dirNameModal');
    setTimeout(() => { const el = $('#dirNameInput'); if (el) { el.focus(); el.select(); } }, 0);
  }
  on('#dirNewBtn', 'click', () => openDirNameModal({ mode: 'create' }));
  on('#dirRenameCurrentBtn', 'click', () => openDirNameModal({ mode: 'renameCurrent' }));
  on('#dirNameInput', 'keydown', e => { if (e.key === 'Enter') { e.preventDefault(); submitDirName(); } });
  on('#dirNameInput', 'input', () => { $('#dirNameError').textContent = ''; });
  on('#dirNameSubmitBtn', 'click', submitDirName);
  async function submitDirName() {
    const ctx = state.dirName; const d = state.dir;
    if (!ctx || !d) return;
    const name = $('#dirNameInput').value.trim();
    const err = validateDirNameClient(name);
    if (err) { $('#dirNameError').textContent = err; return; }
    if (ctx.mode !== 'create' && name === ctx.oldName) { $('#dirNameError').textContent = '新名称与原名称相同'; return; }
    const btn = $('#dirNameSubmitBtn');
    btn.disabled = true;
    const prevLabel = btn.textContent;
    btn.textContent = ctx.mode === 'create' ? '创建中…' : '保存中…';
    $('#dirNameError').textContent = '';
    try {
      if (ctx.mode === 'create') {
        const res = await api('/api/quark/mkdir', { method: 'POST', body: { parentPath: dirPath(), name, quarkAccountId: d.quarkAccountId || 0 } });
        const newEntry = { id: (res && res.fid) || ('new-' + Date.now()), name, isDir: true };
        d.entries = (d.entries || []).filter(e => e.name !== name);
        d.entries.unshift(newEntry);
        d.pin = { id: newEntry.id, name: newEntry.name };
        d.highlight = newEntry.id || name;
        renderDir();
        hideModal('dirNameModal');
        toast('文件夹已创建');
        await loadDirCurrent();
        if (state.dir === d && d.entries && d.entries.length) {
          const idx = d.entries.findIndex(e => e.name === name || String(e.id) === String(newEntry.id));
          if (idx > 0) { const item = d.entries.splice(idx, 1)[0]; d.entries.unshift(item); renderDir(); }
          else if (idx < 0) { d.entries.unshift(newEntry); renderDir(); }
        }
        setTimeout(() => { if (state.dir === d) d.highlight = ''; }, 2500);
      } else if (ctx.mode === 'renameRow') {
        const parentPath = dirPath();
        const oldFull = parentPath === '/' ? '/' + ctx.oldName : parentPath + '/' + ctx.oldName;
        const res = await api('/api/quark/rename-dir', { method: 'POST', body: { fid: ctx.fid, parentPath, oldName: ctx.oldName, newName: name, quarkAccountId: d.quarkAccountId || 0 } });
        updateFormPath(oldFull, (res && res.path) || oldFull.slice(0, oldFull.lastIndexOf('/') + 1) + name);
        const row = (d.entries || []).find(e => String(e.id) === String(ctx.fid) || e.name === ctx.oldName);
        if (row) row.name = name;
        d.highlight = ctx.fid || name;
        renderDir();
        hideModal('dirNameModal');
        toast('目录已重命名');
        await loadDirCurrent();
        setTimeout(() => { if (state.dir === d) d.highlight = ''; }, 2500);
      } else {
        const last = d.stack[d.stack.length - 1];
        if (!last) return;
        const parentPath = dirParentPath(d.stack);
        const oldFull = dirPath();
        const res = await api('/api/quark/rename-dir', { method: 'POST', body: { fid: ctx.fid || last.fid, parentPath, oldName: ctx.oldName, newName: name, quarkAccountId: d.quarkAccountId || 0 } });
        last.name = name;
        updateFormPath(oldFull, (res && res.path) || (parentPath === '/' ? '/' + name : parentPath + '/' + name));
        d.highlight = last.fid || name;
        hideModal('dirNameModal');
        toast('目录已重命名');
        await loadDirCurrent();
        setTimeout(() => { if (state.dir === d) d.highlight = ''; }, 2500);
      }
    } catch (e) {
      $('#dirNameError').textContent = e.message;
      toast(e.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = prevLabel;
    }
  }
  on('#dirPickBtn', 'click', () => {
    const d = state.dir; if (!d) return;
    const p = dirPath();
    if (p === '/') { toast('不能选择根目录，请进入或新建一个目录', true); return; }
    const el = $('#' + d.fieldId); if (el) el.value = p;
    hideModal('dirModal');
  });
  document.addEventListener('click', e => {
    const b = e.target.closest('[data-dirpick]'); if (b) openDirPicker(b.dataset.dirpick);
  });

  // ---------- template tags ----------
  const COMMON_TAGS = [
    { label: '标题', token: '{title}', tip: '标题：TMDB 标题 ＞ 任务名 ＞ 识别标题' },
    { label: '季数', token: '{season:02}', tip: '季号，点击切换补零格式' },
    { label: '集数', token: '{episode:02}', tip: '集数，点击切换补零格式' },
    { label: '年份', token: '{year}', tip: '年份，如 2024' },
    { label: '扩展名', token: '{file_ext}', tip: '带点扩展名，如 .mkv' },
    { label: '分辨率', token: '{resolution}', tip: '分辨率，如 1080p / 2160p' },
    { label: '视频编码', token: '{video_codec:upper}', tip: '编码转大写，如 X265 / HEVC' },
    { label: '片源', token: '{source}', tip: '片源，如 WEB-DL / BluRay' },
    { label: '音频编码', token: '{audio_codec}', tip: '音频编码，如 DTS-HD MA / AAC' },
    { label: '日期', token: '{date}', tip: '日期 YYYY-MM-DD' },
    { label: '类型', token: '{media_type:zh}', tip: '剧集/电影/综艺/动漫' },
    { label: '任务名', token: '{task}', tip: '任务名称' },
  ];
  const TAG_GROUPS = [
    { title: '标题与 TMDB', tags: [
      { label: '原名', token: '{original_title}', tip: 'TMDB 原名或识别原名' },
      { label: '原文件名', token: '{original_name}', tip: '原完整文件名（含扩展名）' },
      { label: 'TMDB ID', token: '{tmdbid}', tip: '任务选择的 TMDB ID' },
      { label: '媒体类型', token: '{media_type}', tip: 'tv / movie / variety / anime' },
    ]},
    { title: '季集与日期', tags: [
      { label: '季数(原值)', token: '{season}' }, { label: '季数 3位', token: '{season:03}' },
      { label: '集数(原值)', token: '{episode}' }, { label: '集数 3位', token: '{episode:03}' },
      { label: '结束集', token: '{episode_end:02}', tip: '多集结束集；单集为空' },
      { label: '集数范围', token: '{if:episode_end}-E{episode_end:02}{/if}', tip: '自定义模板：有结束集时追加 -E02' },
      { label: '季集合并', token: '{season_episode}', tip: '单集 S01E08 / 多集 S01E08-E09' },
      { label: '日期紧凑', token: '{date:yyyyMMdd}' }, { label: 'Part', token: '{part:02}' },
    ]},
    { title: '画质与片源', tags: [
      { label: '分辨率别名', token: '{video_format}', tip: '同 {resolution}' },
      { label: '画质别名', token: '{quality}', tip: '兼容旧写法，同分辨率' },
      { label: 'HDR', token: '{hdr}', tip: 'HDR10+ / HDR / DV / SDR' },
      { label: '位深', token: '{bit_depth}', tip: '10bit / 8bit' },
      { label: '片源', token: '{source}', tip: 'WEB-DL / BluRay / HDTV' },
      { label: '平台', token: '{platform}', tip: '流媒体平台，如 HMAX / NF / DSNP' },
    ]},
    { title: '编码与音频', tags: [
      { label: '视频编码', token: '{video_codec}', tip: 'x265 / HEVC / H.264' },
      { label: '编码大写', token: '{video_codec:upper}', tip: '转大写，如 X265' },
      { label: '音频编码', token: '{audio_codec}', tip: 'DTS-HD MA / AAC / TrueHD' },
      { label: '音频别名', token: '{audio}', tip: '同 {audio_codec}' },
      { label: '声道', token: '{audio_channels}', tip: '7.1 / 5.1 / 2.0' },
      { label: '完整音频', token: '{audio_tag}', tip: '编码+声道+Atmos，如 DDP5.1.Atmos' },
    ]},
    { title: '版本与发布', tags: [
      { label: '版本', token: '{edition}', tip: 'EXTENDED / UNRATED / IMAX' },
      { label: '修正标记', token: '{customization}', tip: 'PROPER / REPACK / REMASTERED' },
      { label: '发布组', token: '{release_group}', tip: '方括号组或结尾 -GROUP' },
    ]},
    { title: '文件与序号', tags: [
      { label: '原文件名主体', token: '{name}' }, { label: '原完整名', token: '{orig}' },
      { label: '无点扩展名', token: '{ext}' }, { label: '带点扩展名', token: '{file_ext}' },
      { label: '序号', token: '{seq:02}' },
      { label: '包含条件', token: '{if:original_name~[CAS]} [CAS]{/if}', tip: '原文件名包含指定文本时输出（区分大小写）' },
      { label: '不包含条件', token: '{if:original_name!~[CAS]}...{/if}', tip: '原文件名不包含指定文本时输出' },
      { label: '条件结束', token: '{/if}', tip: '结束条件块' },
    ]},
  ];
  function tagButtonsHTML(list) {
    return list.map(t => `<button type="button" class="tag-btn" data-tag-insert="${esc(t.token)}" title="${esc(t.tip || '')}">${esc(t.label)} <small>${esc(t.token)}</small></button>`).join('');
  }
  function initTagPanels() {
    $('#commonTags').innerHTML = tagButtonsHTML(COMMON_TAGS);
    $('#extraTags').innerHTML = TAG_GROUPS.map(g => `<div class="tag-group"><div class="tag-group-title">${esc(g.title)}</div><div class="share-chips">${tagButtonsHTML(g.tags)}</div></div>`).join('');
    if ($('#shareTempTags')) $('#shareTempTags').innerHTML = tagButtonsHTML(COMMON_TAGS.slice(0, 8));
  }
  function insertAtCursor(el, text) {
    if (!el) return;
    const start = el.selectionStart ?? el.value.length;
    const end = el.selectionEnd ?? el.value.length;
    el.value = el.value.slice(0, start) + text + el.value.slice(end);
    const pos = start + text.length;
    el.focus();
    try { el.setSelectionRange(pos, pos); } catch (_) {}
    el.dispatchEvent(new Event('input', { bubbles: true }));
  }
  document.addEventListener('click', e => {
    const btn = e.target.closest('[data-tag-insert]'); if (!btn) return;
    e.preventDefault();
    const targetId = btn.closest('#shareModal') ? '#shareRenameTemplate' : '#templateBody';
    insertAtCursor($(targetId), btn.dataset.tagInsert);
  });
  // Season/episode main buttons cycle common padding formats on repeat clicks.
  document.addEventListener('click', e => {
    const btn = e.target.closest('#commonTags [data-tag-insert]'); if (!btn) return;
    const tok = btn.dataset.tagInsert;
    if (tok === '{season:02}' || tok === '{episode:02}') {
      let cycle = (btn.dataset.cycle ? Number(btn.dataset.cycle) : 0) + 1;
      btn.dataset.cycle = String(cycle);
      const name = tok.slice(1, tok.indexOf(':'));
      btn.dataset.tagInsert = cycle % 3 === 0 ? `{${name}}` : (cycle % 3 === 2 ? `{${name}:03}` : `{${name}:02}`);
    }
  }, true);

  // ---------- template community ----------
  async function loadTemplates() {
    try {
      state.templates = (await api('/api/templates')) || [];
      renderTemplates();
      fillTemplateSelect();
    } catch (err) { toast(err.message, true); }
  }
  function mediaTypeZH(t) { return ({ general: '通用', tv: '电视剧', movie: '电影', variety: '综艺', anime: '动漫' }[t] || t || '通用'); }
  function renderTemplates() {
    const box = $('#templatesList');
    if (!box) return;
    box.innerHTML = state.templates.map(t => `<div class="card share-card" style="padding:14px">
      <div class="job-title">${esc(t.name)} ${t.builtin ? '<span class="badge">内置</span>' : '<span class="badge success">自定义</span>'} <span class="badge">${esc(mediaTypeZH(t.mediaType))}</span></div>
      <div class="muted small">${esc(t.description || '')}</div>
      <code style="word-break:break-all;background:rgba(127,127,127,.08);padding:6px;border-radius:6px;font-size:12px">${esc(t.template)}</code>
      ${t.pattern ? `<div class="muted small">正则：<code>${esc(t.pattern)}</code></div>` : ''}
      <label class="check template-enable-toggle"><input type="checkbox" data-template-enabled="${t.id}" ${t.enabled ? 'checked' : ''}><span>在新建追更任务中可选</span></label>
      <div class="share-card-actions" style="padding:0">
        <button class="btn small ghost" data-template-copy="${t.id}">复制为自定义</button>
        ${t.builtin ? '' : `<button class="btn small ghost" data-template-edit="${t.id}">编辑</button><button class="btn small danger" data-template-delete="${t.id}">删除</button>`}
      </div>
    </div>`).join('');
  }
  on('#templatesList', 'change', async e => {
    const cb = e.target.closest('[data-template-enabled]'); if (!cb) return;
    const id = Number(cb.dataset.templateEnabled), enabled = cb.checked;
    try {
      await api(`/api/templates/${id}/enabled`, { method: 'PUT', body: { enabled } });
      const tp = state.templates.find(x => x.id === id);
      if (tp) tp.enabled = enabled;
      toast(enabled ? '模板已启用，新建追更任务时可选' : '模板已停用，新建追更任务时不再显示');
      const sel = $('#shareTemplateId');
      const cur = sel ? Number(sel.value) || 0 : 0;
      renderTemplates();
      fillTemplateSelect(cur);
    } catch (err) { cb.checked = !enabled; toast(err.message, true); }
  });
  on('#templatesList', 'click', async e => {
    const b = e.target.closest('[data-template-copy],[data-template-edit],[data-template-delete]'); if (!b) return;
    try {
      if (b.dataset.templateCopy) {
        const res = await api(`/api/templates/${b.dataset.templateCopy}/copy`, { method: 'POST' });
        toast('已复制为自定义模板'); await loadTemplates();
        const tp = state.templates.find(x => x.id === res.id); if (tp) openTemplateModal(tp);
      } else if (b.dataset.templateEdit) {
        const tp = state.templates.find(x => x.id === Number(b.dataset.templateEdit)); if (tp) openTemplateModal(tp);
      } else if (b.dataset.templateDelete) {
        const tp = state.templates.find(x => x.id === Number(b.dataset.templateDelete));
        if (!(await uiConfirm({ title: '删除模板', message: `确定删除模板「${tp ? tp.name : ''}」？`, sub: '引用它的任务将回退到临时模板 / 不重命名。', confirmText: '删除模板', danger: true }))) return;
        await api(`/api/templates/${b.dataset.templateDelete}`, { method: 'DELETE' });
        toast('模板已删除'); loadTemplates();
      }
    } catch (err) { toast(err.message, true); }
  });
  on('#addTemplateBtn', 'click', () => openTemplateModal(null));
  function openTemplateModal(tp) {
    $('#templateModalTitle').textContent = tp ? '编辑模板' : '新建模板';
    $('#templateId').value = tp ? tp.id : '';
    $('#templateName').value = tp ? tp.name : '';
    $('#templateDesc').value = tp ? (tp.description || '') : '';
    $('#templateMediaType').value = tp ? (tp.mediaType || 'general') : 'general';
    $('#templatePattern').value = tp ? (tp.pattern || '') : '';
    $('#templateBody').value = tp ? (tp.template || '') : '';
    $('#templateSampleName').value = '怪奇物语.S01E08.1080p.mkv';
    $('#templateSamplePath').value = '怪奇物语/Season 01/怪奇物语.S01E08.1080p.mkv';
    $('#templatePreviewTaskName').value = '';
    $('#templatePreviewTmdbId').value = '';
    $('#templateFormError').textContent = '';
    initTagPanels();
    showModal('templateModal');
    updateTemplatePreview();
  }
  function scheduleTemplatePreview() {
    clearTimeout(state.templatePreviewTimer);
    state.templatePreviewTimer = setTimeout(updateTemplatePreview, 250);
  }
  async function updateTemplatePreview() {
    const box = $('#templatePreviewBox'); if (!box) return;
    const body = $('#templateBody').value;
    if (!body.trim()) { box.textContent = '输入模板后自动预览'; return; }
    try {
      const res = await api('/api/rename/template/preview', { method: 'POST', body: {
        pattern: $('#templatePattern').value, template: body,
        sampleName: $('#templateSampleName').value, samplePath: $('#templateSamplePath').value,
        taskName: $('#templatePreviewTaskName').value.trim(),
        tmdbId: Math.max(0, Math.floor(Number($('#templatePreviewTmdbId').value)) || 0),
      } });
      const m = res.media || {};
      box.innerHTML = `<div>原文件：${esc(res.original)}</div>
        <div>识别：${esc(m.mediaType || 'unknown')} · 标题「${esc(m.title || '')}」 · 年份 ${m.year || '—'} · S${String(m.season || 0).padStart(2, '0')}E${String(m.episode || 0).padStart(2, '0')}${m.episodeEnd ? '-' + m.episodeEnd : ''}${m.date ? ' · ' + esc(m.date) : ''} · 置信度 ${(m.confidence || 0).toFixed(2)}</div>
        <div><b>输出：${esc(res.output)}</b></div>`;
    } catch (err) { box.innerHTML = `<span class="error-text">${esc(err.message)}</span>`; }
  }
  ['#templateBody', '#templatePattern', '#templateSampleName', '#templateSamplePath', '#templatePreviewTaskName', '#templatePreviewTmdbId'].forEach(sel => on(sel, 'input', scheduleTemplatePreview));
  on('#templateForm', 'submit', async e => {
    e.preventDefault();
    const id = $('#templateId').value;
    const payload = {
      name: $('#templateName').value, description: $('#templateDesc').value,
      mediaType: $('#templateMediaType').value, pattern: $('#templatePattern').value, template: $('#templateBody').value,
    };
    try {
      if (id) await api(`/api/templates/${id}`, { method: 'PUT', body: payload });
      else await api('/api/templates', { method: 'POST', body: payload });
      hideModal('templateModal'); toast('模板已保存'); loadTemplates();
    } catch (err) { $('#templateFormError').textContent = err.message; }
  });
  on('#templateExportBtn', 'click', async () => {
    try {
      const data = await api('/api/templates/export');
      const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' });
      const a = document.createElement('a'); a.href = URL.createObjectURL(blob); a.download = '189pic-workbench-templates.json'; a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 1000);
      toast('模板已导出');
    } catch (err) { toast(err.message, true); }
  });
  on('#templateImportBtn', 'click', () => $('#templateImportFile').click());
  on('#templateImportFile', 'change', async e => {
    const f = e.target.files[0]; if (!f) return;
    try {
      const text = await f.text();
      const data = JSON.parse(text);
      const res = await api('/api/templates/import', { method: 'POST', body: data });
      toast(`已导入 ${res.imported || 0} 个模板，跳过 ${res.skipped || 0} 个`);
      loadTemplates();
    } catch (err) { toast('导入失败：' + (err.message || err), true); }
    e.target.value = '';
  });

  // ---------- aggregated resource search ----------
  const RESOURCE_TYPE_LABELS = { telegram: 'Telegram频道' };
  const RESOURCE_SOURCE_HINTS = { telegram: '公开频道搜索会实时请求 t.me/s/{channel}?q=关键词，多频道并发聚合，无需同步。' };
  function resourceTypeLabel(t) { return RESOURCE_TYPE_LABELS[t] || t || '未知'; }
  function updateResourceSourceHint() {
    const hint = $('#resourceSourceHint');
    if (hint) hint.textContent = RESOURCE_SOURCE_HINTS.telegram;
  }
  function resourceMediaTags(m) {
    if (!m) return '';
    const tags = [];
    if (m.resolution || m.quality) tags.push(m.resolution || m.quality);
    if (m.platform) tags.push(m.platform);
    if (m.hdr) tags.push(m.hdr);
    if (m.videoCodec) tags.push(m.videoCodec);
    if (m.audioTag) tags.push(m.audioTag);
    if (m.releaseGroup) tags.push(m.releaseGroup);
    if (m.season > 0) tags.push('S' + String(m.season).padStart(2, '0') + (m.episode > 0 ? 'E' + String(m.episode).padStart(2, '0') : ''));
    if (m.year > 0) tags.push(String(m.year));
    if (!tags.length) return '';
    return `<span class="resource-media-tags">${tags.map(x => `<span class="badge">${esc(x)}</span>`).join('')}</span>`;
  }
  function renderResourceSources() {
    const box = $('#resourceSourceList'); if (!box) return;
    if (!state.resourceSources.length) {
      box.innerHTML = '<div class="empty-state muted small" style="padding:12px">暂无来源，请在下方添加 Telegram 频道。</div>';
      return;
    }
    box.innerHTML = state.resourceSources.map(s => {
      const err = s.lastError ? ` · <span class="error-text">${esc(s.lastError)}</span>` : '';
      return `<div class="resource-source-row">
        <div><b>${esc(s.name)}</b> <span class="badge">${esc(resourceTypeLabel(s.type))}</span>
          ${s.enabled ? '' : '<span class="badge partial">已停用</span>'}
          <div class="muted small">${s.enabled ? '已启用，搜索时实时获取' : '已停用'}${err}</div>
        </div>
        <div class="resource-source-actions">
          <button class="btn small ghost" type="button" data-resource-src-act="edit" data-id="${s.id}">编辑</button>
          <button class="btn small ghost" type="button" data-resource-src-act="test" data-id="${s.id}">测试</button>
          <button class="btn small danger" type="button" data-resource-src-act="delete" data-id="${s.id}">删除</button>
        </div>
      </div>`;
    }).join('');
  }
  async function loadResourceSources() {
    try {
      state.resourceSources = (await api('/api/resource/sources')) || [];
    } catch (err) {
      state.resourceSources = [];
      toast(err.message, true);
    }
    const sel = $('#resourceSourceFilter');
    if (sel) {
      const cur = String(state.resourceSourceFilter || 0);
      sel.innerHTML = '<option value="0">全部来源</option>' + state.resourceSources.map(s => `<option value="${s.id}">${esc(s.name)}（${esc(resourceTypeLabel(s.type))}）</option>`).join('');
      sel.value = Array.from(sel.options).some(o => o.value === cur) ? cur : '0';
    }
    renderResourceSources();
  }
  function resetResourceSourceForm() {
    $('#resourceSourceId').value = '';
    $('#resourceSourceFormTitle').textContent = '新增 Telegram 频道';
    $('#resourceSourceName').value = '';
    $('#resTgChannel').value = '';
    $('#resourceSourceEnabled').checked = true;
    $('#resourceSourceError').textContent = '';
    updateResourceSourceHint();
  }
  function editResourceSource(id) {
    const s = state.resourceSources.find(x => Number(x.id) === Number(id)); if (!s) return;
    $('#resourceSourceId').value = s.id;
    $('#resourceSourceFormTitle').textContent = '编辑频道 · ' + s.name;
    $('#resourceSourceName').value = s.name || '';
    $('#resTgChannel').value = (s.config && s.config.channel) || '';
    $('#resourceSourceEnabled').checked = !!s.enabled;
    $('#resourceSourceError').textContent = '';
  }
  on('#resourceSourcesBtn', 'click', async () => { await loadResourceSources(); showModal('resourceSourceModal'); });
  on('#resourceSourceResetBtn', 'click', resetResourceSourceForm);
  on('#resourceSourceList', 'click', async e => {
    const btn = e.target.closest('[data-resource-src-act]'); if (!btn) return;
    const id = Number(btn.dataset.id), act = btn.dataset.resourceSrcAct;
    const src = state.resourceSources.find(x => Number(x.id) === id);
    if (act === 'edit') { editResourceSource(id); return; }
    if (act === 'delete') {
      const ok = await uiConfirm({ title: '删除 Telegram 频道', message: `确定删除频道「${src ? src.name : id}」？`, sub: '删除后该频道不再参与资源搜索。', confirmText: '删除频道', danger: true });
      if (!ok) return;
      try { await api(`/api/resource/sources/${id}`, { method: 'DELETE' }); toast('频道已删除'); if (Number($('#resourceSourceId').value) === id) resetResourceSourceForm(); await loadResourceSources(); }
      catch (err) { toast(err.message, true); }
      return;
    }
    if (act === 'test') {
      try { const r = await api(`/api/resource/sources/${id}/test`, { method: 'POST' }); toast(r.message || '连接测试成功'); }
      catch (err) { toast(err.message, true); }
      return;
    }
  });
  on('#resourceSourceSaveBtn', 'click', async () => {
    $('#resourceSourceError').textContent = '';
    const rawChannels = $('#resTgChannel').value.trim();
    const channels = rawChannels.split(/[\s,，;；]+/).map(x => x.trim()).filter(Boolean);
    if (!channels.length) { $('#resourceSourceError').textContent = '请输入 Telegram 频道用户名或链接'; return; }
    const baseName = $('#resourceSourceName').value.trim();
    if (channels.length > 1 && !baseName) { $('#resourceSourceError').textContent = '添加多个频道时请填写名称前缀'; return; }
    try {
      for (const ch of channels) {
        let displayName = baseName || ch.replace(/^@/, '').replace(/^https?:\/\/t\.me\//, '').replace(/\/$/, '');
        if (channels.length > 1) displayName = baseName + ' · ' + ch.replace(/^@/, '').replace(/^https?:\/\/t\.me\//, '').replace(/\/$/, '');
        await api('/api/resource/sources', { method: 'POST', body: { name: displayName, type: 'telegram', enabled: $('#resourceSourceEnabled').checked, config: { channel: ch } } });
      }
      toast(channels.length > 1 ? `已添加 ${channels.length} 个频道` : '频道已添加');
      resetResourceSourceForm();
      await loadResourceSources();
    } catch (err) { $('#resourceSourceError').textContent = err.message; }
  });
  function resourceMediaSummary(it) { return resourceMediaTags(it.media); }
  function renderResourceSearch(res) {
    const box = $('#resourceResults'); if (!box) return;
    const statsEl = $('#resourceSearchStats');
    const stats = res.stats || [];
    if (statsEl) {
      statsEl.innerHTML = `共 ${res.total || 0} 条结果` + (stats.length ? ' · ' + stats.map(s => `${esc(s.sourceName)}: ${s.count || 0}${s.error ? '（失败：' + esc(s.error) + '）' : ''}`).join(' · ') : '');
    }
    const items = res.items || [];
    if (!items.length) {
      box.innerHTML = '<div class="empty-card">未找到对应的夸克分享资源。可尝试更换关键词或启用更多来源。</div>';
      return;
    }
    box.innerHTML = items.map((it, idx) => {
      const sourceNames = (it.sources && it.sources.length ? it.sources.map(x => x.sourceName) : [it.sourceName || '未知来源']).filter(Boolean).join('、');
      const pass = it.passcode ? `<span class="badge">提取码：${esc(it.passcode)}</span>` : '';
      const tags = (it.tags || []).map(t => `<span class="badge">#${esc(t)}</span>`).join('');
      return `<div class="resource-card">
        <div class="job-title">${esc(it.title || '未命名资源')} ${resourceMediaSummary(it)}</div>
        <div class="job-meta">
          <span>📡 ${esc(sourceNames || '未知来源')}</span>
          ${it.publishedAt ? `<span>🕒 ${fmtTime(it.publishedAt)}</span>` : ''}
          ${pass}
          ${tags}
        </div>
        ${it.snippet ? `<div class="resource-snippet">${esc(it.snippet)}</div>` : ''}
        <div class="resource-link-row"><span>🔗</span><a href="${esc(it.shareUrl)}" target="_blank" rel="noopener">${esc(it.shareUrl)}</a></div>
        <div class="job-actions">
          <button class="btn small ghost" type="button" data-resource-act="copy" data-index="${idx}">复制链接</button>
          <button class="btn small primary" type="button" data-resource-act="share" data-index="${idx}">新建追更任务</button>
        </div>
      </div>`;
    }).join('');
  }
  async function copyToClipboard(text) {
    if (navigator.clipboard && window.isSecureContext) { await navigator.clipboard.writeText(text); return; }
    const ta = document.createElement('textarea');
    ta.value = text; ta.style.position = 'fixed'; ta.style.opacity = '0';
    document.body.appendChild(ta); ta.select();
    try { document.execCommand('copy'); } finally { ta.remove(); }
  }
  async function runResourceSearch() {
    const q = $('#resourceQuery').value.trim();
    if (!q) { toast('请输入资源名称', true); return; }
    const btn = $('#resourceSearchBtn'); btn.disabled = true; btn.textContent = '搜索中…';
    $('#resourceResults').innerHTML = '<div class="empty-card">正在聚合搜索多个来源，请稍候…</div>';
    try {
      const sourceId = Number(($('#resourceSourceFilter') && $('#resourceSourceFilter').value) || 0);
      const req = { query: q, limit: 100 };
      if (sourceId > 0) req.sourceIds = [sourceId];
      const inc = ($('#resourceInclude') && $('#resourceInclude').value.trim()) || '';
      const exc = ($('#resourceExclude') && $('#resourceExclude').value.trim()) || '';
      if (inc) req.include = [inc];
      if (exc) req.exclude = [exc];
      if (state.resourceForceRefresh) req.refresh = true;
      const res = await api('/api/resource/search', { method: 'POST', body: req });
      state.resourceForceRefresh = false;
      state.resourceResults = res.items || [];
      renderResourceSearch(res);
    } catch (err) {
      $('#resourceResults').innerHTML = `<div class="empty-card"><span class="error-text">${esc(err.message)}</span></div>`;
    } finally { btn.disabled = false; btn.textContent = '搜索资源'; }
  }
  on('#resourceSearchBtn', 'click', runResourceSearch);
  on('#resourceRefreshBtn', 'click', () => { state.resourceForceRefresh = true; runResourceSearch(); });
  on('#resourceQuery', 'keydown', e => { if (e.key === 'Enter') { e.preventDefault(); runResourceSearch(); } });
  on('#resourceSourceFilter', 'change', () => { state.resourceSourceFilter = Number($('#resourceSourceFilter').value) || 0; if ($('#resourceQuery').value.trim()) runResourceSearch(); });
  on('#resourceResults', 'click', async e => {
    const btn = e.target.closest('[data-resource-act]'); if (!btn) return;
    const it = state.resourceResults[Number(btn.dataset.index)]; if (!it) return;
    if (btn.dataset.resourceAct === 'copy') {
      const link = it.shareUrl + (it.passcode ? `?pwd=${encodeURIComponent(it.passcode)}` : '');
      try { await copyToClipboard(link); toast('分享链接已复制'); } catch (err) { toast('复制失败：' + err.message, true); }
    } else if (btn.dataset.resourceAct === 'share') {
      await openShareModal(null, { name: it.title || '', shareUrl: it.shareUrl, passcode: it.passcode || '' });
    }
  });
  on('#resourceSourceModal', 'change', e => { if (e.target && e.target.id === 'resourceSourceType') updateResourceSourceHint(); });

  // ---------- share modal + TMDB ----------
  async function fillTemplateSelect(selectedId) {
    const sel = $('#shareTemplateId'); if (!sel) return;
    let list = state.templates;
    if (!list.length) { try { list = (await api('/api/templates')) || []; state.templates = list; } catch (_) {} }
    const cur = Number(selectedId) || 0;
    const enabled = list.filter(t => t.enabled === true);
    let opts = '<option value="0">不使用模板</option>' + enabled.map(t => `<option value="${t.id}">${esc(t.name)}${t.builtin ? '（内置）' : ''} · ${esc(mediaTypeZH(t.mediaType))}</option>`).join('');
    if (cur > 0 && !enabled.some(t => t.id === cur)) {
      const disabled = list.find(t => t.id === cur);
      if (disabled) opts += `<option value="${disabled.id}">${esc(disabled.name)}（已停用） · ${esc(mediaTypeZH(disabled.mediaType))}</option>`;
    }
    sel.innerHTML = opts;
    sel.value = String(cur);
    if (sel.value !== String(cur)) sel.value = '0';
    updateTempHint();
  }
  function updateTempHint() {
    const hint = $('#shareTempHint'); if (!hint) return;
    const hasTemp = $('#shareRenameTemplate').value.trim() || $('#shareRenamePattern').value.trim();
    if (hasTemp) hint.textContent = '临时模板生效，已覆盖所选模板（优先级最高）。';
    else hint.textContent = '点击下方标签可快速插入；临时模板优先级最高，留空则使用所选模板。';
    updateReorgHint();
  }
  ['#shareRenamePattern', '#shareRenameTemplate'].forEach(sel => on(sel, 'input', updateTempHint));
  on('#shareTemplateId', 'change', updateTempHint);

  // ---------- split/reorganize (season remap) rules ----------
  const pad2 = n => String(n).padStart(2, '0');
  function reorgRowHtml(r) {
    const v = k => (r && r[k] !== undefined && r[k] !== null) ? r[k] : '';
    return `<div data-reorg-row style="display:flex;flex-wrap:wrap;gap:6px;align-items:center">
      <span class="muted small">原集数</span>
      <input type="number" min="1" step="1" data-reorg-field="fromStart" value="${esc(v('fromStart'))}" placeholder="起" style="width:70px">
      <span>-</span>
      <input type="number" min="1" step="1" data-reorg-field="fromEnd" value="${esc(v('fromEnd'))}" placeholder="止" style="width:70px">
      <span>→ Season</span>
      <input type="number" min="0" step="1" data-reorg-field="toSeason" value="${esc(v('toSeason'))}" placeholder="季" style="width:70px">
      <span>起始集</span>
      <input type="number" min="1" step="1" data-reorg-field="toStart" value="${esc(v('toStart'))}" placeholder="集" style="width:70px">
      <span class="muted small" data-reorg-preview></span>
      <button type="button" class="btn small danger" data-reorg-remove>删除</button>
    </div>`;
  }
  function readReorgRules() {
    return Array.from(document.querySelectorAll('#shareReorgRules [data-reorg-row]')).map(row => {
      const val = k => { const el = row.querySelector(`[data-reorg-field="${k}"]`); return el ? Number(el.value) : 0; };
      return { fromStart: val('fromStart'), fromEnd: val('fromEnd'), toSeason: val('toSeason'), toStart: val('toStart') };
    });
  }
  function updateReorgRow(row) {
    if (!row) return;
    const el = k => row.querySelector(`[data-reorg-field="${k}"]`);
    const raw = k => (el(k) ? el(k).value.trim() : '');
    const out = row.querySelector('[data-reorg-preview]');
    if (!out) return;
    if ([ 'fromStart', 'fromEnd', 'toSeason', 'toStart' ].some(k => raw(k) === '')) {
      out.textContent = '请填写完整区间';
      out.className = 'muted small';
      return;
    }
    const fs = Number(raw('fromStart')), fe = Number(raw('fromEnd')), ts = Number(raw('toSeason')), tp = Number(raw('toStart'));
    if (!Number.isInteger(fs) || !Number.isInteger(fe) || !Number.isInteger(ts) || !Number.isInteger(tp) || fs < 1 || fe < fs || ts < 0 || tp < 1) {
      out.textContent = '区间无效';
      out.className = 'error-text small';
      return;
    }
    const len = fe - fs + 1;
    const toEnd = tp + len - 1;
    out.textContent = `原 ${fs}-${fe}（${len} 集） → Season ${pad2(ts)}，S${pad2(ts)}E${pad2(tp)} - S${pad2(ts)}E${pad2(toEnd)}`;
    out.className = 'muted small';
  }
  function updateReorgHint() {
    const hint = $('#shareReorgHint'); if (!hint) return;
    const enabled = $('#shareReorgEnabled').checked;
    const hasTemplate = $('#shareRenameTemplate').value.trim() || Number($('#shareTemplateId').value || 0) > 0;
    if (!enabled) { hint.textContent = ''; return; }
    hint.textContent = hasTemplate
      ? '命中规则的文件使用模板中的 {season}/{episode} 生成新季集；模板写死季集时不会变化。'
      : '未选择模板，将自动使用 {title}.S{season:02}E{episode:02}.{ext} 命名。';
  }
  function renderReorgRules(rules) {
    const box = $('#shareReorgRules'); if (!box) return;
    const list = Array.isArray(rules) ? rules : [];
    box.innerHTML = list.length ? list.map(reorgRowHtml).join('') : '<div class="muted small" data-reorg-empty>暂无规则，点击下方“添加规则”。</div>';
    box.querySelectorAll('[data-reorg-row]').forEach(updateReorgRow);
    updateReorgHint();
  }
  function addReorgRow(rule) {
    const box = $('#shareReorgRules'); if (!box) return;
    const empty = box.querySelector('[data-reorg-empty]'); if (empty) empty.remove();
    box.insertAdjacentHTML('beforeend', reorgRowHtml(rule || {}));
    updateReorgRow(box.lastElementChild);
  }
  on('#shareReorgAddBtn', 'click', () => addReorgRow({}));
  on('#shareReorgRules', 'click', e => {
    const btn = e.target.closest('[data-reorg-remove]'); if (!btn) return;
    const row = btn.closest('[data-reorg-row]'); if (row) row.remove();
    const box = $('#shareReorgRules');
    if (box && !box.querySelector('[data-reorg-row]')) box.innerHTML = '<div class="muted small" data-reorg-empty>暂无规则，点击下方“添加规则”。</div>';
  });
  on('#shareReorgRules', 'input', e => {
    const row = e.target.closest('[data-reorg-row]'); if (row) updateReorgRow(row);
  });
  on('#shareReorgEnabled', 'change', () => {
    if ($('#shareReorgEnabled').checked && !document.querySelector('#shareReorgRules [data-reorg-row]')) addReorgRow({});
    updateReorgHint();
  });

  function updateTitleSourceHint() {
    const hint = $('#shareTitleSourceHint'); if (!hint) return;
    const s = state.tmdb && state.tmdb.selected;
    if (s && s.title) {
      hint.textContent = `当前重命名标题：${s.title}（来源：TMDB，覆盖任务名称）`;
      return;
    }
    const name = ($('#shareName') && $('#shareName').value.trim()) || '';
    hint.textContent = name ? `当前重命名标题：${name}（来源：任务名称）` : '当前重命名标题：使用任务名称（任务名称为空时回退文件名/目录识别）';
  }
  function renderTmdbSelected() {
    const box = $('#tmdbSelected'); const s = state.tmdb && state.tmdb.selected;
    const searchArea = $('#tmdbSearchArea');
    if (!s) {
      box.classList.add('hidden'); box.innerHTML = '';
      if (searchArea) searchArea.classList.remove('hidden');
      updateTitleSourceHint();
      return;
    }
    if (searchArea && !(state.tmdb && state.tmdb.showSearch)) searchArea.classList.add('hidden');
    else if (searchArea) searchArea.classList.remove('hidden');
    box.classList.remove('hidden');
    const seasons = s.seasons || [];
    const seasonText = s.mediaType === 'tv' && seasons.length
      ? '共 ' + seasons.length + ' 季：' + seasons.map(x => 'S' + String(x.seasonNumber).padStart(2, '0') + '(' + x.episodeCount + '集)').join('、')
      : (s.mediaType === 'tv' ? '未获取到季信息' : '');
    box.innerHTML = `${s.posterPath ? `<img src="${posterUrl(s.posterPath)}">` : '<div style="width:74px;height:111px;background:#e8eef5;border-radius:6px;display:flex;align-items:center;justify-content:center">' + (s.mediaType === 'movie' ? '🎬' : '📺') + '</div>'}
      <div style="flex:1;min-width:0">
        <div><b>${esc(s.title)}</b> ${s.year ? '(' + s.year + ')' : ''} <span class="badge">${s.mediaType === 'tv' ? '剧集' : '电影'}</span></div>
        <div class="muted small">${esc(s.originalTitle || '')}</div>
        <div class="muted small">TMDB ID: ${s.id}${s.mediaType === 'tv' ? ' · ' + esc(seasonText) : ''}</div>
        <div class="muted small">目录编号 N 会匹配 TMDB 第 N 季集数</div>
        <div class="row" style="margin-top:6px"><button type="button" class="btn small ghost" id="tmdbChangeBtn">更换 / 重新搜索</button><button type="button" class="btn small ghost" id="tmdbClearSelectedBtn">清除选择</button></div>
      </div>`;
    updateTitleSourceHint();
  }
  on('#tmdbSelected', 'click', e => {
    if (e.target.closest('#tmdbChangeBtn')) { state.tmdb.showSearch = true; $('#tmdbSearchArea').classList.remove('hidden'); }
    if (e.target.closest('#tmdbClearSelectedBtn')) resetTmdb();
  });
  function resetTmdb() {
    state.tmdb = { selected: null, seasons: [], results: [], showSearch: true };
    $('#tmdbResults').innerHTML = '';
    const box = $('#tmdbSelected'); box.classList.add('hidden'); box.innerHTML = '';
    $('#tmdbSearchArea').classList.remove('hidden');
    updateTitleSourceHint();
  }
  function initTmdbFromTask(t) {
    state.tmdb = { selected: null, seasons: [], results: [], showSearch: false };
    const resultsEl = $('#tmdbResults');
    if (resultsEl) resultsEl.innerHTML = '';
    if (t && t.tmdbId) {
      state.tmdb.selected = {
        id: t.tmdbId, mediaType: t.tmdbMediaType, title: t.tmdbTitle || '', originalTitle: t.tmdbOriginalTitle || '',
        year: t.tmdbYear || 0, posterPath: t.tmdbPosterPath || '', seasons: t.tmdbSeasons || [],
      };
    }
    renderTmdbSelected();
    updateTitleSourceHint();
  }
  async function selectTmdb(r) {
    state.tmdb.selected = { id: r.id, mediaType: r.mediaType, title: r.title, originalTitle: r.originalTitle || '', year: r.year || 0, posterPath: r.posterPath || '', seasons: [] };
    state.tmdb.seasons = [];
    state.tmdb.showSearch = false;
    const nameEl = $('#shareName');
    if (nameEl && (!nameEl.value.trim() || nameEl.value === state.nameSuggested)) {
      nameEl.value = r.title || '';
      state.nameSuggested = nameEl.value;
    }
    renderTmdbSelected();
    if (r.mediaType === 'tv') {
      try {
        const seasons = await api(`/api/tmdb/tv/${r.id}/seasons`);
        state.tmdb.selected.seasons = seasons || [];
        state.tmdb.seasons = seasons || [];
        renderTmdbSelected();
      } catch (err) { toast('读取季列表失败：' + err.message, true); }
    }
  }
  on('#tmdbSearchBtn', 'click', async () => {
    const q = $('#tmdbQuery').value.trim(); if (!q) { toast('请输入搜索关键词', true); return; }
    const year = $('#tmdbYear').value.trim();
    try {
      $('#tmdbResults').innerHTML = '<span class="muted small">搜索中…</span>';
      const res = await api(`/api/tmdb/search?q=${encodeURIComponent(q)}${year ? '&year=' + encodeURIComponent(year) : ''}`);
      state.tmdb.results = res || [];
      $('#tmdbResults').innerHTML = state.tmdb.results.map(r => `<div class="tmdb-item" data-tmdb-id="${r.id}" data-tmdb-type="${r.mediaType}">
        ${r.posterPath ? `<img loading="lazy" src="${posterUrl(r.posterPath)}">` : '<div style="aspect-ratio:2/3;background:#e8eef5;border-radius:6px;display:flex;align-items:center;justify-content:center">' + (r.mediaType === 'movie' ? '🎬' : '📺') + '</div>'}
        <div class="t-title">${esc(r.title)}</div>
        <div class="t-sub">${esc(r.originalTitle || '')} ${r.year ? '· ' + r.year : ''} · ${r.mediaType === 'tv' ? '剧集' : '电影'}</div>
      </div>`).join('') || '<span class="muted small">没有结果</span>';
    } catch (err) { $('#tmdbResults').innerHTML = ''; toast(err.message, true); }
  });
  on('#tmdbResults', 'click', e => {
    const el = e.target.closest('[data-tmdb-id]'); if (!el) return;
    const id = Number(el.dataset.tmdbId), type = el.dataset.tmdbType;
    const r = (state.tmdb.results || []).find(x => x.id === id && x.mediaType === type); if (!r) return;
    selectTmdb(r);
  });
  on('#tmdbClearBtn', 'click', resetTmdb);

  function toggleShareMode() {
    let mode = $('#shareTriggerMode').value;
    if (mode !== 'cron') mode = 'interval';
    $('#shareTriggerMode').value = mode;
    const cron = mode === 'cron';
    $$('#shareModeSeg [data-share-mode]').forEach(b => b.classList.toggle('active', b.dataset.shareMode === mode));
    $('#shareIntervalField').classList.toggle('hidden', cron);
    $('#shareCronField').classList.toggle('hidden', !cron);
    const hint = $('#shareGlobalHint');
    if (hint) hint.textContent = cron ? '当前使用任务自身的 cron 表达式调度。' : '';
    if (cron) setTimeout(() => { const el = $('#shareCron'); if (el) el.focus(); }, 0);
  }
  on('#shareTriggerMode', 'change', toggleShareMode);
  on('#shareModeSeg', 'click', e => {
    const btn = e.target.closest('[data-share-mode]'); if (!btn) return;
    $('#shareTriggerMode').value = btn.dataset.shareMode;
    toggleShareMode();
  });
  function updateIgnoreExtHint() {
    const hint = $('#shareIgnoreHint'); if (!hint) return;
    const checked = $('#shareIgnoreExtension').checked;
    hint.textContent = checked
      ? '当前规则：质量 → 字节（跳过扩展名）→ 全部相同随机保留一个。'
      : '当前规则：质量 → 字节 → 扩展名 → 全部相同随机保留一个。';
  }
  on('#shareIgnoreExtension', 'change', updateIgnoreExtHint);
  on('#shareName', 'input', updateTitleSourceHint);
  on('#shareCron', 'input', () => { $('#shareCronErr').textContent = ''; });

  async function fillShareQuarkAccounts(selectedId) {
    const sel = $('#shareQuarkAccount'); if (!sel) return;
    const hint = $('#shareQuarkAccountHint');
    let list = [];
    try { list = (await api('/api/accounts?scope=local')) || []; } catch (_) {}
    if (!list.length) {
      sel.innerHTML = '<option value="0">尚未添加工作台本地夸克账号</option>';
      sel.value = '0'; sel.disabled = true;
      if (hint) hint.textContent = '请先到「账号管理」添加本地夸克账号后再创建追更任务。';
      return;
    }
    sel.disabled = false;
    if (hint) hint.textContent = '默认账号带 ⭐ 标记；保存后任务绑定所选账号，切换默认不影响已有任务。';
    sel.innerHTML = list.map(a => `<option value="${a.id}">${a.isDefault ? '⭐ 默认 · ' : ''}${esc(a.name)}${a.status === 'error' ? '（Cookie 失效）' : (a.status === 'unreachable' ? '（连接异常）' : '')}</option>`).join('');
    const fallback = (list.find(a => a.isDefault) || list[0]).id;
    const want = Number(selectedId) > 0 ? Number(selectedId) : fallback;
    sel.value = String(want);
    if (sel.value !== String(want)) sel.value = String(fallback);
  }
  async function openShareModal(t, preset) {
    const pre = preset || {};
    $('#shareModalTitle').textContent = t ? '编辑追更任务' : '新建追更任务';
    $('#shareId').value = t ? t.id : '';
    state.nameSuggested = '';
    $('#shareName').value = t ? t.name : (pre.name || '');
    $('#shareUrl').value = t ? t.shareUrl : (pre.shareUrl || '');
    $('#sharePasscode').value = t ? (t.passcode || '') : (pre.passcode || '');
    $('#shareInterval').value = t ? t.intervalMinutes : 30;
    let initMode = t && t.triggerMode ? t.triggerMode : 'interval';
    let initCron = t ? (t.cron || '') : DEFAULT_CRON;
    if (initMode === 'global') {
      if (initCron) initMode = 'cron';
      else if (state.globalCron) { initMode = 'cron'; initCron = state.globalCron; }
      else initMode = 'interval';
    }
    if (initMode !== 'cron') initMode = 'interval';
    $('#shareTriggerMode').value = initMode;
    $('#shareCron').value = initCron;
    $('#shareCronErr').textContent = '';
    toggleShareMode();
    $('#shareIgnoreExtension').checked = t ? t.ignoreExtension !== false : true;
    $('#shareIgnoreYear').checked = t ? !!t.ignoreYear : false;
    const reorgCfg = (t && t.reorg) || { enabled: false, rules: [] };
    $('#shareReorgEnabled').checked = !!reorgCfg.enabled;
    renderReorgRules(reorgCfg.rules || []);
    updateIgnoreExtHint();
    $('#shareSavePath').value = t ? t.savePath : '';
    $('#shareExtensions').value = t ? t.extensions : state.defaultExts;
    $('#shareRenamePattern').value = t ? (t.renamePattern || '') : '';
    $('#shareRenameTemplate').value = t ? (t.renameTemplate || '') : '';
    $('#shareMaxUpdateDays').value = t ? (t.maxUpdateDays || 10) : 10;
    $('#shareEnabled').checked = t ? t.enabled : true;
    $('#shareFormError').textContent = '';
    $('#tmdbQuery').value = t ? (t.tmdbTitle || t.name || '') : (pre.name || '');
    $('#tmdbYear').value = '';
    state.nameSuggested = '';
    initTagPanels();
    fillTemplateSelect(t ? t.templateId : 0);
    updateTempHint();
    initTmdbFromTask(t);
    updateTitleSourceHint();
    initPicker(t ? t.shareUrl : (pre.shareUrl || ''), t ? (t.passcode || '') : (pre.passcode || ''), t ? t.selectedItems : [], currentShareAccountId());
    renderPickSummary();
    await fillShareQuarkAccounts(t ? t.quarkAccountId : 0);
    showModal('shareModal');
    if (t && t.shareUrl) loadPickerRoot();
  }
  on('#shareForm', 'submit', async e => {
    e.preventDefault();
    const id = $('#shareId').value;
    const p = state.picker || { selected: new Map() };
    const s = state.tmdb && state.tmdb.selected;
    const selectedItems = Array.from(p.selected.values()).map(it => {
      const o = { fid: it.fid, path: it.path, name: it.name, isDir: !!it.isDir };
      if (it.isDir && it.number !== null && it.number !== undefined) o.number = Number(it.number);
      return o;
    });
    if (selectedItems.length && state.picker && state.picker.root.length) {
      const nums = selectedItems.filter(x => x.isDir && x.number !== undefined).map(x => x.number);
      const dup = nums.find((n, i) => nums.indexOf(n) !== i);
      if (dup !== undefined) { $('#shareFormError').textContent = `目录编号 ${dup} 重复（编号目录会平铺到同一层，必须全局唯一）`; return; }
    }
    const quarkAccountId = Number($('#shareQuarkAccount').value) || 0;
    if (!quarkAccountId) { $('#shareFormError').textContent = '请先在工作台「账号管理」添加本地夸克账号'; return; }
    const triggerMode = $('#shareTriggerMode').value;
    const cronVal = triggerMode === 'cron' ? $('#shareCron').value.trim() : '';
    if (triggerMode === 'cron' && !cronVal) {
      $('#shareCronErr').textContent = '请填写定时表达式';
      $('#shareFormError').textContent = '请填写定时表达式';
      return;
    }
    $('#shareCronErr').textContent = '';
    const reorgRules = readReorgRules();
    if ($('#shareReorgEnabled').checked && !reorgRules.length) {
      $('#shareFormError').textContent = '启用拆分重组时请至少添加一条规则';
      return;
    }
    const payload = {
      name: $('#shareName').value, shareUrl: $('#shareUrl').value, passcode: $('#sharePasscode').value,
      savePath: $('#shareSavePath').value, extensions: $('#shareExtensions').value,
      intervalMinutes: Math.max(1, Math.floor(Number($('#shareInterval').value)) || 30),
      triggerMode: triggerMode,
      cron: cronVal,
      ignoreExtension: $('#shareIgnoreExtension').checked,
      ignoreYear: $('#shareIgnoreYear').checked,
      maxUpdateDays: Math.max(1, Math.floor(Number($('#shareMaxUpdateDays').value)) || 10),
      enabled: $('#shareEnabled').checked, renamePattern: $('#shareRenamePattern').value, renameTemplate: $('#shareRenameTemplate').value,
      selectedItems, templateId: Number($('#shareTemplateId').value) || 0,
      quarkAccountId: quarkAccountId,
      transferJobId: 0, transferNodeId: 0,
      reorg: { enabled: $('#shareReorgEnabled').checked, rules: reorgRules },
    };
    if (s) {
      Object.assign(payload, {
        tmdbId: s.id, tmdbMediaType: s.mediaType, tmdbTitle: s.title, tmdbOriginalTitle: s.originalTitle,
        tmdbYear: s.year, tmdbPosterPath: s.posterPath, tmdbSeasons: s.seasons || [],
      });
    }
    try {
      if (id) await api(`/api/shares/${id}`, { method: 'PUT', body: payload });
      else await api('/api/shares', { method: 'POST', body: payload });
      hideModal('shareModal'); toast(id ? '追更任务已保存' : '追更任务已保存，首次检查已自动开始'); loadShares();
    } catch (err) {
      $('#shareFormError').textContent = err.message;
      if (/cron|定时/i.test(err.message || '')) $('#shareCronErr').textContent = err.message;
    }
  });

  // ---------- snapshots ----------
  async function openSnapshot(id) {
    try {
      const snap = await api(`/api/snapshots/${id}`);
      state.snapshot = snap;
      const d = snap.data || {}; const tm = d.tmdb || {}; const p = d.progress || {};
      $('#snapshotTitle').textContent = `追更完成快照 · ${snap.taskName}`;
      const items = (d.selectedItems || []).map(it => `<span class="share-chip">${it.isDir ? '📁 ' : '🎬 '}${esc(it.path)}${it.number !== undefined && it.number !== null ? ' → Season ' + it.number : ''}</span>`).join('') || '<span class="muted small">全部内容</span>';
      const seasons = (tm.seasons || []).map(s => `S${String(s.seasonNumber).padStart(2, '0')} (${s.episodeCount}集)`).join('、');
      const files = (d.files || []).map(f => `<tr><td>S${String(f.season || 0).padStart(2, '0')}E${String(f.episode || 0).padStart(2, '0')}</td><td>${esc(f.fileName || '')}</td><td>${esc(f.savedName || '')}</td><td>${esc(f.targetPath || '')}</td><td class="num">${fmtBytes(f.size || 0)}</td><td>${fmtTime(f.savedAt)}</td></tr>`).join('');
      $('#snapshotBody').innerHTML = `
        <div class="card" style="margin-bottom:10px">
          <div class="muted small">完成时间：${fmtTime(snap.completedAt)} · ${snap.completionType === 'manual' ? '手动完成' : '自动完成'} · 清理状态：${esc(archiveCleanupText(d))}</div>
          <div style="margin-top:6px"><b>${esc(tm.title || snap.taskName || '')}</b> ${tm.year ? '(' + tm.year + ')' : ''} · ${tm.mediaType === 'tv' ? '剧集' : (tm.mediaType === 'movie' ? '电影' : '未匹配 TMDB')} ${seasons ? '· ' + esc(seasons) : ''}</div>
          <div class="muted small">保存目录：${esc(d.savePath || '')} · 分享：${esc(d.shareUrl || '')}</div>
          <div style="margin-top:6px"><b>${esc(p.label || '')}</b></div>
          <div class="share-chips">${items}</div>
        </div>
        <div class="table-wrap"><table><thead><tr><th>季/集</th><th>原文件名</th><th>新文件名</th><th>目标路径</th><th>大小</th><th>转存时间</th></tr></thead><tbody>${files || '<tr><td colspan="6" class="muted">无文件记录</td></tr>'}</tbody></table></div>`;
      showModal('snapshotModal');
    } catch (err) { toast(err.message, true); }
  }
  on('#snapshotExportBtn', 'click', () => {
    if (!state.snapshot) return;
    const blob = new Blob([JSON.stringify(state.snapshot, null, 2)], { type: 'application/json' });
    const a = document.createElement('a'); a.href = URL.createObjectURL(blob);
    a.download = `follow-snapshot-${state.snapshot.id}.json`; a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
  });

  // ---------- duplicate priority ----------
  const PRIORITY_LABELS = {
    resolution: '分辨率', hdr: 'HDR', bitdepth: '位深', source: '片源',
    video_codec: '视频编码', fps: '帧率', audio: '音频编码', audio_channels: '音频声道',
    edition: '版本', customization: '修正标记', release_group: '发布组',
  };
  const PRIORITY_DESCS = {
    resolution: '8K > 4K > 1440p > 1080p > 720p > 480p > 360p',
    hdr: '杜比视界 > HDR Vivid > HDR10+ > HDR10 > HDR/HLG > SDR',
    bitdepth: '12bit > 10bit > 8bit',
    source: 'REMUX > BluRay > WEB-DL > WEBRip > HDTV > DVDRip/HDRip',
    video_codec: 'HEVC/x265 > AV1 > AVC/x264 > VP9 > MPEG2/XviD',
    fps: '120 / 60 / 50 / 30 / 25 / 24 fps',
    audio: 'TrueHD/Atmos > DTS-HD MA > DTS > DDP/EAC3/AC3 > AAC > MP3',
    audio_channels: '7.1 > 6.1 > 5.1 > 2.0 > 1.0/Mono',
    edition: 'IMAX > EXTENDED > UNRATED > REMASTERED > THEATRICAL',
    customization: 'REPACK > PROPER > REMASTERED > INTERNAL > COMPLETE',
    release_group: '按配置的发布组顺序；未配置时跳过',
  };
  function clonePriority(v) { return JSON.parse(JSON.stringify(v)); }
  function setPriorityDirty(v) {
    state.priorityDirty = !!v;
    const el = $('#priorityDirty'); if (el) el.classList.toggle('hidden', !v);
  }
  async function loadPriority() {
    try {
      const res = await api('/api/dedupe-priority');
      state.priority = { config: res.config, defaults: res.defaults, labels: res.labels || PRIORITY_LABELS };
      setPriorityDirty(false);
      renderPriority();
    } catch (err) { toast(err.message, true); }
  }
  function priorityTagHtml(text, idx, attrs, moveAttrs) {
    return `<span class="prio-tag" draggable="true" ${attrs}>
      <span class="drag-handle" title="拖拽换位">⋮⋮</span>
      <span class="prio-rank">${idx + 1}</span>
      <span class="prio-text" title="${esc(text)}">${esc(text)}</span>
      <button type="button" class="prio-mini" draggable="false" ${moveAttrs('up')} title="前移">‹</button>
      <button type="button" class="prio-mini" draggable="false" ${moveAttrs('down')} title="后移">›</button>
      <button type="button" class="prio-mini" draggable="false" ${moveAttrs('edit')} title="编辑别名">✎</button>
      <button type="button" class="prio-mini danger" draggable="false" ${moveAttrs('del')} title="删除">×</button>
    </span>`;
  }
  function renderPriority() {
    const p = state.priority; if (!p || !p.config) return;
    const cfg = p.config;
    const labels = { ...PRIORITY_LABELS, ...(p.labels || {}) };
    const box = $('#priorityQuality');
    if (box) {
      box.innerHTML = cfg.quality.order.map((key, si) => {
        const tags = cfg.quality.groups[key] || [];
        const tagHtml = tags.map((tag, ti) => priorityTagHtml(tag, ti,
          `data-tag-key="${key}" data-tag-index="${ti}"`,
          (act) => `data-prio-tag-act="${act}" data-key="${key}" data-index="${ti}"`
        )).join('') || '<span class="muted small">该小类暂未配置标签（比较时跳过）</span>';
        return `<div class="quality-group" draggable="true" data-subcat-key="${key}" data-subcat-index="${si}">
          <div class="qg-head">
            <span class="drag-handle" title="拖拽调整小类顺序">⋮⋮</span>
            <span class="qg-index">${si + 1}</span>
            <b>${esc(labels[key] || key)}</b>
            <span class="muted small qg-desc">${esc(PRIORITY_DESCS[key] || '')}</span>
            <span class="qg-moves">
              <button type="button" class="prio-mini" draggable="false" data-prio-subcat-move="up" data-key="${key}" ${si === 0 ? 'disabled' : ''} title="上移">↑</button>
              <button type="button" class="prio-mini" draggable="false" data-prio-subcat-move="down" data-key="${key}" ${si === cfg.quality.order.length - 1 ? 'disabled' : ''} title="下移">↓</button>
            </span>
          </div>
          <div class="priority-tags qg-tags">${tagHtml}</div>
          <div class="input-row qg-add">
            <input id="prioInput-${key}" placeholder="添加标签（别名用 / 分隔，如 4K/2160p/UHD）">
            <button type="button" class="btn ghost small" data-prio-tag-add="${key}">添加标签</button>
          </div>
        </div>`;
      }).join('');
    }
    $$('#priorityByteOrder [data-byte-order]').forEach(b => b.classList.toggle('active', b.dataset.byteOrder === cfg.byteOrder));
    const extBox = $('#priorityExtensions');
    if (extBox) {
      extBox.innerHTML = (cfg.extensions || []).map((ext, i) => priorityTagHtml(ext, i,
        `data-ext-index="${i}"`,
        (act) => `data-prio-ext-act="${act}" data-index="${i}"`
      )).join('') || '<span class="muted small">暂无扩展名标签（比较时跳过）</span>';
    }
    setPriorityDirty(state.priorityDirty);
  }
  function priorityMarkDirty() { setPriorityDirty(true); }
  function movePriorityItem(arr, from, to) {
    if (from === to || from < 0 || to < 0 || from >= arr.length || to >= arr.length) return false;
    const [item] = arr.splice(from, 1);
    arr.splice(to, 0, item);
    return true;
  }
  on('#priorityByteOrder', 'click', e => {
    const btn = e.target.closest('[data-byte-order]'); if (!btn || !state.priority) return;
    if (state.priority.config.byteOrder !== btn.dataset.byteOrder) {
      state.priority.config.byteOrder = btn.dataset.byteOrder;
      priorityMarkDirty(); renderPriority();
    }
  });
  on('#priorityQuality', 'click', async e => {
    if (!state.priority) return;
    const cfg = state.priority.config;
    const sub = e.target.closest('[data-prio-subcat-move]');
    if (sub) {
      const key = sub.dataset.key, dir = sub.dataset.prioSubcatMove === 'up' ? -1 : 1;
      const i = cfg.quality.order.indexOf(key);
      if (movePriorityItem(cfg.quality.order, i, i + dir)) { priorityMarkDirty(); renderPriority(); }
      return;
    }
    const add = e.target.closest('[data-prio-tag-add]');
    if (add) {
      const key = add.dataset.prioTagAdd;
      const input = $('#prioInput-' + key); if (!input) return;
      const val = input.value.trim(); if (!val) { toast('请输入标签文本', true); return; }
      cfg.quality.groups[key] = cfg.quality.groups[key] || [];
      if (cfg.quality.groups[key].includes(val)) { toast('该标签已存在', true); return; }
      cfg.quality.groups[key].push(val);
      input.value = '';
      priorityMarkDirty(); renderPriority();
      return;
    }
    const tagBtn = e.target.closest('[data-prio-tag-act]'); if (!tagBtn) return;
    const key = tagBtn.dataset.key, idx = Number(tagBtn.dataset.index), act = tagBtn.dataset.prioTagAct;
    const tags = cfg.quality.groups[key] || [];
    if (act === 'up' || act === 'down') {
      const to = idx + (act === 'up' ? -1 : 1);
      if (movePriorityItem(tags, idx, to)) { cfg.quality.groups[key] = tags; priorityMarkDirty(); renderPriority(); }
    } else if (act === 'del') {
      if (!(await uiConfirm({ title: '删除质量标签', message: `确定删除标签「${tags[idx]}」？`, confirmText: '删除标签', danger: true }))) return;
      tags.splice(idx, 1); cfg.quality.groups[key] = tags; priorityMarkDirty(); renderPriority();
    } else if (act === 'edit') {
      openPriorityTagModal('quality', key, idx, tags[idx] || '');
    }
  });
  on('#priorityExtensions', 'click', async e => {
    if (!state.priority) return;
    const cfg = state.priority.config;
    const btn = e.target.closest('[data-prio-ext-act]'); if (!btn) return;
    const idx = Number(btn.dataset.index), act = btn.dataset.prioExtAct;
    if (act === 'up' || act === 'down') {
      const to = idx + (act === 'up' ? -1 : 1);
      if (movePriorityItem(cfg.extensions, idx, to)) { priorityMarkDirty(); renderPriority(); }
    } else if (act === 'del') {
      if (!(await uiConfirm({ title: '删除扩展名标签', message: `确定删除扩展名标签「${cfg.extensions[idx]}」？`, confirmText: '删除标签', danger: true }))) return;
      cfg.extensions.splice(idx, 1); priorityMarkDirty(); renderPriority();
    } else if (act === 'edit') {
      openPriorityTagModal('ext', '', idx, cfg.extensions[idx] || '');
    }
  });
  on('#priorityExtAddBtn', 'click', () => {
    if (!state.priority) return;
    const input = $('#priorityExtInput'); if (!input) return;
    const ext = input.value.trim().toLowerCase().replace(/^\./, '');
    if (!ext) { toast('请输入扩展名', true); return; }
    if (!/^[a-z0-9][a-z0-9_+-]*$/.test(ext)) { toast('非法扩展名标签', true); return; }
    if (state.priority.config.extensions.includes(ext)) { toast('该扩展名已存在', true); return; }
    state.priority.config.extensions.push(ext);
    input.value = '';
    priorityMarkDirty(); renderPriority();
  });
  function openPriorityTagModal(kind, key, idx, value) {
    $('#priorityTagTitle').textContent = kind === 'ext' ? '编辑扩展名标签' : '编辑质量标签';
    $('#priorityTagKind').value = kind;
    $('#priorityTagKey').value = key;
    $('#priorityTagIndex').value = String(idx);
    $('#priorityTagInput').value = value || '';
    $('#priorityTagInput').placeholder = kind === 'ext' ? '例如：mp4' : '例如：4K/2160p/UHD';
    $('#priorityTagError').textContent = '';
    showModal('priorityTagModal');
    setTimeout(() => { const el = $('#priorityTagInput'); if (el) { el.focus(); el.select(); } }, 0);
  }
  on('#priorityTagForm', 'submit', e => {
    e.preventDefault();
    if (!state.priority) return;
    const kind = $('#priorityTagKind').value, key = $('#priorityTagKey').value, idx = Number($('#priorityTagIndex').value);
    let val = $('#priorityTagInput').value.trim();
    if (!val) { $('#priorityTagError').textContent = '标签文本不能为空'; return; }
    if (kind === 'ext') {
      val = val.toLowerCase().replace(/^\./, '');
      if (!/^[a-z0-9][a-z0-9_+-]*$/.test(val)) { $('#priorityTagError').textContent = '非法扩展名标签'; return; }
      if (state.priority.config.extensions.some((x, i) => x === val && i !== idx)) { $('#priorityTagError').textContent = '扩展名标签重复'; return; }
      state.priority.config.extensions[idx] = val;
    } else {
      const tags = state.priority.config.quality.groups[key] || [];
      tags[idx] = val;
      state.priority.config.quality.groups[key] = tags;
    }
    hideModal('priorityTagModal');
    priorityMarkDirty(); renderPriority();
  });
  on('#priorityResetQualityBtn', 'click', () => {
    if (!state.priority) return;
    state.priority.config.quality = clonePriority(state.priority.defaults.quality);
    priorityMarkDirty(); renderPriority();
  });
  on('#priorityResetExtBtn', 'click', () => {
    if (!state.priority) return;
    state.priority.config.extensions = [...state.priority.defaults.extensions];
    priorityMarkDirty(); renderPriority();
  });
  on('#prioritySaveBtn', 'click', async () => {
    if (!state.priority) return;
    try {
      const res = await api('/api/dedupe-priority', { method: 'PUT', body: state.priority.config });
      state.priority.config = res.config;
      setPriorityDirty(false); renderPriority();
      toast('重复优先级已保存，后续扫描生效');
    } catch (err) { toast(err.message, true); }
  });
  on('#priorityResetBtn', 'click', async () => {
    if (!(await uiConfirm({ title: '恢复默认重复优先级', message: '确定恢复默认重复优先级配置？', sub: '当前自定义的小类顺序、标签与扩展名顺序将被默认配置覆盖。', confirmText: '恢复默认' }))) return;
    try {
      const res = await api('/api/dedupe-priority/reset', { method: 'POST', body: {} });
      state.priority.config = res.config;
      setPriorityDirty(false); renderPriority();
      toast('已恢复默认重复优先级');
    } catch (err) { toast(err.message, true); }
  });
  // Drag & drop reorder for subcategories and tags (desktop); arrow buttons cover touch/keyboard.
  function pDragStart(e) {
    if (!state.priority) return;
    if (e.target.closest('button,input')) return;
    const tag = e.target.closest('.prio-tag');
    let drag = null;
    if (tag) {
      if (tag.closest('#priorityExtensions')) drag = { type: 'ext', index: Number(tag.dataset.extIndex) };
      else drag = { type: 'tag', key: tag.dataset.tagKey, index: Number(tag.dataset.tagIndex) };
      e.target.classList.add('dragging');
    } else {
      const grp = e.target.closest('.quality-group'); if (!grp) return;
      drag = { type: 'subcat', index: Number(grp.dataset.subcatIndex) };
      grp.classList.add('dragging');
    }
    state.priorityDrag = drag;
    try { e.dataTransfer.effectAllowed = 'move'; e.dataTransfer.setData('text/plain', drag.type); } catch (_) {}
  }
  function pDragOver(e) {
    if (!state.priorityDrag) return;
    const el = e.target.closest('.prio-tag,.quality-group');
    if (el) { e.preventDefault(); try { e.dataTransfer.dropEffect = 'move'; } catch (_) {} }
  }
  function pDrop(e) {
    const drag = state.priorityDrag; if (!drag || !state.priority) return;
    e.preventDefault();
    const cfg = state.priority.config;
    let changed = false;
    if (drag.type === 'subcat') {
      const tgt = e.target.closest('.quality-group'); if (tgt) {
        const to = Number(tgt.dataset.subcatIndex);
        changed = movePriorityItem(cfg.quality.order, drag.index, to);
      }
    } else if (drag.type === 'tag') {
      const tgt = e.target.closest('.prio-tag');
      if (tgt && tgt.dataset.tagKey === drag.key) {
        const tags = cfg.quality.groups[drag.key] || [];
        const to = Number(tgt.dataset.tagIndex);
        changed = movePriorityItem(tags, drag.index, to);
        cfg.quality.groups[drag.key] = tags;
      }
    } else if (drag.type === 'ext') {
      const tgt = e.target.closest('.prio-tag');
      if (tgt && tgt.dataset.extIndex !== undefined) {
        changed = movePriorityItem(cfg.extensions, drag.index, Number(tgt.dataset.extIndex));
      }
    }
    state.priorityDrag = null;
    if (changed) { priorityMarkDirty(); renderPriority(); }
  }
  function pDragEnd() { state.priorityDrag = null; $$('.dragging').forEach(x => x.classList.remove('dragging')); }
  ['#priorityQuality', '#priorityExtensions'].forEach(sel => {
    const el = $(sel); if (!el) return;
    el.addEventListener('dragstart', pDragStart);
    el.addEventListener('dragover', pDragOver);
    el.addEventListener('drop', pDrop);
    el.addEventListener('dragend', pDragEnd);
  });

  // ---------- settings ----------
  function parseProxy(raw) {
    try { const u = new URL(raw); let user = '', pass = ''; if (u.username) { user = decodeURIComponent(u.username); pass = u.password ? decodeURIComponent(u.password) : ''; } return { proto: u.protocol.replace(':', '').toUpperCase(), host: u.hostname, port: u.port, user, pass }; }
    catch (_) { return { proto: '', host: '', port: '', user: '', pass: '' }; }
  }
  function buildProxy() {
    const proto = $('#proxyProto').value, host = $('#proxyHost').value.trim();
    if (!proto || !host) return '';
    const port = $('#proxyPort').value.trim(), user = $('#proxyUser').value, pass = $('#proxyPass').value;
    const auth = user ? encodeURIComponent(user) + (pass ? ':' + encodeURIComponent(pass) : '') + '@' : '';
    return `${proto.toLowerCase()}://${auth}${host}${port ? ':' + port : ''}`;
  }
  async function loadSettings() {
    try {
      const s = await api('/api/settings'); state.defaultExts = s.defaultExts || state.defaultExts;
      state.globalCron = s.globalCron || '';
      state.washBytes = s.washBytes || 4096;
      const gc = $('#globalCron'); if (gc) gc.value = state.globalCron;
      const wb = $('#washBytes'); if (wb) wb.value = state.washBytes;
      const wsh = $('#washSyncHint'); if (wsh) wsh.textContent = '保存后会同步到所有已启用的传输节点；节点离线时会在下方提示。';
      $('#tmdbApiKey').value = s.tmdbApiKey || '';
      $('#tmdbApiBase').value = s.tmdbApiBase || '';
      $('#tmdbImageBase').value = s.tmdbImageBase || '';
      const pc = s.proxy || { url: s.metaProxy || '', useForTMDB: false, useForTelegram: false };
      const p = parseProxy(pc.url || '');
      $('#proxyProto').value = p.proto || ''; $('#proxyHost').value = p.host || ''; $('#proxyPort').value = p.port || '';
      $('#proxyUser').value = p.user || ''; $('#proxyPass').value = p.pass || '';
      $('#proxyUseTMDB').checked = !!pc.useForTMDB;
      $('#proxyUseTelegram').checked = !!pc.useForTelegram;
    } catch (err) { toast(err.message, true); }
  }
  on('#saveGlobalCronBtn', 'click', async () => {
    try {
      const v = $('#globalCron').value.trim();
      await api('/api/settings', { method: 'PUT', body: { globalCron: v } });
      toast(v ? '全局 cron 已保存' : '全局 cron 已清空');
      loadSettings();
    } catch (err) { toast(err.message, true); }
  });
  on('#saveWashBtn', 'click', async () => {
    try {
      const res = await api('/api/settings', { method: 'PUT', body: { washBytes: Number($('#washBytes').value) || 4096 } });
      state.washBytes = res.washBytes || 4096;
      const hint = $('#washSyncHint');
      if (res.washSyncErrors && res.washSyncErrors.length) {
        hint.textContent = '已保存，但部分节点同步失败：' + res.washSyncErrors.join('；');
        toast('洗码设置已保存，部分节点同步失败', true);
      } else {
        hint.textContent = '洗码设置已保存并同步到所有已启用节点。';
        toast('洗码设置已保存');
      }
      loadSettings();
    } catch (err) { toast(err.message, true); }
  });
  function tmdbSettingsBody() {
    return {
      tmdbApiKey: $('#tmdbApiKey').value,
      tmdbApiBase: $('#tmdbApiBase').value.trim(),
      tmdbImageBase: $('#tmdbImageBase').value.trim(),
    };
  }
  on('#saveTmdbBtn', 'click', async () => { try { await api('/api/settings', { method: 'PUT', body: tmdbSettingsBody() }); toast('TMDB 配置已保存'); } catch (err) { toast(err.message, true); } });
  on('#testTmdbBtn', 'click', async () => {
    try {
      await api('/api/settings', { method: 'PUT', body: tmdbSettingsBody() });
      const r = await api('/api/tmdb/test', { method: 'POST' }); toast(r.ok ? 'TMDB 连接成功' : '已测试');
    } catch (err) { toast(err.message, true); }
  });
  on('#saveProxyBtn', 'click', async () => {
    try {
      await api('/api/settings', { method: 'PUT', body: { proxy: {
        url: buildProxy(), useForTMDB: $('#proxyUseTMDB').checked, useForTelegram: $('#proxyUseTelegram').checked,
      } } });
      toast('代理配置已保存');
      loadSettings();
    } catch (err) { toast(err.message, true); }
  });
  on('#changePwdBtn', 'click', async () => {
    try { await api('/api/password', { method: 'POST', body: { current: $('#pwdCurrent').value, new: $('#pwdNew').value } }); $('#pwdCurrent').value = ''; $('#pwdNew').value = ''; toast('密码已修改'); }
    catch (err) { toast(err.message, true); }
  });

  // ---------- nodes (multi VPS) ----------
  async function loadNodes() {
    try {
      const nodes = await api('/api/nodes');
      state.nodes = nodes || [];
      renderNodes();
      populateNodeSelects();
    } catch (err) { /* settings may not be open */ }
  }
  function renderNodes() {
    const box = $('#nodesList'); if (!box) return;
    if (!state.nodes.length) {
      box.innerHTML = '<div class="empty-card">还没有 VPS 节点。点击右上角「添加 VPS 节点」，填写传输模块地址与集成 Token。</div>';
      return;
    }
    box.innerHTML = state.nodes.map(n => {
      const st = n.lastStatus || '';
      const badgeCls = st === 'online' ? 'online' : (['offline', 'error', 'unauthorized'].includes(st) ? st : 'logged_out');
      return `<div class="node-card${n.isDefault ? ' default' : ''}" data-node-id="${n.id}">
        <div class="node-card-head"><b title="${esc(n.name)}">${esc(n.name)}</b><span class="badge ${badgeCls}">${n.lastStatus ? esc(statusLabel(st)) : '未检测'}</span></div>
        <div class="node-url mono" title="${esc(n.url)}">${esc(n.url)}</div>
        <div class="node-meta">
          ${n.isDefault ? '<span>⭐ 默认节点</span>' : ''}
          <span>${n.enabled ? '已启用' : '已禁用'} · 关联追更任务 ${n.usageCount || 0} 个</span>
          <span>${n.remark ? '备注：' + esc(n.remark) : '无备注'}</span>
          <span>最近检测：${n.lastCheckAt ? fmtTime(n.lastCheckAt) : '尚未检测'}</span>
        </div>
        <div class="node-actions">
          <button class="btn small ghost" data-node-act="test" data-id="${n.id}">测试连接</button>
          <button class="btn small ghost" data-node-act="perf" data-id="${n.id}">传输与性能</button>
          <button class="btn small ghost" data-node-act="default" data-id="${n.id}" ${n.isDefault ? 'disabled' : ''}>设为默认</button>
          <button class="btn small ghost" data-node-act="edit" data-id="${n.id}">编辑</button>
          <button class="btn small danger" data-node-act="delete" data-id="${n.id}">删除</button>
        </div>
      </div>`;
    }).join('');
  }
  function populateNodeSelects() {
    const enabled = state.nodes.filter(n => n.enabled);
    const fill = (sel, keep, allLabel) => {
      if (!sel) return;
      const cur = keep !== undefined ? String(keep) : sel.value;
      sel.innerHTML = (allLabel !== undefined ? `<option value="0">${esc(allLabel)}</option>` : '') +
        enabled.map(n => `<option value="${n.id}">${esc(n.name)}${n.isDefault ? '（默认）' : ''}</option>`).join('');
      if (cur && Array.from(sel.options).some(o => o.value === String(cur))) sel.value = String(cur);
      else if (sel.options.length) sel.selectedIndex = 0;
    };
    fill($('#jobNodeFilter'), state.jobNodeFilter, '全部节点');
    fill($('#snapshotNodeFilter'), state.snapshotNodeFilter, '全部节点');
    if ($('#jobNode')) {
      const prev = $('#jobNode').value;
      const jobId = $('#jobId') && $('#jobId').value;
      if (jobId && prev) fill($('#jobNode'), prev); else fill($('#jobNode'), (enabled.find(n => n.isDefault) || enabled[0] || {}).id);
    }
  }
  on('#addNodeBtn', 'click', () => openNodeModal(null));
  function openNodeModal(n) {
    $('#nodeModalTitle').textContent = n ? '编辑 VPS 节点' : '添加 VPS 节点';
    $('#nodeId').value = n ? n.id : '';
    $('#nodeName').value = n ? n.name : '';
    $('#nodeUrl').value = n ? n.url : '';
    $('#nodeToken').value = '';
    $('#nodeToken').placeholder = n ? '编辑时留空保持不变' : '在传输模块设置页生成的集成 Token';
    $('#nodeRemark').value = n ? (n.remark || '') : '';
    $('#nodeEnabled').checked = n ? n.enabled !== false : true;
    $('#nodeDefault').checked = n ? !!n.isDefault : !state.nodes.length;
    $('#nodeFormError').textContent = '';
    showModal('nodeModal');
  }
  on('#nodeForm', 'submit', async e => {
    e.preventDefault();
    const id = $('#nodeId').value;
    const payload = {
      name: $('#nodeName').value.trim(), url: $('#nodeUrl').value.trim(), token: $('#nodeToken').value.trim(),
      remark: $('#nodeRemark').value.trim(), enabled: $('#nodeEnabled').checked, isDefault: $('#nodeDefault').checked,
    };
    try {
      if (id) await api(`/api/nodes/${id}`, { method: 'PUT', body: payload });
      else await api('/api/nodes', { method: 'POST', body: payload });
      hideModal('nodeModal'); toast('节点已保存'); await loadNodes(); loadJobs();
    } catch (err) { $('#nodeFormError').textContent = err.message; }
  });
  async function openTransferSettingsModal(n) {
    if (!n) return;
    $('#nodeTransferTitle').textContent = '传输与性能 · ' + n.name;
    $('#nodeTransferNodeId').value = n.id;
    $('#nodeTransferError').textContent = '';
    const fieldMap = [
      ['ntReadConcurrency', 'readConcurrency'], ['ntStreamWindow', 'streamWindow'],
      ['ntMemBudgetMB', 'memBudgetMB'], ['ntMinFreeMemMB', 'minFreeMemMB'],
      ['ntMaxConn', 'maxConn'], ['ntFailCooldownMinutes', 'failCooldownMinutes'],
      ['ntDownLimitKbps', 'downLimitKbps'], ['ntUpLimitKbps', 'upLimitKbps'],
    ];
    fieldMap.forEach(([id]) => { const el = $('#' + id); if (el) el.value = ''; });
    $('#nodeTransferSaveBtn').disabled = true;
    showModal('nodeTransferModal');
    try {
      const s = await api(`/api/nodes/${n.id}/transfer-settings`);
      fieldMap.forEach(([id, key]) => {
        const el = $('#' + id); if (!el) return;
        const v = Number(s && s[key]) || 0;
        el.value = v ? String(v) : '';
      });
    } catch (err) {
      $('#nodeTransferError').textContent = err.message;
    } finally {
      $('#nodeTransferSaveBtn').disabled = false;
    }
  }
  on('#nodeTransferForm', 'submit', async e => {
    e.preventDefault();
    const id = Number($('#nodeTransferNodeId').value) || 0;
    if (!id) return;
    const payload = {
      readConcurrency: Math.max(0, Math.floor(Number($('#ntReadConcurrency').value) || 0)),
      streamWindow: Math.max(0, Math.floor(Number($('#ntStreamWindow').value) || 0)),
      memBudgetMB: Math.max(0, Math.floor(Number($('#ntMemBudgetMB').value) || 0)),
      minFreeMemMB: Math.max(0, Math.floor(Number($('#ntMinFreeMemMB').value) || 0)),
      maxConn: Math.max(0, Math.floor(Number($('#ntMaxConn').value) || 0)),
      failCooldownMinutes: Math.max(0, Math.floor(Number($('#ntFailCooldownMinutes').value) || 0)),
      downLimitKbps: Math.max(0, Math.floor(Number($('#ntDownLimitKbps').value) || 0)),
      upLimitKbps: Math.max(0, Math.floor(Number($('#ntUpLimitKbps').value) || 0)),
    };
    $('#nodeTransferSaveBtn').disabled = true;
    $('#nodeTransferError').textContent = '';
    try {
      await api(`/api/nodes/${id}/transfer-settings`, { method: 'PUT', body: payload });
      hideModal('nodeTransferModal');
      toast('节点传输与性能设置已保存');
      loadNodes();
    } catch (err) {
      $('#nodeTransferError').textContent = err.message;
    } finally {
      $('#nodeTransferSaveBtn').disabled = false;
    }
  });
  on('#nodesList', 'click', async e => {
    const btn = e.target.closest('[data-node-act]'); if (!btn) return;
    const id = Number(btn.dataset.id), act = btn.dataset.nodeAct, n = state.nodes.find(x => x.id === id);
    try {
      if (act === 'edit') openNodeModal(n);
      else if (act === 'perf') openTransferSettingsModal(n);
      else if (act === 'test') { toast('正在测试节点连接…'); const r = await api(`/api/nodes/${id}/test`, { method: 'POST' }); toast(r.status === 'online' ? '节点连接正常' : '节点已响应'); await loadNodes(); }
      else if (act === 'default') { await api(`/api/nodes/${id}`, { method: 'PUT', body: { isDefault: true } }); toast('已设为默认节点'); await loadNodes(); }
      else if (act === 'delete') {
        if (!(await uiConfirm({ title: '删除传输节点', message: `确定删除节点「${n ? n.name : id}」？`, sub: '关联任务将无法继续路由到该节点。', confirmText: '删除节点', danger: true }))) return;
        await api(`/api/nodes/${id}`, { method: 'DELETE' }); toast('节点已删除'); await loadNodes();
      }
    } catch (err) { toast(err.message, true); }
  });

  // ---------- accounts (workbench local quark only) ----------
  async function loadAccounts() {
    try {
      state.accounts = (await api('/api/accounts?scope=local')) || [];
      renderAccounts();
    } catch (err) {
      state.accounts = [];
      renderAccounts();
      toast(err.message, true);
    }
  }
  function renderAccounts() {
    const qbox = $('#quarkAccounts'); if (!qbox) return;
    const qa = state.accounts.filter(a => a.provider !== 'tianyi');
    qbox.innerHTML = qa.length ? qa.map(a => accountCardHtml(a)).join('') : '<div class="empty-card">还没有工作台本地夸克账号。点击「添加本地夸克账号」，用于转存追更。</div>';
  }
  function accountCardHtml(a) {
    let statusText = a.status || '';
    if (a.status === 'ok') statusText = '正常';
    else if (a.status === 'error') statusText = 'Cookie 失效';
    else if (a.status === 'unreachable') statusText = '连接异常';
    else statusText = (a.hasCookie || a.loggedIn) ? '未验证' : '未配置';
    const badgeCls = a.status === 'ok' ? 'ok' : (a.status === 'error' ? 'error' : (a.status === 'unreachable' ? 'partial' : 'logged_out'));
    const act = (action) => `data-acct-act="${action}" data-id="${a.id}"`;
    let actions = `<button class="btn small ghost" ${act('test')}>测试连接</button>`;
    if (!a.isDefault) actions += `<button class="btn small ghost" ${act('default')}>设为默认</button>`;
    actions += `<button class="btn small ghost" ${act('edit')}>编辑</button><button class="btn small danger" ${act('delete')}>删除</button>`;
    const meta = [];
    if (a.remark) meta.push(`备注：${esc(a.remark)}`);
    meta.push(`最近验证：${a.lastCheckAt ? fmtTime(a.lastCheckAt) : '—'}`);
    if (a.lastError) meta.push(`<span style="color:var(--danger)">最近错误：${esc(a.lastError)}</span>`);
    meta.push(`关联追更任务：${a.usageCount || 0} 个`);
    return `<div class="acct-card quark${a.isDefault ? ' default-account' : ''}" data-acct-id="${a.id}">
      <div class="acct-card-head"><b title="${esc(a.name)}">🟦 ${esc(a.name)}</b><span class="row-tight">${a.isDefault ? '<span class="badge default-account">默认</span>' : ''}<span class="badge ${badgeCls}">${esc(statusText)}</span></span></div>
      ${a.remark ? `<div class="acct-remark">${esc(a.remark)}</div>` : ''}
      <div class="acct-meta">${meta.join('<br>')}</div>
      <div class="acct-actions">${actions}</div>
    </div>`;
  }
  function openAccountModal(account) {
    $('#accountModalTitle').textContent = account ? '编辑本地夸克账号' : '添加本地夸克账号';
    $('#accountId').value = account ? account.id : '';
    $('#accountName').value = account ? account.name : '';
    $('#accountRemark').value = account ? (account.remark || '') : '';
    $('#accountCookie').value = '';
    $('#accountFormError').textContent = '';
    showModal('accountModal');
  }
  on('#addQuarkAccountBtn', 'click', () => openAccountModal(null));
  on('#accountForm', 'submit', async e => {
    e.preventDefault();
    const id = $('#accountId').value;
    const payload = { name: $('#accountName').value.trim(), remark: $('#accountRemark').value.trim(), cookie: $('#accountCookie').value.trim() };
    try {
      if (id) await api(`/api/accounts/${id}?scope=local`, { method: 'PUT', body: payload });
      else await api('/api/accounts?scope=local', { method: 'POST', body: payload });
      hideModal('accountModal'); toast('本地夸克账号已保存'); await loadAccounts();
    } catch (err) { $('#accountFormError').textContent = err.message; }
  });
  document.addEventListener('click', async e => {
    const btn = e.target.closest('[data-acct-act]'); if (!btn || e.defaultPrevented) return;
    const id = Number(btn.dataset.id), act = btn.dataset.acctAct;
    const a = state.accounts.find(x => Number(x.id) === id);
    try {
      if (act === 'edit') openAccountModal(a);
      else if (act === 'default') {
        await api(`/api/accounts/${id}/default?scope=local`, { method: 'POST', body: {} });
        toast(`已将「${a ? a.name : id}」设为默认本地夸克账号`);
        await loadAccounts();
      } else if (act === 'delete') {
        if (!(await uiConfirm({ title: '删除本地夸克账号', message: `确定删除本地夸克账号「${a ? a.name : id}」？`, sub: '被追更任务引用时无法删除。', confirmText: '删除账号', danger: true }))) return;
        await api(`/api/accounts/${id}?scope=local`, { method: 'DELETE' }); toast('账号已删除'); await loadAccounts();
      } else if (act === 'test') {
        toast('正在测试连接…');
        await api(`/api/accounts/${id}/test?scope=local`, { method: 'POST', body: {} }); toast('账号连接正常'); await loadAccounts();
      }
    } catch (err) { toast(err.message, true); await loadAccounts(); }
  });

  // ---------- transfer jobs (multi VPS) ----------
  function stopJobTimer() { if (state.jobTimer) clearInterval(state.jobTimer); state.jobTimer = null; }
  function startJobTimer() { if (state.jobTimer) return; state.jobTimer = setInterval(() => { if (state.view === 'jobs') loadJobs(); }, 4000); }
  async function loadJobs() {
    try {
      const filter = Number(state.jobNodeFilter || 0);
      const jobs = await api('/api/transfer/jobs' + (filter ? `?nodeId=${filter}` : ''));
      state.jobs = jobs || [];
      renderJobs();
    } catch (err) {
      if (!state.jobs.length) { const box = $('#jobsList'); if (box) box.innerHTML = `<div class="empty-card">${esc(err.message)}</div>`; }
      else toast(err.message, true);
    }
  }
  function jobScheduleLabel(j) {
    if (j.triggerMode === 'interval') return j.intervalMinutes === 0 ? '持续监控' : `每 ${j.intervalMinutes} 分钟`;
    return 'cron: ' + (j.cron || '—');
  }
  const QUEUE_PAGE_SIZES = [10, 20, 50, 100];
  const FILE_QUEUE_TABS = [
    { key: 'running', label: '进行中', statuses: ['running', 'paused'] },
    { key: 'queued', label: '等待中', statuses: ['queued'] },
    { key: 'resumable', label: '可续传', statuses: ['resumable'] },
    { key: 'success', label: '成功', statuses: ['success'] },
    { key: 'failed', label: '失败', statuses: ['failed'] },
    { key: 'other', label: '其他', statuses: ['skipped', 'canceled', 'cancelled', 'stopped', 'abandoned'] },
  ];
  function queueJobKey(j) { return j.nodeId + ':' + j.id; }
  function fileQueueTab(status) {
    const st = String(status || '');
    const tab = FILE_QUEUE_TABS.find(t => t.statuses.includes(st));
    return tab ? tab.key : 'other';
  }
  function defaultQueueTab(files) {
    const counts = {};
    (files || []).forEach(f => { const k = fileQueueTab(f.status); counts[k] = (counts[k] || 0) + 1; });
    if (counts.running) return 'running';
    const first = FILE_QUEUE_TABS.find(t => counts[t.key]);
    return first ? first.key : 'running';
  }
  function historyFiles(items) {
    return (items || []).map(it => ({
      name: it.name, path: it.sourcePath || it.name, size: it.size,
      progress: it.progress || 0, status: it.status, rapid: it.rapid,
      downSpeed: it.downloadSpeed || 0, upSpeed: it.uploadSpeed || 0,
      detail: it.error || '', eta: -1, phase: '',
    }));
  }
  function queuePager(key, tab) {
    if (!state.queuePager[key]) state.queuePager[key] = {};
    if (!state.queuePager[key][tab]) state.queuePager[key][tab] = { page: 1, pageSize: state.queueDefaultPageSize };
    return state.queuePager[key][tab];
  }
  async function ensureLastItems(job) {
    const key = queueJobKey(job);
    const runId = job.lastRun ? job.lastRun.id : 0;
    if (state.loadingHistory[key]) return;
    const existing = state.lastItems[key];
    if (existing && existing.runId === runId && !existing.error) return;
    state.loadingHistory[key] = true;
    try {
      const runs = (await api(`/api/transfer/jobs/${job.id}/runs?nodeId=${job.nodeId}`)) || [];
      const items = runs.length && runs[0].items ? runs[0].items : [];
      state.lastItems[key] = { runId, loading: false, items };
    } catch (err) {
      state.lastItems[key] = { runId, loading: false, items: [], error: err.message || '加载失败' };
    }
    delete state.loadingHistory[key];
    if (state.view === 'jobs') renderJobs();
  }
  function renderQueueRow(job, f) {
    const pct = Math.max(0, Math.min(100, f.progress || 0));
    const speeds = [];
    if (f.downSpeed > 0) speeds.push(`⬇ ${fmtSpeed(f.downSpeed)}`);
    if (f.upSpeed > 0) speeds.push(`⬆ ${fmtSpeed(f.upSpeed)}`);
    const group = fileQueueTab(f.status);
    const paused = f.status === 'paused';
    const resumable = f.status === 'resumable';
    const stateText = group === 'running' ? (paused ? '已停止' : (phaseLabel(f.phase) || '传输中'))
      : (resumable ? '可续传（任务续传后继续）' : statusLabel(f.status));
    const path = f.path || f.name;
    const badgeClass = group === 'running' ? (paused ? 'paused' : 'running')
      : group === 'resumable' ? 'resumable'
      : group === 'success' ? 'success' : group === 'failed' ? 'failed'
        : (f.status === 'canceled' || f.status === 'abandoned' ? 'canceled' : 'skipped');
    const actionKey = queueJobKey(job) + ':' + path;
    const pending = !!state.pendingFileActions[actionKey];
    const failedActions = job.running && f.status === 'failed'
      ? `<button type="button" class="btn small primary file-retry-btn" data-job-act="file-retry" data-id="${job.id}" data-node-id="${job.nodeId}" data-path="${esc(path)}" ${pending ? 'disabled' : ''}>${pending ? '处理中…' : '重试'}</button>
         <button type="button" class="btn small danger file-abandon-btn" data-job-act="file-abandon" data-id="${job.id}" data-node-id="${job.nodeId}" data-path="${esc(path)}" ${pending ? 'disabled' : ''}>放弃</button>`
      : '';
    return `<div class="file-row queue-file${f.status === 'failed' ? ' bad' : ''}${paused ? ' paused' : ''}${resumable ? ' resumable' : ''}${f.status === 'abandoned' ? ' abandoned' : ''}">
      <div class="file-row-head">
        <span class="file-name" title="${esc(path)}">${esc(f.name)}</span>
        <span class="file-row-actions">
          <span class="badge ${badgeClass}">${esc(paused ? '已停止' : statusLabel(f.status))}</span>
          <span class="file-pct">${pct}%</span>
          ${failedActions}
        </span>
      </div>
      <div class="progress thin"><i style="width:${pct}%"></i></div>
      <div class="file-row-meta">${stateText} ${speeds.join(' ')}${f.stalled ? ' <span class="speed-badge rapid">⚠ 停滞·重试中</span>' : ''}${f.eta >= 0 ? etaText(f.eta) : ''}${f.detail ? ' · ' + esc(f.detail) : ''}</div>
    </div>`;
  }
  function renderFileQueue(job, files, opts = {}) {
    const key = queueJobKey(job);
    if (!state.expandedJobs[key]) return '';
    if (opts.loading) return `<div class="job-queue" data-qkey="${key}"><div class="queue-empty muted small">加载文件记录中…</div></div>`;
    if (opts.error) return `<div class="job-queue" data-qkey="${key}"><div class="queue-empty muted small">加载文件记录失败：${esc(opts.error)}</div></div>`;
    const list = files || [];
    const counts = {};
    list.forEach(f => { const k = fileQueueTab(f.status); counts[k] = (counts[k] || 0) + 1; });
    let tab = state.queueTab[key];
    if (!tab || !FILE_QUEUE_TABS.some(t => t.key === tab)) { tab = defaultQueueTab(list); state.queueTab[key] = tab; }
    const tabs = FILE_QUEUE_TABS.map(t => `<button type="button" class="queue-tab${t.key === tab ? ' active' : ''}" data-job-act="queue-tab" data-queue-tab="${t.key}" data-id="${job.id}" data-node-id="${job.nodeId}">${t.label} <b>${counts[t.key] || 0}</b></button>`).join('');
    const shown = list.filter(f => fileQueueTab(f.status) === tab);
    const pg = queuePager(key, tab);
    if (!QUEUE_PAGE_SIZES.includes(pg.pageSize)) pg.pageSize = state.queueDefaultPageSize;
    const total = shown.length;
    const pages = Math.max(1, Math.ceil(total / pg.pageSize));
    pg.page = Math.max(1, Math.min(Math.max(1, pages), Number(pg.page) || 1));
    if (total === 0) pg.page = 1;
    const from = total ? (pg.page - 1) * pg.pageSize + 1 : 0;
    const to = total ? Math.min(total, pg.page * pg.pageSize) : 0;
    const rows = shown.slice((pg.page - 1) * pg.pageSize, pg.page * pg.pageSize);
    const body = rows.length ? `<div class="file-rows">${rows.map(f => renderQueueRow(job, f)).join('')}</div>` : `<div class="queue-empty muted small">暂无该状态文件</div>`;
    const sizeOpts = QUEUE_PAGE_SIZES.map(n => `<option value="${n}"${n === pg.pageSize ? ' selected' : ''}>${n}</option>`).join('');
    const pager = `<div class="queue-pager">
      <span class="muted small">第 ${from}–${to} 条 / 共 ${total} 条</span>
      <label class="muted small">每页 <select class="input compact queue-page-size" data-queue-page-size data-id="${job.id}" data-node-id="${job.nodeId}" data-queue-tab="${tab}">${sizeOpts}</select> 条</label>
      <span class="queue-page-nav">
        <button type="button" class="btn small ghost" data-job-act="queue-page" data-queue-dir="-1" data-id="${job.id}" data-node-id="${job.nodeId}" data-queue-tab="${tab}" ${pg.page <= 1 ? 'disabled' : ''}>上一页</button>
        <label class="muted small">第 <input class="input compact queue-page-input" type="number" min="1" max="${pages}" value="${pg.page}" data-queue-page-input data-id="${job.id}" data-node-id="${job.nodeId}" data-queue-tab="${tab}"> / ${pages} 页</label>
        <button type="button" class="btn small ghost" data-job-act="queue-page" data-queue-dir="1" data-id="${job.id}" data-node-id="${job.nodeId}" data-queue-tab="${tab}" ${pg.page >= pages ? 'disabled' : ''}>下一页</button>
      </span>
    </div>`;
    return `<div class="job-queue" data-qkey="${key}"><div class="queue-tabs">${tabs}</div>${body}${pager}</div>`;
  }
  function liveSpeedBadges(a) {
    if (!a) return '';
    const parts = [];
    if (a.downSpeed > 0) parts.push(`<span class="speed-badge">⬇ 总下载 ${fmtSpeed(a.downSpeed)}</span>`);
    if (a.upSpeed > 0) parts.push(`<span class="speed-badge">⬆ 总上传 ${fmtSpeed(a.upSpeed)}</span>`);
    if (a.rapid) parts.push('<span class="speed-badge rapid">⚡ 秒传</span>');
    if (a.stalled) parts.push('<span class="speed-badge rapid">⚠ 停滞·重试中</span>');
    return parts.join(' ');
  }
  function renderJobs() {
    const box = $('#jobsList'); if (!box) return;
    if (!state.jobs.length) {
      box.innerHTML = '<div class="empty-card">还没有传输任务。先在「设置 → 传输节点管理」添加 VPS 节点，再点击「新建夸克任务」。</div>';
      return;
    }
    const pageY = window.scrollY;
    const qScrolls = {};
    box.querySelectorAll('.job-queue[data-qkey]').forEach(q => { qScrolls[q.dataset.qkey] = q.scrollTop; });
    box.innerHTML = state.jobs.map(j => {
      const last = j.lastRun;
      const live = j.live;
      const key = queueJobKey(j);
      const expanded = !!state.expandedJobs[key];
      const pct = live ? Math.max(0, Math.min(100, live.progress || 0)) : (last && (last.status === 'success' || last.status === 'partial') ? 100 : 0);
      const status = j.running ? 'running' : (last ? last.status : (j.paused ? 'paused' : ''));
      const nodeLabel = j.nodeName || ('节点 #' + j.nodeId);
      let queueHtml = '';
      if (expanded) {
        if (j.running && live) queueHtml = renderFileQueue(j, live.files || []);
        else if (last) {
          const cache = state.lastItems[key];
          if (!cache || cache.runId !== last.id) { ensureLastItems(j); queueHtml = renderFileQueue(j, [], { loading: true }); }
          else if (cache.loading) queueHtml = renderFileQueue(j, [], { loading: true });
          else if (cache.error) queueHtml = renderFileQueue(j, [], { error: cache.error });
          else queueHtml = renderFileQueue(j, historyFiles(cache.items));
        } else queueHtml = renderFileQueue(j, []);
      }
      return `<div class="job-card" data-job-node="${j.nodeId}" data-job-id="${j.id}">
        <div>
          <div class="job-title">${esc(j.name)}
            <span class="job-node-tag">🖥 ${esc(nodeLabel)}</span>
            <span class="job-kind-tag">${j.kind === 'bt' ? 'BT（预留）' : '夸克'}</span>
            ${badge(status)}
            ${j.paused && !j.running ? '<span class="badge partial">⏸ 已暂停</span>' : ''}
            ${j.enabled && !j.paused ? `<span class="badge">${esc(jobScheduleLabel(j))}</span>` : '<span class="badge">手动</span>'}
          </div>
          <div class="job-paths">
            <div><b>夸克源</b> ${esc(j.sourcePath || '—')}</div>
            <div><b>天翼目标</b> ${esc(j.targetPath || '—')}</div>
          </div>
          <div class="job-meta">
            <span>⏱ ${esc(jobScheduleLabel(j))}</span>
            <span>🧵 ${j.threads || 8} 线程</span>
            <span>🧩 ${j.fileParallel || 4} 并行文件</span>
            <span>${j.deleteSource ? '🗑 完成后删除源文件' : '📌 保留源文件'}</span>
            <span>${j.skipExistingCas ? '跳过已有 CAS' : '强制重新同步'}</span>
            ${j.cleanupDirs ? '<span>🧹 逐层清理空目录</span>' : ''}
            ${j.includeRules ? `<span>🔎 包含：${esc(j.includeRules)}</span>` : ''}
            ${j.externalGate ? '<span>🔒 外部追更门控</span>' : ''}
            ${j.washEnabled ? '<span>🧼 启用洗码</span>' : ''}
            ${last ? `<span>上次：${fmtTime(last.startedAt)} · 成功 ${last.ok} / 失败 ${last.failed}</span>` : '<span>尚未运行</span>'}
            ${(j.externalProgress || []).map(p => `<span>📈 ${esc(p.name || p.externalId)}：${p.status === 'complete' ? '追更完成' : ((p.savedEpisodes || 0) + '/' + (p.totalEpisodes || '?'))}${p.totalEpisodes ? ' 集' : ''}</span>`).join('')}
          </div>
          ${j.running && live ? `<div class="card-progress" style="margin-top:10px">
            <div class="progress-row"><span class="muted small">${esc([phaseLabel(live.phase), live.current || ''].filter(Boolean).join(' ') || '准备中…')}${etaText(live.eta)}</span><b class="progress-pct">${Math.round(pct)}%</b></div>
            <div class="progress"><i style="width:${pct}%"></i></div>
            ${liveSpeedBadges(live) ? `<div class="live-row" style="margin-top:6px">${liveSpeedBadges(live)}</div>` : ''}
          </div>` : ''}
          <div class="queue-toggle-row">
            <button class="btn small ghost" data-job-act="toggle-queue" data-id="${j.id}" data-node-id="${j.nodeId}">${expanded ? '收起文件队列' : '展开文件队列'}</button>
          </div>
          ${queueHtml}
        </div>
        <div class="job-actions">
          ${j.running
            ? `<button class="btn small danger" data-job-act="stop" data-id="${j.id}" data-node-id="${j.nodeId}">停止</button>`
            : (j.resumable
              ? `<button class="btn small primary" data-job-act="resume" data-id="${j.id}" data-node-id="${j.nodeId}">续传</button>
                 <button class="btn small ghost" data-job-act="fresh" data-id="${j.id}" data-node-id="${j.nodeId}" title="删除断点检查点，从头重新传输全部文件">从头开始</button>`
              : `<button class="btn small primary" data-job-act="run" data-id="${j.id}" data-node-id="${j.nodeId}">立即运行</button>`)}
          <button class="btn small ghost" data-job-act="runs" data-id="${j.id}" data-node-id="${j.nodeId}">运行记录</button>
          <button class="btn small ghost" data-job-act="edit" data-id="${j.id}" data-node-id="${j.nodeId}" ${j.running ? 'disabled' : ''}>编辑</button>
          <button class="btn small ghost" data-job-act="forget" data-id="${j.id}" data-node-id="${j.nodeId}" ${j.running ? 'disabled' : ''} title="清空已完成与忽略记录，下次重新扫描">重置记录</button>
          <button class="btn small danger" data-job-act="delete" data-id="${j.id}" data-node-id="${j.nodeId}" ${j.running ? 'disabled' : ''}>删除</button>
        </div>
      </div>`;
    }).join('');
    box.querySelectorAll('.job-queue[data-qkey]').forEach(q => {
      const v = qScrolls[q.dataset.qkey];
      if (v) q.scrollTop = v;
    });
    if (pageY) window.scrollTo(0, pageY);
  }
  on('#jobNodeFilter', 'change', () => { state.jobNodeFilter = Number($('#jobNodeFilter').value) || 0; loadJobs(); });
  on('#newQuarkJobBtn', 'click', () => openJobModal(null));
  function jobNodeAccounts(nodeId) {
    return state.nodeAccounts && state.nodeAccounts[nodeId] ? state.nodeAccounts[nodeId] : [];
  }
  async function fetchNodeAccounts(nodeId) {
    if (!nodeId) return [];
    try {
      const list = await api(`/api/accounts?scope=node&nodeId=${nodeId}`);
      state.nodeAccounts = state.nodeAccounts || {};
      state.nodeAccounts[nodeId] = list || [];
      return state.nodeAccounts[nodeId];
    } catch (_) { return jobNodeAccounts(nodeId); }
  }
  function fillJobAccountSelects(list, qSel, tSel) {
    const qs = $('#jobQuarkAccount'), ts = $('#jobTianyiAccount');
    if (!qs || !ts) return;
    const qa = (list || []).filter(a => a.provider === 'quark');
    const ta = (list || []).filter(a => a.provider === 'tianyi');
    const qDef = qa.find(a => a.isDefault) || qa[0];
    const tDef = ta.find(a => a.isDefault) || ta[0];
    qs.innerHTML = `<option value="0">默认账号${qDef ? '（' + esc(qDef.name) + '）' : '（该节点暂无夸克账号）'}</option>` + qa.map(a => `<option value="${a.id}">${a.isDefault ? '⭐ ' : ''}${esc(a.name)}${a.status === 'error' ? '（Cookie 失效）' : (a.status === 'unreachable' ? '（连接异常）' : '')}</option>`).join('');
    ts.innerHTML = `<option value="0">默认账号${tDef ? '（' + esc(tDef.name) + '）' : '（该节点暂无天翼账号）'}</option>` + ta.map(a => `<option value="${a.id}">${a.isDefault ? '⭐ ' : ''}${esc(a.name)}${a.loggedIn ? '（已登录）' : '（未登录）'}</option>`).join('');
    if (qSel && Array.from(qs.options).some(o => o.value === String(qSel))) qs.value = String(qSel);
    if (tSel && Array.from(ts.options).some(o => o.value === String(tSel))) ts.value = String(tSel);
  }
  async function openJobModal(job) {
    await loadNodes();
    if (!state.nodes.length) { toast('请先在设置中添加 VPS 传输节点', true); return; }
    $('#jobModalTitle').textContent = job ? '编辑夸克任务' : '新建夸克任务';
    $('#jobId').value = job ? job.id : '';
    $('#jobName').value = job ? job.name : '';
    const nodeSel = $('#jobNode');
    const nodeId = job && job.nodeId ? job.nodeId : ((state.jobNodeFilter || (state.nodes.find(n => n.isDefault) || state.nodes[0]).id));
    nodeSel.innerHTML = state.nodes.filter(n => n.enabled).map(n => `<option value="${n.id}">${esc(n.name)}${n.isDefault ? '（默认）' : ''}</option>`).join('');
    nodeSel.value = String(nodeId);
    if (nodeSel.value !== String(nodeId) && nodeSel.options.length) nodeSel.selectedIndex = 0;
    const actualNode = Number(nodeSel.value) || 0;
    const list = await fetchNodeAccounts(actualNode);
    fillJobAccountSelects(list, job ? job.quarkAccountId : 0, job ? job.tianyiAccountId : 0);
    $('#jobSource').value = job ? (job.sourcePath || '') : '';
    $('#jobTarget').value = job ? (job.targetPath || '') : '';
    $('#jobExts').value = job ? (job.exts || '') : state.defaultExts;
    $('#jobIncludeRules').value = job ? (job.includeRules || '') : '';
    $('#jobThreads').value = job ? (job.threads || 8) : 8;
    $('#jobFileParallel').value = job && job.fileParallel ? job.fileParallel : 4;
    $('#jobMode').value = job && job.triggerMode ? job.triggerMode : 'interval';
    $('#jobInterval').value = job ? (job.intervalMinutes || 0) : 60;
    $('#jobCron').value = job ? (job.cron || '') : DEFAULT_CRON;
    $('#jobEnabled').checked = job ? job.enabled : true;
    $('#jobDeleteSource').checked = job ? job.deleteSource : true;
    $('#jobCleanupDirs').checked = job ? job.cleanupDirs : true;
    $('#jobExternalGate').checked = job ? job.externalGate : false;
    $('#jobSkipExisting').checked = job ? job.skipExistingCas : true;
    $('#jobWashEnabled').checked = job ? !!job.washEnabled : true;
    $('#jobFormError').textContent = '';
    toggleJobMode();
    showModal('jobModal');
  }
  function toggleJobMode() {
    const mode = $('#jobMode').value || 'interval';
    const cron = mode === 'cron';
    $$('#jobModeSeg [data-job-mode]').forEach(b => b.classList.toggle('active', b.dataset.jobMode === mode));
    $('#jobIntervalField').classList.toggle('hidden', cron);
    $('#jobCronField').classList.toggle('hidden', !cron);
    if (cron) setTimeout(() => { const el = $('#jobCron'); if (el) { el.focus(); el.select(); } }, 0);
  }
  on('#jobMode', 'change', toggleJobMode);
  on('#jobModeSeg', 'click', e => {
    const btn = e.target.closest('[data-job-mode]'); if (!btn) return;
    $('#jobMode').value = btn.dataset.jobMode;
    toggleJobMode();
  });
  on('#jobCron', 'click', e => { try { e.currentTarget.focus(); e.currentTarget.select(); } catch (_) {} });
  on('#jobNode', 'change', async () => {
    const id = Number($('#jobNode').value) || 0;
    const list = await fetchNodeAccounts(id);
    fillJobAccountSelects(list, 0, 0);
  });
  on('#jobForm', 'submit', async e => {
    e.preventDefault();
    const id = $('#jobId').value;
    const nodeId = Number($('#jobNode').value) || 0;
    if (!nodeId) { $('#jobFormError').textContent = '请选择执行 VPS 节点'; return; }
    const payload = {
      kind: 'quark', name: $('#jobName').value.trim(),
      quarkAccountId: Number($('#jobQuarkAccount').value) || 0,
      tianyiAccountId: Number($('#jobTianyiAccount').value) || 0,
      sourcePath: $('#jobSource').value.trim(), targetPath: $('#jobTarget').value.trim(),
      exts: $('#jobExts').value.trim(), includeRules: $('#jobIncludeRules').value.trim(),
      threads: Math.max(1, Math.floor(Number($('#jobThreads').value)) || 8),
      fileParallel: Math.max(1, Math.floor(Number($('#jobFileParallel').value)) || 4),
      triggerMode: $('#jobMode').value, intervalMinutes: Math.max(0, Math.floor(Number($('#jobInterval').value)) || 0),
      cron: $('#jobCron').value.trim(), enabled: $('#jobEnabled').checked,
      deleteSource: $('#jobDeleteSource').checked, cleanupDirs: $('#jobCleanupDirs').checked,
      externalGate: $('#jobExternalGate').checked, skipExistingCas: $('#jobSkipExisting').checked,
      washEnabled: $('#jobWashEnabled').checked,
    };
    try {
      if (id) await api(`/api/transfer/jobs/${id}?nodeId=${nodeId}`, { method: 'PUT', body: payload });
      else await api(`/api/transfer/jobs?nodeId=${nodeId}`, { method: 'POST', body: payload });
      hideModal('jobModal'); toast('传输任务已保存'); await loadJobs();
    } catch (err) { $('#jobFormError').textContent = err.message; }
  });
  function queueKeyFromBtn(btn) { return btn.dataset.nodeId + ':' + btn.dataset.id; }
  on('#jobsList', 'click', async e => {
    const btn = e.target.closest('[data-job-act]'); if (!btn) return;
    const id = Number(btn.dataset.id), nodeId = Number(btn.dataset.nodeId), act = btn.dataset.jobAct;
    if (!nodeId) { toast('任务缺少所属节点信息', true); return; }
    const key = nodeId + ':' + id;
    const job = state.jobs.find(j => Number(j.id) === id && Number(j.nodeId) === nodeId);
    try {
      if (act === 'toggle-queue') {
        if (state.expandedJobs[key]) delete state.expandedJobs[key];
        else {
          state.expandedJobs[key] = true;
          if (job && !job.running && job.lastRun) ensureLastItems(job);
        }
        renderJobs();
      } else if (act === 'queue-tab') {
        state.queueTab[key] = btn.dataset.queueTab;
        renderJobs();
      } else if (act === 'queue-page') {
        const tab = btn.dataset.queueTab || state.queueTab[key] || 'running';
        const pg = queuePager(key, tab);
        pg.page = Math.max(1, (Number(pg.page) || 1) + Number(btn.dataset.queueDir || 0));
        renderJobs();
      } else if (act === 'edit') { await openJobModal(job); }
      else if (act === 'run') { state.queueTab[key] = 'running'; await api(`/api/transfer/jobs/${id}/run?nodeId=${nodeId}`, { method: 'POST', body: { mode: 'run' } }); toast('已开始运行'); await loadJobs(); }
      else if (act === 'resume') { state.queueTab[key] = 'running'; await api(`/api/transfer/jobs/${id}/run?nodeId=${nodeId}`, { method: 'POST', body: { mode: 'resume' } }); toast('已续传（已传分片不重传）'); await loadJobs(); }
      else if (act === 'fresh') {
        const ok = await uiConfirm({
          title: '从头开始', danger: true, confirmText: '从头开始',
          message: `确定从头开始任务「${job ? job.name : id}」？`,
          sub: '将删除该任务全部断点检查点，已传分片会作废，所有未完成文件从头重新传输。',
        });
        if (!ok) return;
        state.queueTab[key] = 'running';
        const res = await api(`/api/transfer/jobs/${id}/run?nodeId=${nodeId}`, { method: 'POST', body: { mode: 'fresh' } });
        toast(`已从头开始（清除 ${res && res.cleared ? res.cleared : 0} 个断点）`);
        await loadJobs();
      } else if (act === 'file-retry' || act === 'file-abandon') {
        const rel = btn.dataset.path || '';
        if (!rel) { toast('缺少文件路径', true); return; }
        const liveFiles = job && job.live ? (job.live.files || []) : [];
        const file = liveFiles.find(f => (f.path || f.name) === rel) || { name: rel, detail: '' };
        const reason = (file.detail || '未知错误').trim();
        const actionKey = nodeId + ':' + id + ':' + rel;
        if (act === 'file-retry') {
          const ok = await uiConfirm({
            title: '重试文件', confirmText: '确认重试',
            message: `将把文件「${file.name}」重新放入等待队列最前面，并复用已有断点检查点继续传输。\n原失败原因：${reason}`,
          });
          if (!ok) return;
          state.pendingFileActions[actionKey] = true;
          renderJobs();
          try {
            await api(`/api/transfer/jobs/${id}/files/retry?nodeId=${nodeId}`, { method: 'POST', body: { path: rel } });
            toast('已移到等待队列开头');
          } finally {
            delete state.pendingFileActions[actionKey];
            await loadJobs();
          }
        } else {
          const ok = await uiConfirm({
            title: '⚠ 确认放弃该文件', danger: true, confirmText: '确认放弃',
            message: `确定放弃文件「${file.name}」？\n放弃后不会再自动重试或处理该文件，后续扫描也会跳过它（源文件变化除外）。\n原失败原因：${reason}`,
          });
          if (!ok) return;
          state.pendingFileActions[actionKey] = true;
          renderJobs();
          try {
            await api(`/api/transfer/jobs/${id}/files/abandon?nodeId=${nodeId}`, { method: 'POST', body: { path: rel } });
            toast('已放弃该文件');
          } finally {
            delete state.pendingFileActions[actionKey];
            await loadJobs();
          }
        }
      } else if (act === 'stop') { await api(`/api/transfer/jobs/${id}/stop?nodeId=${nodeId}`, { method: 'POST' }); toast('已发送停止信号'); await loadJobs(); }
      else if (act === 'delete') {
        if (!(await uiConfirm({ title: '删除传输任务', message: `确定删除任务「${job ? job.name : id}」？`, sub: '任务运行记录与断点会一并清理；历史传输快照仍会保留。', confirmText: '删除任务', danger: true }))) return;
        await api(`/api/transfer/jobs/${id}?nodeId=${nodeId}`, { method: 'DELETE' }); toast('任务已删除'); await loadJobs();
      } else if (act === 'forget') {
        const ok = await uiConfirm({ title: '重置记录', message: `确定清空任务「${job ? job.name : id}」的已完成与忽略记录？`, sub: '仅清空完成/忽略记录，不影响历史传输快照；下次运行会重新扫描目标目录与源目录。', confirmText: '重置记录', danger: true });
        if (!ok) return;
        await api(`/api/transfer/jobs/${id}/forget?nodeId=${nodeId}`, { method: 'POST' });
        toast('完成记录已清空'); await loadJobs();
      } else if (act === 'runs') { await openJobRuns(job, nodeId); }
    } catch (err) { toast(err.message, true); }
  });
  on('#jobsList', 'change', e => {
    const sel = e.target.closest('[data-queue-page-size]'); if (!sel) return;
    const size = Number(sel.value);
    if (![10, 20, 50, 100].includes(size)) return;
    state.queueDefaultPageSize = size;
    try { localStorage.setItem('q2s-queue-page-size', String(size)); } catch (_) {}
    const key = queueKeyFromBtn(sel);
    const pg = queuePager(key, sel.dataset.queueTab || 'running');
    pg.pageSize = size; pg.page = 1;
    renderJobs();
  });
  function queueJumpPage(input) {
    if (!input) return;
    const key = queueKeyFromBtn(input);
    const pg = queuePager(key, input.dataset.queueTab || 'running');
    pg.page = Math.max(1, Math.floor(Number(input.value)) || 1);
    renderJobs();
  }
  on('#jobsList', 'change', e => {
    const inp = e.target.closest('[data-queue-page-input]'); if (inp) queueJumpPage(inp);
  });
  on('#jobsList', 'keydown', e => {
    if (e.key !== 'Enter') return;
    const inp = e.target.closest('[data-queue-page-input]'); if (!inp) return;
    e.preventDefault(); queueJumpPage(inp);
  });
  function runTriggerLabel(t) {
    return ({ manual: '手动运行', cron: '定时触发', startup: '启动触发', resume: '续传', fresh: '从头开始', delete: '删除前', run: '运行' }[t] || t || '—');
  }
  function transferCell(it) {
    if (!it) return '';
    if (it.rapid) return '<span class="speed-badge rapid">⚡ 秒传</span>';
    const bits = [];
    if (it.downloadSpeed > 0) bits.push('⬇ ' + fmtSpeed(it.downloadSpeed));
    if (it.uploadSpeed > 0) bits.push('⬆ ' + fmtSpeed(it.uploadSpeed));
    return bits.length ? `<span class="mono small">${bits.join(' → ')}</span>` : '';
  }
  function stopJobRunsTimer() {
    const ctx = state.jobRuns;
    if (ctx && ctx.timer) { clearInterval(ctx.timer); ctx.timer = null; }
  }
  function closeJobRuns() {
    stopJobRunsTimer();
    state.jobRuns = null;
  }
  function jobRunLogsHtml(entries) {
    return (entries || []).map(e => {
      const lv = (e.level || 'INFO').toLowerCase();
      const cls = lv === 'error' ? 'error' : lv === 'warn' ? 'warn' : '';
      const t = new Date(e.time * 1000);
      const p = x => String(x).padStart(2, '0');
      return `<span class="${cls}">[${p(t.getHours())}:${p(t.getMinutes())}:${p(t.getSeconds())}] ${esc(e.message)}</span>`;
    }).join('\n');
  }
  async function fetchJobRunLogs(ctx) {
    if (!ctx || !ctx.selectedId) return;
    const runId = ctx.selectedId;
    if (ctx.logsRunId !== runId) { ctx.logsRunId = runId; ctx.logsSince = 0; ctx.logHtml = ''; }
    const pre = $('#jobRunLogs');
    try {
      const res = await api(`/api/transfer/jobs/${ctx.jobId}/logs?nodeId=${ctx.nodeId}&runId=${runId}&since=${ctx.logsSince}`);
      if (state.jobRuns !== ctx || ctx.selectedId !== runId) return;
      const entries = res.entries || [];
      if (entries.length) {
        const el = $('#jobRunLogs');
        const stick = !el || el.scrollTop + el.clientHeight >= el.scrollHeight - 30;
        const html = jobRunLogsHtml(entries);
        ctx.logHtml = (ctx.logHtml ? ctx.logHtml + '\n' : '') + html;
        if (el) { el.innerHTML = ctx.logHtml; if (stick) el.scrollTop = el.scrollHeight; }
      }
      ctx.logsSince = Number(res.last) || ctx.logsSince;
    } catch (_) { /* keep previous logs */ }
    const el = $('#jobRunLogs');
    if (el && !el.innerHTML && !ctx.logHtml) el.textContent = '暂无日志';
    void pre;
  }
  function renderJobRunsList(ctx) {
    const box = $('#jobRunsList'); if (!box) return;
    if (!ctx.runs.length) { box.innerHTML = '<div class="empty-card">还没有运行记录</div>'; return; }
    box.innerHTML = ctx.runs.map(r => {
      const cur = Number(r.id) === Number(ctx.selectedId);
      const dur = r.finishedAt ? (r.finishedAt - r.startedAt) : (r.live ? Math.floor(Date.now() / 1000) - r.startedAt : 0);
      return `<button type="button" class="job-run-row${cur ? ' active' : ''}" data-run-select="${r.id}">
        <div class="job-run-row-head">${badge(r.live ? 'running' : r.status)} <b>#${r.id}</b> <span class="muted small">${fmtTime(r.startedAt)}</span></div>
        <div class="muted small">耗时 ${fmtDuration(dur)} · 成功 ${r.ok} / 跳过 ${r.skipped} / 失败 ${r.failed} · ${fmtBytes(r.bytes)}</div>
        ${r.error ? `<div class="error-text small">${esc(r.error)}</div>` : ''}
      </button>`;
    }).join('');
  }
  function renderJobRunsDetail(ctx) {
    const box = $('#jobRunsDetail'); if (!box) return;
    const r = ctx.runs.find(x => Number(x.id) === Number(ctx.selectedId));
    if (!r) { box.innerHTML = '<div class="empty-card">请选择左侧运行记录</div>'; return; }
    const live = r.live;
    const dur = r.finishedAt ? (r.finishedAt - r.startedAt) : (live ? Math.floor(Date.now() / 1000) - r.startedAt : 0);
    const liveFiles = live && live.files && live.files.length ? live.files : null;
    const files = liveFiles
      ? liveFiles.map(f => ({
          name: f.name, sourcePath: f.path, size: f.size, status: f.status, progress: f.progress,
          downloadSpeed: f.downSpeed || 0, uploadSpeed: f.upSpeed || 0, rapid: f.rapid,
          error: f.detail || '',
        }))
      : (r.items || []);
    const fileRows = files.length ? `<div class="table-wrap job-runs-table"><table>
      <thead><tr><th>文件</th><th>状态</th><th>大小</th><th>进度</th><th>传输</th><th>说明</th></tr></thead>
      <tbody>${files.map(it => `<tr>
        <td class="mono">${esc(it.name || '')}<div class="muted small">${esc(it.sourcePath || '')}</div></td>
        <td>${badge(it.status)}</td>
        <td class="num">${fmtBytes(it.size || 0)}</td>
        <td class="num">${it.progress || 0}%</td>
        <td>${transferCell(it)}</td>
        <td class="muted small">${esc(it.error || '')}</td>
      </tr>`).join('')}</tbody></table></div>` : '<div class="empty-card">暂无文件明细（任务可能尚未扫描到文件）</div>';
    box.innerHTML = `<div class="run-summary job-run-summary">
        <div><b>${badge(live ? 'running' : r.status)}</b><span>状态</span></div>
        <div><b>${esc(runTriggerLabel(r.trigger))}</b><span>触发方式</span></div>
        <div><b>${fmtDuration(dur)}</b><span>耗时</span></div>
        <div><b>${r.total || 0}</b><span>文件总数</span></div>
        <div><b>${r.ok || 0}</b><span>成功</span></div>
        <div><b>${r.skipped || 0}</b><span>跳过</span></div>
        <div><b>${r.failed || 0}</b><span>失败</span></div>
        <div><b>${fmtBytes(r.bytes || 0)}</b><span>流量</span></div>
      </div>
      ${r.error ? `<p class="error-text">${esc(r.error)}</p>` : ''}
      ${live ? `<div class="card-progress job-run-live">
        <div class="progress-row"><span class="muted small">${esc([phaseLabel(live.phase), live.current || ''].filter(Boolean).join(' ') || '准备中…')}${etaText(live.eta)}</span><b class="progress-pct">${Math.round(live.progress || 0)}%</b></div>
        <div class="progress"><i style="width:${Math.max(0, Math.min(100, live.progress || 0))}%"></i></div>
        ${liveSpeedBadges(live) ? `<div class="live-row" style="margin-top:6px">${liveSpeedBadges(live)}</div>` : ''}
      </div>` : ''}
      ${fileRows}
      <div class="job-run-logs-wrap">
        <div class="card-head between"><span>运行日志</span><span class="muted small">运行中每 2 秒自动增量刷新</span></div>
        <pre id="jobRunLogs" class="logs">${ctx.logHtml || ''}</pre>
      </div>`;
  }
  async function loadJobRuns(ctx) {
    if (!ctx || state.jobRuns !== ctx) return;
    try {
      const runs = (await api(`/api/transfer/jobs/${ctx.jobId}/runs?nodeId=${ctx.nodeId}`)) || [];
      if (state.jobRuns !== ctx) return;
      ctx.runs = runs;
      if (!runs.length) {
        ctx.selectedId = 0;
        renderJobRunsList(ctx);
        $('#jobRunsDetail').innerHTML = '<div class="empty-card">还没有运行记录</div>';
        stopJobRunsTimer();
        return;
      }
      if (!runs.some(r => Number(r.id) === Number(ctx.selectedId))) {
        ctx.selectedId = Number(runs[0].id);
        ctx.logsRunId = 0; ctx.logsSince = 0; ctx.logHtml = '';
      }
      renderJobRunsList(ctx);
      renderJobRunsDetail(ctx);
      await fetchJobRunLogs(ctx);
      if (!runs.some(r => r.live)) stopJobRunsTimer();
    } catch (err) {
      if (state.jobRuns === ctx) $('#jobRunsDetail').innerHTML = `<div class="error-text">${esc(err.message)}</div>`;
    }
  }
  async function openJobRuns(job, nodeId) {
    stopJobRunsTimer();
    const ctx = {
      jobId: Number(job ? job.id : 0), nodeId: Number(nodeId), jobName: job ? job.name : '',
      runs: [], selectedId: 0, logsRunId: 0, logsSince: 0, logHtml: '', timer: null,
    };
    state.jobRuns = ctx;
    $('#jobRunsTitle').textContent = '运行记录 · ' + ctx.jobName;
    $('#jobRunsList').innerHTML = '<span class="muted small">加载中…</span>';
    $('#jobRunsDetail').innerHTML = '';
    showModal('jobRunsModal');
    await loadJobRuns(ctx);
    if (state.jobRuns === ctx && ctx.runs.some(r => r.live) && !ctx.timer) {
      ctx.timer = setInterval(() => { if (state.jobRuns === ctx) loadJobRuns(ctx); else stopJobRunsTimer(); }, 2000);
    }
  }
  on('#jobRunsList', 'click', e => {
    const row = e.target.closest('[data-run-select]'); if (!row) return;
    const ctx = state.jobRuns; if (!ctx) return;
    const id = Number(row.dataset.runSelect);
    if (ctx.selectedId === id) return;
    ctx.selectedId = id;
    ctx.logsRunId = 0; ctx.logsSince = 0; ctx.logHtml = '';
    renderJobRunsList(ctx);
    renderJobRunsDetail(ctx);
    fetchJobRunLogs(ctx);
  });
  // remote directory picker for transfer task form
  document.addEventListener('click', e => {
    const b = e.target.closest('[data-remote-browse]'); if (!b) return;
    openRemoteDir(b.dataset.remoteBrowse, b.dataset.cloud || 'quark');
  });
  async function openRemoteDir(fieldId, cloud) {
    const nodeId = Number($('#jobNode').value) || 0;
    if (!nodeId) { toast('请先选择执行 VPS 节点', true); return; }
    const accountId = Number((cloud === 'tianyi' ? $('#jobTianyiAccount') : $('#jobQuarkAccount')).value) || 0;
    const start = ($('#' + fieldId).value || '').trim();
    state.remoteDir = { fieldId, cloud, nodeId, accountId, path: start, fid: '', fidByPath: {}, seq: 0 };
    $('#remoteDirTitle').textContent = (cloud === 'tianyi' ? '选择天翼目录' : '选择夸克目录');
    showModal('remoteDirModal');
    loadRemoteDir();
  }
  async function loadRemoteDir(force = false) {
    const d = state.remoteDir; if (!d) return;
    const seq = d.seq = (d.seq || 0) + 1;
    const box = $('#remoteDirList'), crumb = $('#remoteDirCrumb');
    box.innerHTML = '<div class="empty-state muted small">读取中…</div>';
    $('#remoteDirError').textContent = '';
    const parts = [''];
    (d.path || '').split('/').filter(Boolean).forEach(seg => parts.push(seg));
    crumb.innerHTML = parts.map((seg, i) => {
      const p = '/' + parts.slice(1, i + 1).join('/');
      return `<button type="button" data-remote-crumb="${esc(p || '/')}">${esc(seg || '根目录')}</button>`;
    }).join('<span>/</span>');
    try {
      let url = `/api/transfer/browse?nodeId=${d.nodeId}&cloud=${encodeURIComponent(d.cloud)}`;
      if (d.accountId) url += `&accountId=${d.accountId}`;
      if (d.fid) url += `&fid=${encodeURIComponent(d.fid)}`;
      else if (d.path) url += `&path=${encodeURIComponent(d.path)}`;
      if (force) url += '&refresh=1';
      const entries = await apiWithRetry(url, { timeoutMs: BROWSE_TIMEOUT_MS });
      if (state.remoteDir !== d || seq !== d.seq) return;
      const dirs = (entries || []).filter(x => x.isDir);
      const base = (d.path === '' || d.path === '/') ? '' : d.path.replace(/\/$/, '');
      d.fidByPath = d.fidByPath || {};
      dirs.forEach(x => { if (x.id) d.fidByPath[base + '/' + x.name] = x.id; });
      box.innerHTML = dirs.length ? dirs.map(x => `<div class="dir-row"><span>📁</span><span class="dname" data-remote-enter="${esc(x.name)}" data-remote-id="${esc(x.id || '')}">${esc(x.name)}</span></div>`).join('') : '<div class="empty-state muted small" style="padding:16px">此目录为空</div>';
    } catch (err) {
      if (state.remoteDir !== d || seq !== d.seq) return;
      $('#remoteDirError').textContent = err.message;
      box.innerHTML = `<div class="empty-state muted small" style="padding:16px">${esc(err.message)} <button type="button" class="btn small ghost" data-remote-retry="1">重试</button></div>`;
    }
  }
  on('#remoteDirCrumb', 'click', e => {
    const b = e.target.closest('[data-remote-crumb]'); if (!b || !state.remoteDir) return;
    const d = state.remoteDir;
    const p = b.dataset.remoteCrumb;
    d.path = p === '/' ? '' : p;
    const key = d.path || '/';
    d.fid = (d.fidByPath && d.fidByPath[key]) || '';
    loadRemoteDir();
  });
  on('#remoteDirList', 'click', e => {
    if (!state.remoteDir) return;
    if (e.target.closest('[data-remote-retry]')) { loadRemoteDir(); return; }
    const el = e.target.closest('[data-remote-enter]'); if (!el) return;
    const d = state.remoteDir;
    const name = el.dataset.remoteEnter;
    d.path = (d.path === '' || d.path === '/' ? '' : d.path) + '/' + name;
    d.fid = el.dataset.remoteId || '';
    loadRemoteDir();
  });
  on('#remoteDirPickBtn', 'click', () => {
    const d = state.remoteDir; if (!d) return;
    if (!d.path || d.path === '/') { toast('不能选择根目录，请进入一个目录', true); return; }
    const el = $('#' + d.fieldId); if (el) el.value = d.path;
    hideModal('remoteDirModal');
  });


  // ---------- transfer snapshots ----------
  function snapshotUnix(s) {
    if (s && s.createdAt) {
      const d = new Date(s.createdAt);
      if (!isNaN(d.getTime())) return Math.floor(d.getTime() / 1000);
    }
    return Number((s && s.startedAt) || 0);
  }
  function snapshotDuration(s) {
    const a = Number(s.startedAt || 0), b = Number(s.finishedAt || 0);
    return b > a ? b - a : 0;
  }
  function snapshotKey(s) {
    return `${Number(s && s.nodeId) || 0}:${Number(s && s.id) || 0}`;
  }
  function selectedSnapshots() {
    return state.snapshots.filter(s => state.snapshotSelected.has(snapshotKey(s)));
  }
  function syncSnapshotSelectionUI() {
    const visible = state.snapshots || [];
    const selected = selectedSnapshots();
    const all = $('#snapshotSelectAll');
    if (all) {
      all.disabled = !visible.length;
      all.checked = visible.length > 0 && selected.length === visible.length;
      all.indeterminate = selected.length > 0 && selected.length < visible.length;
    }
    const btn = $('#snapshotBatchDeleteBtn');
    if (btn) {
      btn.disabled = !selected.length;
      btn.textContent = selected.length ? `批量删除 (${selected.length})` : '批量删除';
    }
  }
  function transferSnapshotDelete(id, nodeId, snap) {
    return uiConfirm({
      title: '删除传输快照',
      message: `确定删除传输快照「${snap ? (snap.jobName || '未知任务') : id}」？`,
      sub: `节点：${snap && snap.nodeName ? snap.nodeName : ('节点 #' + nodeId)} · 运行时间：${fmtTime(snap ? snapshotUnix(snap) : 0)} · 仅删除该历史快照，不影响传输任务、运行记录及已完成记录；删除后无法恢复。`,
      confirmText: '确认删除', danger: true,
    });
  }
  function renderSnapshots() {
    const box = $('#snapshotsList'); if (!box) return;
    if (!state.snapshots.length) {
      box.innerHTML = '<div class="empty-card">暂无传输快照。传输任务至少有文件成功传输后会在对应节点自动生成快照。</div>';
      syncSnapshotSelectionUI();
      return;
    }
    box.innerHTML = state.snapshots.map(s => {
      const nodeLabel = s.nodeName || ('节点 #' + s.nodeId);
      const target = s.status === 'config' ? '删除前配置快照' : '';
      const key = snapshotKey(s);
      const checked = state.snapshotSelected.has(key);
      return `<div class="job-card snapshot-card${checked ? ' selected' : ''}" data-snapshot-id="${s.id}" data-node-id="${s.nodeId || 0}">
        <label class="snapshot-select" title="选择快照">
          <input type="checkbox" data-snap-select="1" data-id="${s.id}" data-node-id="${s.nodeId || 0}" ${checked ? 'checked' : ''}>
        </label>
        <div>
          <div class="job-title">${esc(s.jobName || '未知任务')}
            <span class="job-node-tag">🖥 ${esc(nodeLabel)}</span>
            ${badge(s.status)}
            <span class="badge">${esc(runTriggerLabel(s.trigger))}</span>
            ${target ? `<span class="muted small">${esc(target)}</span>` : ''}
          </div>
          <div class="job-meta">
            <span>🕒 ${fmtTime(snapshotUnix(s))}</span>
            <span>⏱ 耗时 ${fmtDuration(snapshotDuration(s))}</span>
            <span>📄 总数 ${s.total || 0}</span>
            <span>✅ ${s.ok || 0}</span>
            <span>⏭ ${s.skipped || 0}</span>
            <span>❌ ${s.failed || 0}</span>
            <span>📦 ${fmtBytes(s.bytes || 0)}</span>
            ${s.error ? `<span class="error-text">${esc(s.error)}</span>` : ''}
          </div>
        </div>
        <div class="job-actions">
          <button class="btn small ghost" data-snap-act="view" data-id="${s.id}" data-node-id="${s.nodeId || 0}">查看详情</button>
          <button class="btn small danger" data-snap-act="delete" data-id="${s.id}" data-node-id="${s.nodeId || 0}">删除快照</button>
        </div>
      </div>`;
    }).join('');
    syncSnapshotSelectionUI();
  }
  async function loadSnapshots() {
    try {
      const nodeId = Number(state.snapshotNodeFilter || 0);
      const list = await api('/api/transfer/snapshots' + (nodeId > 0 ? `?nodeId=${nodeId}` : ''));
      state.snapshots = list || [];
      const visibleKeys = new Set(state.snapshots.map(snapshotKey));
      state.snapshotSelected = new Set(Array.from(state.snapshotSelected).filter(k => visibleKeys.has(k)));
      renderSnapshots();
    } catch (err) {
      state.snapshots = [];
      state.snapshotSelected = new Set();
      syncSnapshotSelectionUI();
      const box = $('#snapshotsList'); if (box) box.innerHTML = `<div class="empty-card">${esc(err.message)}</div>`;
    }
  }
  function runConfigHtml(task, run) {
    if (!task) return '';
    const mode = task.triggerMode === 'cron' ? ('cron: ' + (task.cron || '—')) : (task.intervalMinutes === 0 ? '持续监控' : ('每 ' + (task.intervalMinutes || '—') + ' 分钟'));
    const rows = [
      ['夸克源目录', task.sourcePath || '—'], ['天翼目标目录', task.targetPath || '—'],
      ['视频扩展名', task.exts || '默认'], ['包含规则', task.includeRules || '无'],
      ['上传线程', String(task.threads || 8)], ['并行文件数', String(task.fileParallel || 4)],
      ['运行方式', mode],
      ['完成后删除源', task.deleteSource ? '是' : '否'],
      ['逐层清理空目录', task.cleanupDirs ? '是' : '否'],
      ['外部追更门控', task.externalGate ? '是' : '否'],
      ['启用洗码', task.washEnabled ? '是' : '否'],
      ['跳过已有 CAS', task.skipExistingCas ? '是' : '否'],
    ];
    return `<div class="card snapshot-config"><div class="card-head">任务配置快照</div><div class="snapshot-config-grid">${rows.map(([k, v]) => `<div><span class="muted small">${esc(k)}</span><b>${esc(v)}</b></div>`).join('')}</div></div>`;
  }
  function renderTransferSnapshot(detail) {
    const snap = detail || {};
    const data = snap.data || {};
    const run = data.run || snap;
    const files = data.files || [];
    const dur = run.finishedAt ? (new Date(run.finishedAt) - new Date(run.startedAt)) / 1000 : 0;
    const durationSec = Number.isFinite(dur) && dur > 0 ? dur : snapshotDuration(snap);
    const fileTable = files.length ? `<div class="table-wrap job-runs-table"><table>
      <thead><tr><th>文件</th><th>状态</th><th>大小</th><th>进度</th><th>传输</th><th>说明</th></tr></thead>
      <tbody>${files.map(it => `<tr>
        <td class="mono">${esc(it.name || '')}<div class="muted small">${esc(it.sourcePath || '')}</div></td>
        <td>${badge(it.status)}</td>
        <td class="num">${fmtBytes(it.size || 0)}</td>
        <td class="num">${it.progress || 0}%</td>
        <td>${transferCell({ downloadSpeed: it.downloadSpeed, uploadSpeed: it.uploadSpeed, rapid: it.rapid })}</td>
        <td class="muted small">${esc(it.error || '')}</td>
      </tr>`).join('')}</tbody></table></div>` : '<div class="empty-card">该快照未包含文件明细（删除前配置快照或运行未扫描到文件）</div>';
    $('#transferSnapshotBody').innerHTML = `<div class="run-summary job-run-summary">
        <div><b>${badge(snap.status)}</b><span>状态</span></div>
        <div><b>${esc(runTriggerLabel(snap.trigger))}</b><span>触发方式</span></div>
        <div><b>${fmtDuration(durationSec)}</b><span>耗时</span></div>
        <div><b>${snap.total || 0}</b><span>文件总数</span></div>
        <div><b>${snap.ok || 0}</b><span>成功</span></div>
        <div><b>${snap.skipped || 0}</b><span>跳过</span></div>
        <div><b>${snap.failed || 0}</b><span>失败</span></div>
        <div><b>${fmtBytes(snap.bytes || 0)}</b><span>流量</span></div>
      </div>
      ${snap.error ? `<p class="error-text">${esc(snap.error)}</p>` : ''}
      ${runConfigHtml(data.task, run)}
      <div class="card snapshot-files"><div class="card-head">文件明细</div>${fileTable}</div>`;
  }
  async function openTransferSnapshot(id, nodeId) {
    try {
      const detail = await api(`/api/transfer/snapshots/${id}?nodeId=${nodeId}`);
      const snap = state.snapshots.find(x => Number(x.id) === Number(id) && Number(x.nodeId) === Number(nodeId)) || {};
      detail.nodeId = Number(nodeId);
      detail.nodeName = snap.nodeName || ('节点 #' + nodeId);
      state.snapshotDetail = detail;
      $('#transferSnapshotTitle').textContent = `传输快照 · ${detail.jobName || snap.jobName || id}`;
      renderTransferSnapshot(detail);
      showModal('transferSnapshotModal');
    } catch (err) { toast(err.message, true); }
  }
  async function deleteTransferSnapshot(id, nodeId, snap) {
    if (!(await transferSnapshotDelete(id, nodeId, snap))) return false;
    try {
      await api(`/api/transfer/snapshots/${id}?nodeId=${nodeId}`, { method: 'DELETE' });
      if (state.snapshotDetail && Number(state.snapshotDetail.id) === Number(id) && Number(state.snapshotDetail.nodeId) === Number(nodeId)) {
        state.snapshotDetail = null;
        hideModal('transferSnapshotModal');
      }
      toast('快照已删除');
      await loadSnapshots();
      return true;
    } catch (err) { toast(err.message, true); return false; }
  }
  function snapshotBatchDeleteConfirm(items) {
    const nodes = Array.from(new Set(items.map(s => s.nodeName || ('节点 #' + s.nodeId))));
    return uiConfirm({
      title: '批量删除传输快照',
      message: `确定删除选中的 ${items.length} 条传输快照？`,
      sub: `涉及节点：${nodes.join('、')} · 仅删除历史快照，不影响传输任务、运行记录及已完成记录；删除后无法恢复。`,
      confirmText: `删除 ${items.length} 条`, danger: true,
    });
  }
  async function deleteSnapshotsBatch() {
    const selected = selectedSnapshots();
    if (!selected.length) return;
    if (!(await snapshotBatchDeleteConfirm(selected))) return;
    const items = selected.map(s => ({ nodeId: Number(s.nodeId) || 0, id: Number(s.id) || 0 }));
    try {
      const res = await api('/api/transfer/snapshots/batch-delete', { method: 'POST', body: { items } });
      const failedKeys = new Set();
      const errors = [];
      for (const r of (res.results || [])) {
        if (!r.error) continue;
        errors.push(`${r.nodeName || ('节点 #' + r.nodeId)}: ${r.error}`);
        for (const s of selected) {
          if (Number(s.nodeId) === Number(r.nodeId)) failedKeys.add(snapshotKey(s));
        }
      }
      const detail = state.snapshotDetail;
      if (detail) {
        const failedDetail = (res.results || []).some(r => r.error && Number(r.nodeId) === Number(detail.nodeId));
        if (!failedDetail) {
          state.snapshotDetail = null;
          hideModal('transferSnapshotModal');
        }
      }
      state.snapshotSelected = failedKeys;
      await loadSnapshots();
      if (errors.length) {
        toast(`已删除 ${res.deleted || 0} 条，部分失败：${errors.join('；')}`, true);
      } else {
        toast(`已删除 ${res.deleted || items.length} 条快照`);
      }
    } catch (err) { toast(err.message, true); }
  }
  on('#snapshotNodeFilter', 'change', () => {
    state.snapshotNodeFilter = Number($('#snapshotNodeFilter').value) || 0;
    state.snapshotSelected = new Set();
    loadSnapshots();
  });
  on('#snapshotRefreshBtn', 'click', () => loadSnapshots());
  on('#snapshotSelectAll', 'change', () => {
    if ($('#snapshotSelectAll').checked) {
      state.snapshotSelected = new Set(state.snapshots.map(snapshotKey));
    } else {
      state.snapshotSelected = new Set();
    }
    renderSnapshots();
  });
  on('#snapshotBatchDeleteBtn', 'click', deleteSnapshotsBatch);
  on('#snapshotsList', 'change', e => {
    const cb = e.target.closest('[data-snap-select]'); if (!cb) return;
    const key = `${Number(cb.dataset.nodeId) || 0}:${Number(cb.dataset.id) || 0}`;
    if (cb.checked) state.snapshotSelected.add(key); else state.snapshotSelected.delete(key);
    const card = cb.closest('.snapshot-card');
    if (card) card.classList.toggle('selected', cb.checked);
    syncSnapshotSelectionUI();
  });
  on('#snapshotsList', 'click', async e => {
    if (e.target.closest('[data-snap-select]')) return;
    const btn = e.target.closest('[data-snap-act]'); if (!btn) return;
    const id = Number(btn.dataset.id), nodeId = Number(btn.dataset.nodeId);
    if (btn.dataset.snapAct === 'view') {
      await openTransferSnapshot(id, nodeId);
    } else if (btn.dataset.snapAct === 'delete') {
      const snap = state.snapshots.find(x => Number(x.id) === id && Number(x.nodeId) === nodeId);
      await deleteTransferSnapshot(id, nodeId, snap);
    }
  });
  on('#transferSnapshotExportBtn', 'click', () => {
    const d = state.snapshotDetail; if (!d) return;
    const blob = new Blob([JSON.stringify(d, null, 2)], { type: 'application/json' });
    const a = document.createElement('a'); a.href = URL.createObjectURL(blob); a.download = `189pic-transfer-snapshot-${d.id}.json`; a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
    toast('快照 JSON 已导出');
  });
  on('#transferSnapshotDeleteBtn', 'click', async () => {
    const d = state.snapshotDetail; if (!d) return;
    await deleteTransferSnapshot(d.id, d.nodeId, d);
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

  // ---------- back to top ----------
  const backToTop = $('#backToTopBtn');
  function syncBackToTop() { if (backToTop) backToTop.classList.toggle('show', window.scrollY > 280); }
  if (backToTop) backToTop.addEventListener('click', () => window.scrollTo({ top: 0, behavior: 'smooth' }));
  window.addEventListener('scroll', syncBackToTop, { passive: true });
  syncBackToTop();

  // ---------- boot ----------
  resetResourceSourceForm();
  setShareView(state.shareView);
  initTagPanels();
  (async () => { try { await api('/api/me'); showApp(); } catch (_) { showLogin(); } })();
})();
