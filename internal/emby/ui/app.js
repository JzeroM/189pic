(() => {
  'use strict';
  const $ = (s, r = document) => r.querySelector(s);
  const $$ = (s, r = document) => Array.from(r.querySelectorAll(s));
  const state = { accounts: [], roots: [], settings: null, status: null, qr: null, qrTimer: null, dirPicker: null, dirPickerAccountId: 0,
    res: { page: 1, pageSize: 50, q: '', path: '', scope: 'all', category: '', status: '', sort: 'updated_at', order: 'desc', items: [], total: 0, selected: new Set(), selectAllFiltered: false },
    org: { page: 1, pageSize: 50, q: '', path: '', scope: 'all', category: '', status: '', sort: 'updated_at', order: 'desc', items: [], total: 0, selected: new Set(), selectAllFiltered: false },
    playLogs: { after: 0, items: [], loading: false },
    tm: { token: null, record: null, results: [], selected: null, seasons: [], searchSeq: 0, batch: null } };
  const DEFAULT_CATEGORIES = ['华语电影','欧美电影','日韩电影','动画电影','其他电影','国产剧','港台剧','欧美剧','日韩剧','动漫','儿童','综艺','纪录片','其他剧集'];
  const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({ '&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;' }[c]));
  const fmtTime = ts => ts ? new Date(ts * 1000).toLocaleString() : '—';
  const fmtBytes = n => {
    n = Number(n) || 0;
    if (n < 1024) return n + ' B';
    const u = ['KiB','MiB','GiB','TiB']; let i = -1;
    do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
    return n.toFixed(2) + ' ' + u[i];
  };
  function toast(msg, bad) {
    const el = $('#toast'); if (!el) return;
    el.innerHTML = `<span class="toast-icon">${bad ? '✕' : '✓'}</span><span>${esc(msg)}</span>`;
    el.className = 'toast' + (bad ? ' bad' : '');
    clearTimeout(el._t); el._t = setTimeout(() => el.classList.add('hidden'), 3200);
  }
  // Unified custom confirm / prompt dialog (replaces browser confirm/prompt).
  let uiDialogResolve = null;
  let uiDialogMode = 'confirm';
  function uiDialogFinish(value) {
    const dlg = $('#uiDialog'); if (!dlg || dlg.classList.contains('hidden')) return;
    dlg.classList.add('hidden');
    uiDialogMode = 'confirm';
    const r = uiDialogResolve; uiDialogResolve = null;
    if (r) r(value);
  }
  function uiDialogOpen(opts) {
    return new Promise(resolve => {
      if (uiDialogResolve) { const prev = uiDialogResolve; uiDialogResolve = null; prev(uiDialogMode === 'confirm' ? false : null); }
      uiDialogResolve = resolve;
      const dlg = $('#uiDialog');
      const isPrompt = !!opts.input;
      uiDialogMode = isPrompt ? 'prompt' : 'confirm';
      $('#uiDialogTitle').textContent = opts.title || (isPrompt ? '输入' : '确认操作');
      const sub = $('#uiDialogSubtitle');
      sub.textContent = opts.subtitle || '';
      sub.classList.toggle('hidden', !opts.subtitle);
      $('#uiDialogMessage').textContent = opts.message || '';
      const detailEl = $('#uiDialogDetail');
      if (Array.isArray(opts.detail) && opts.detail.length) {
        detailEl.innerHTML = '<ul>' + opts.detail.map(x => `<li>${esc(x)}</li>`).join('') + '</ul>';
      } else {
        detailEl.textContent = typeof opts.detail === 'string' ? opts.detail : '';
      }
      detailEl.classList.toggle('hidden', !detailEl.innerHTML);
      const inputWrap = $('#uiDialogInputWrap');
      inputWrap.classList.toggle('hidden', !isPrompt);
      if (isPrompt) {
        const inp = opts.input || {};
        $('#uiDialogInputLabel').textContent = inp.label || '请输入';
        const input = $('#uiDialogInput');
        input.placeholder = inp.placeholder || '';
        input.value = inp.value || '';
        $('#uiDialogError').textContent = '';
      }
      const ok = $('#uiDialogConfirm');
      ok.textContent = opts.confirmText || (isPrompt ? '确定' : '确认');
      ok.className = 'btn ' + (opts.danger ? 'danger' : 'primary');
      const cancel = $('#uiDialogCancel');
      cancel.textContent = opts.cancelText || '取消';
      cancel.classList.toggle('hidden', !!opts.hideCancel);
      dlg.dataset.mode = uiDialogMode;
      dlg.dataset.danger = opts.danger ? '1' : '0';
      dlg.classList.remove('hidden');
      setTimeout(() => {
        if (isPrompt) { const input = $('#uiDialogInput'); input.focus(); input.select(); }
        else if (opts.danger) cancel.focus(); else ok.focus();
      }, 30);
    });
  }
  function uiConfirm(opts) {
    return uiDialogOpen(Object.assign({}, opts, { input: null })).then(v => v === true);
  }
  function uiPrompt(opts) {
    return uiDialogOpen(Object.assign({}, opts, { input: opts.input || { label: opts.label || '' }, danger: false }))
      .then(v => (v === true ? $('#uiDialogInput').value.trim() : v));
  }
  function uiDialogSubmit() {
    const dlg = $('#uiDialog');
    if (uiDialogMode === 'confirm') { uiDialogFinish(true); return; }
    const input = $('#uiDialogInput');
    const raw = input.value.trim();
    const errEl = $('#uiDialogError');
    if (!raw) { errEl.textContent = '内容不能为空'; input.focus(); return; }
    if (/[\\/]/.test(raw) || raw === '.' || raw === '..') { errEl.textContent = '名称不能包含斜杠或为 . / ..'; input.focus(); return; }
    errEl.textContent = '';
    uiDialogFinish(raw);
  }
  $('#uiDialogConfirm').addEventListener('click', uiDialogSubmit);
  $('#uiDialogCancel').addEventListener('click', () => uiDialogFinish(uiDialogMode === 'confirm' ? false : null));
  $('#uiDialogClose').addEventListener('click', () => uiDialogFinish(uiDialogMode === 'confirm' ? false : null));
  $('#uiDialog').addEventListener('click', e => { if (e.target.id === 'uiDialog') uiDialogFinish(uiDialogMode === 'confirm' ? false : null); });
  $('#uiDialogInput').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); uiDialogSubmit(); } });
  document.addEventListener('keydown', e => {
    const dlg = $('#uiDialog');
    if (!dlg || dlg.classList.contains('hidden')) return;
    if (e.key === 'Escape') { e.preventDefault(); uiDialogFinish(uiDialogMode === 'confirm' ? false : null); }
    if (e.key === 'Enter' && uiDialogMode === 'confirm' && dlg.dataset.danger !== '1' && document.activeElement !== $('#uiDialogCancel')) {
      e.preventDefault(); uiDialogFinish(true);
    }
  });
  async function api(path, opts = {}) {
    const o = { headers: {}, ...opts };
    if (o.body && typeof o.body !== 'string') { o.body = JSON.stringify(o.body); o.headers['Content-Type'] = 'application/json'; }
    const res = await fetch(path, o);
    let data = null; try { data = await res.json(); } catch (_) {}
    if (res.status === 401 && path !== '/api/login') { showLogin(); throw new Error('未登录'); }
    if (!res.ok) throw new Error((data && data.error) || `请求失败 (${res.status})`);
    return data;
  }
  function showLogin() { $('#loginPage').classList.remove('hidden'); $('#app').classList.add('hidden'); }
  function showApp() { $('#loginPage').classList.add('hidden'); $('#app').classList.remove('hidden'); loadAll(); }
  async function loadAll() { await Promise.all([loadSettings(), loadAccounts(), loadRoots(), loadStatus(), loadResources(), loadOrganizerRecords(), loadBlocked()]); }

  // theme (light/dark, persisted; follows system preference on first visit)
  const THEME_KEY = '189pic-emby-theme';
  function applyTheme(t) {
    document.documentElement.dataset.theme = t;
    const btn = $('#themeToggle');
    if (btn) btn.textContent = t === 'dark' ? '☀️ 浅色' : '🌙 深色';
  }
  let currentTheme = localStorage.getItem(THEME_KEY) || (window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light');
  applyTheme(currentTheme);
  const themeToggleBtn = $('#themeToggle');
  if (themeToggleBtn) themeToggleBtn.addEventListener('click', () => {
    currentTheme = currentTheme === 'dark' ? 'light' : 'dark';
    localStorage.setItem(THEME_KEY, currentTheme);
    applyTheme(currentTheme);
  });

  // tabs
  $$('#tabs .tab').forEach(btn => btn.addEventListener('click', () => {
    $$('#tabs .tab').forEach(b => b.classList.toggle('active', b === btn));
    $$('.tab-panel').forEach(p => p.classList.toggle('active', p.id === 'tab-' + btn.dataset.tab));
    if (btn.dataset.tab === 'status') loadStatus();
    if (btn.dataset.tab === 'resources') loadResources();
    if (btn.dataset.tab === 'organize') loadOrganizerRecords();
    if (btn.dataset.tab === 'blocked') loadBlocked();
    if (btn.dataset.tab === 'playlogs') loadPlayLogs(true);
  }));

  // login
  $('#loginForm').addEventListener('submit', async e => {
    e.preventDefault(); $('#loginError').textContent = '';
    try { await api('/api/login', { method: 'POST', body: { password: $('#loginPassword').value } }); showApp(); }
    catch (err) { $('#loginError').textContent = err.message; }
  });
  $('#logoutBtn').addEventListener('click', async () => { try { await api('/api/logout', { method: 'POST' }); } catch (_) {} showLogin(); });

  // status
  const kvRow = (label, valueHtml, cls = '') => `<div class="kv-item"><div class="kv-label">${esc(label)}</div><div class="kv-value ${cls}">${valueHtml}</div></div>`;
  async function loadStatus() {
    try {
      const st = await api('/api/status');
      state.status = st;
      const sc = st.scan || {};
      const c = st.counts || {};
      const s = st.settings || {};
      const scanText = sc.running ? '扫描中' : (sc.paused ? '已暂停' : '空闲');
      const budgetText = sc.rateLimited ? '已触发 429 退避' : (sc.limitHit ? '已达到本轮预算上限，将自动续扫' : '正常');
      const budgetCls = sc.rateLimited || sc.limitHit ? 'warn' : '';
      $('#statusCards').innerHTML = `
        <div class="card"><div class="muted small">扫描状态</div><div class="big">${scanText}</div><div class="muted small">${esc(sc.phase || '')}</div></div>
        <div class="card"><div class="muted small">最近扫描</div><div class="big">${fmtTime(sc.lastScanAt)}</div><div class="muted small">下次：${fmtTime(sc.nextScanAt)}</div></div>
        <div class="card"><div class="muted small">资源 / 失效 / 和谐</div><div class="big">${c.resources || 0} / ${c.missing || 0} / ${c.blocked || 0}</div><div class="muted small">目录记录 ${c.dirs || 0}</div></div>
        <div class="card"><div class="muted small">本轮目录 / 请求</div><div class="big">${sc.dirsScanned || 0} / ${sc.requests || 0}</div><div class="muted small">${sc.rateLimited ? '已触发 429 退避' : (sc.limitHit ? '已触发扫描预算，将自动续扫' : '预算内')}</div></div>
        <div class="card"><div class="muted small">新增 / 更新 / 缺失</div><div class="big">${sc.newResources || 0} / ${sc.updated || 0} / ${sc.missing || 0}</div><div class="muted small">错误 ${sc.errors || 0} · 无效 ${sc.invalid || 0}</div></div>`;
      $('#statusDiagnosticsGrid').innerHTML = [
        kvRow('当前状态', esc(scanText)),
        kvRow('扫描阶段', esc(sc.phase || '—')),
        kvRow('限流 / 预算', esc(budgetText), budgetCls),
        kvRow('最近扫描', esc(fmtTime(sc.lastScanAt))),
        kvRow('下次扫描', esc(fmtTime(sc.nextScanAt))),
        kvRow('本轮统计', esc(`目录 ${sc.dirsScanned || 0} · 请求 ${sc.requests || 0} · 新增 ${sc.newResources || 0} · 更新 ${sc.updated || 0} · 缺失 ${sc.missing || 0} · 无效 ${sc.invalid || 0} · 错误 ${sc.errors || 0}`)),
        kvRow('最近错误', sc.lastError ? `<span class="error-text">${esc(sc.lastError)}</span>` : '无'),
      ].join('');
      const strmDir = s.strmDir || '';
      const org = st.organize || {};
      const orgSum = st.organizeSummary || {};
      const tmdb = st.tmdb || {};
      const tmdbState = ({ ok: '正常', not_configured: '未配置', auth_error: 'API Key 错误', backoff: '退避中', retrying: '重试中' })[tmdb.state] || tmdb.state || '未知';
      const orgCounts = orgSum.counts || {};
      $('#statusDiagnosticsGrid').innerHTML = [
        kvRow('当前状态', esc(scanText)),
        kvRow('扫描阶段', esc(sc.phase || '—')),
        kvRow('限流 / 预算', esc(budgetText), budgetCls),
        kvRow('最近扫描', esc(fmtTime(sc.lastScanAt))),
        kvRow('下次扫描', esc(fmtTime(sc.nextScanAt))),
        kvRow('本轮统计', esc(`目录 ${sc.dirsScanned || 0} · 请求 ${sc.requests || 0} · 新增 ${sc.newResources || 0} · 更新 ${sc.updated || 0} · 缺失 ${sc.missing || 0} · 无效 ${sc.invalid || 0} · 错误 ${sc.errors || 0}`)),
        kvRow('最近错误', sc.lastError ? `<span class="error-text">${esc(sc.lastError)}</span>` : '无'),
        kvRow('TMDB 状态', esc(tmdbState) + (tmdb.lastError ? `<div class="muted small">${esc(tmdb.lastError)}</div>` : ''), tmdb.state === 'auth_error' ? 'bad' : ''),
        kvRow('整理状态', org.running ? '整理中' : '空闲'),
        kvRow('整理队列', esc(`${org.pending || 0} 项待处理 · 已整理 ${orgSum.counts?.organized || 0} · 待确认 ${orgSum.counts?.needs_confirm || 0} · TMDB等待 ${orgSum.counts?.pending_tmdb || 0}`)),
        kvRow('最近整理', org.lastRunAt ? esc(`${fmtTime(org.lastRunAt)} · 处理 ${org.processed || 0} · 新建 ${org.organized || 0} · 重建 ${org.relinked || 0} · 删除 ${org.removed || 0} · 失败 ${org.failed || 0}`) : '尚未运行'),
        kvRow('整理错误', org.lastError ? `<span class="error-text">${esc(org.lastError)}</span>` : '无'),
      ].join('');
      $('#statusConfigGrid').innerHTML = [
        kvRow('模块访问地址', esc(s.playBaseUrl || '—'), 'mono'),
        kvRow('Emby 后端地址', esc(s.backendUrl || '—'), 'mono'),
        kvRow('本地 STRM 输出目录', esc(strmDir || '—'), 'mono'),
        kvRow('天翼临时还原目录', esc(s.tempDir || '—'), 'mono'),
        kvRow('整理输出目录', esc(s.organizedDir || '—'), 'mono'),
        kvRow('天翼账号数量', esc(String(st.accounts ?? 0))),
        kvRow('扫描间隔', esc(`每 ${s.scanIntervalMinutes || 1} 分钟`)),
        kvRow('请求最小间隔', esc(`${s.requestIntervalMs ?? 0} 毫秒`)),
        kvRow('直链缓存', esc(`${s.directUrlCacheSeconds ?? 1800} 秒`)),
        kvRow('本轮扫描预算', esc(`目录 ${s.maxDirsPerScan || 0} / 请求 ${s.maxRequestsPerScan || 0} / 耗时 ${s.maxScanSeconds || 0} 秒`)),
        kvRow('Emby API Key', s.hasEmbyApiKey ? '已配置' : '未配置'),
        kvRow('TMDB API Key', s.hasTmdbApiKey ? '已配置' : '未配置'),
        kvRow('自动刷新 Emby 媒体库', s.embyAutoRefresh ? '已开启' : '已关闭'),
        kvRow('6666 严格 302 模式', s.embyStrictStream !== false ? '已开启（禁止回退 Emby 流式代理）' : '已关闭（允许回退 Emby）', s.embyStrictStream !== false ? '' : 'warn'),
        kvRow('内置整理', s.organizeEnabled ? '已启用' : '已关闭'),
      ].join('');
      $('#scanNowBtn').disabled = !!sc.running;
    } catch (err) { toast(err.message, true); }
  }
  $('#scanNowBtn').addEventListener('click', async () => {
    try { await api('/api/scan', { method: 'POST' }); toast('扫描已开始'); loadStatus(); }
    catch (err) { toast(err.message, true); }
  });
  $('#scanPauseBtn').addEventListener('click', async () => { try { await api('/api/scan/pause', { method: 'POST' }); toast('已暂停定时扫描'); loadStatus(); } catch (err) { toast(err.message, true); } });
  $('#scanResumeBtn').addEventListener('click', async () => { try { await api('/api/scan/resume', { method: 'POST' }); toast('已继续定时扫描'); loadStatus(); } catch (err) { toast(err.message, true); } });

  // accounts
  async function loadAccounts() {
    try { state.accounts = await api('/api/accounts') || []; renderAccounts(); fillRootAccounts(); }
    catch (err) { toast(err.message, true); }
  }
  function renderAccounts() {
    const box = $('#accountsList');
    if (!state.accounts.length) { box.innerHTML = '<div class="card empty-state">还没有天翼账号，请先添加并扫码登录。</div>'; return; }
    box.innerHTML = state.accounts.map(a => {
      const logged = !!a.loggedIn;
      const cls = a.status === 'error' ? 'bad' : (logged ? 'ok' : 'warn');
      let status = logged ? '已登录' : '未登录';
      if (a.status === 'error') status = '登录异常';
      if (a.status === 'unreachable') status = '连接异常';
      const meta = [];
      if (a.username) meta.push('天翼账号：' + esc(a.username));
      if (a.remark) meta.push('备注：' + esc(a.remark));
      meta.push('最近验证：' + fmtTime(a.lastCheckAt));
      if (a.lastError) meta.push('<span class="error-text">' + esc(a.lastError) + '</span>');
      return `<div class="card account-card">
        <div class="card-head">${a.isDefault ? '⭐ ' : ''}${esc(a.name)} <span class="badge ${cls}">${status}</span></div>
        <div class="muted small">${meta.join('<br>')}</div>
        <div class="row" style="margin-top:10px">
          <button class="btn primary small" data-acct-qr="${a.id}">${logged ? '重新扫码' : '扫码登录'}</button>
          <button class="btn small ghost" data-acct-test="${a.id}">测试连接</button>
          ${a.isDefault ? '' : `<button class="btn small ghost" data-acct-default="${a.id}">设为默认</button>`}
          <button class="btn small ghost" data-acct-edit="${a.id}">编辑</button>
          <button class="btn small danger" data-acct-del="${a.id}">删除</button>
        </div>
      </div>`;
    }).join('');
  }
  function fillRootAccounts() {
    const sel = $('#rootAccount'); if (!sel) return;
    const cur = sel.value;
    sel.innerHTML = state.accounts.length ? state.accounts.map(a => `<option value="${a.id}">${esc(a.name)}${a.isDefault ? '（默认）' : ''}${a.loggedIn ? '' : '（未登录）'}</option>`).join('') : '<option value="0">请先添加天翼账号</option>';
    if (cur && state.accounts.some(a => String(a.id) === cur)) sel.value = cur;
  }
  $('#accountResetBtn').addEventListener('click', () => { $('#accountId').value = ''; $('#accountName').value = ''; $('#accountRemark').value = ''; });
  $('#accountForm').addEventListener('submit', async e => {
    e.preventDefault();
    const id = $('#accountId').value;
    const payload = { name: $('#accountName').value.trim(), remark: $('#accountRemark').value.trim() };
    try {
      if (id) await api(`/api/accounts/${id}`, { method: 'PUT', body: payload });
      else await api('/api/accounts', { method: 'POST', body: payload });
      toast('账号已保存'); $('#accountResetBtn').click(); await loadAccounts();
    } catch (err) { toast(err.message, true); }
  });
  $('#accountsList').addEventListener('click', async e => {
    const btn = e.target.closest('button'); if (!btn) return;
    const id = btn.dataset.acctQr || btn.dataset.acctTest || btn.dataset.acctDefault || btn.dataset.acctEdit || btn.dataset.acctDel;
    const a = state.accounts.find(x => x.id === Number(id)); if (!a) return;
    try {
      if (btn.dataset.acctEdit !== undefined) { $('#accountId').value = a.id; $('#accountName').value = a.name; $('#accountRemark').value = a.remark || ''; return; }
      if (btn.dataset.acctDefault !== undefined) { await api(`/api/accounts/${a.id}/default`, { method: 'POST' }); toast('已设为默认'); await loadAccounts(); return; }
      if (btn.dataset.acctDel !== undefined) {
        if (!(await uiConfirm({ title: '删除天翼账号', message: `确定删除天翼账号「${a.name}」？`, detail: ['仅删除模块中保存的账号与登录状态', '不会删除天翼云盘里的任何文件'], confirmText: '删除账号', danger: true }))) return;
        await api(`/api/accounts/${a.id}`, { method: 'DELETE' }); toast('账号已删除'); await loadAccounts(); return;
      }
      if (btn.dataset.acctTest !== undefined) { toast('正在测试连接…'); await api(`/api/accounts/${a.id}/test`, { method: 'POST' }); toast('连接正常'); await loadAccounts(); return; }
      if (btn.dataset.acctQr !== undefined) openQR(a);
    } catch (err) { toast(err.message, true); }
  });
  function closeQR() {
    if (state.qrTimer) clearInterval(state.qrTimer);
    state.qrTimer = null; state.qr = null; $('#qrModal').classList.add('hidden');
  }
  async function startQR() {
    const a = state.qr; if (!a) return;
    $('#qrError').textContent = ''; $('#qrStatus').textContent = '正在获取二维码…'; $('#qrImg').removeAttribute('src');
    try {
      const r = await api(`/api/accounts/${a.id}/qr/start`, { method: 'POST' });
      $('#qrImg').src = r.image; $('#qrStatus').textContent = '请使用天翼云盘 App 扫码登录';
      if (state.qrTimer) clearInterval(state.qrTimer);
      state.qrTimer = setInterval(async () => {
        if (!state.qr) return;
        try {
          const p = await api(`/api/accounts/${a.id}/qr/poll`, { method: 'POST' });
          $('#qrStatus').textContent = p.message || ({ waiting: '等待扫码', scanned: '已扫码，请在手机上确认', success: '登录成功', expired: '二维码已过期，请刷新' }[p.status] || p.status);
          if (p.status === 'success') { closeQR(); toast('扫码登录成功'); loadAccounts(); }
          else if (p.status === 'expired' || p.status === 'error') { if (state.qrTimer) clearInterval(state.qrTimer); state.qrTimer = null; }
        } catch (err) { $('#qrError').textContent = err.message; }
      }, 1500);
    } catch (err) { $('#qrError').textContent = err.message; }
  }
  function openQR(a) { state.qr = a; $('#qrTitle').textContent = '天翼账号扫码登录 · ' + a.name; $('#qrModal').classList.remove('hidden'); startQR(); }
  $('#qrRefreshBtn').addEventListener('click', startQR);
  $('#qrCloseBtn').addEventListener('click', closeQR);
  $('#qrDoneBtn').addEventListener('click', closeQR);

  // tianyi directory picker
  function pickerAccountOptions(selectedId) {
    return state.accounts.map(a => `<option value="${a.id}" ${a.id === selectedId ? 'selected' : ''}>${esc(a.name)}${a.isDefault ? '（默认）' : ''}${a.loggedIn ? '' : '（未登录）'}</option>`).join('');
  }
  function renderPickerCrumb() {
    const p = state.dirPicker; if (!p) return;
    const parts = ['<button type="button" data-dir-crumb="-1">根目录</button>'];
    p.stack.forEach((s, i) => { parts.push('<span>/</span>'); parts.push(`<button type="button" data-dir-crumb="${i}">${esc(s.name)}</button>`); });
    $('#dirPickerCrumb').innerHTML = parts.join(' ');
  }
  function updatePickerButtons() {
    const p = state.dirPicker;
    const atRoot = !p || p.stack.length === 0;
    const pickBtn = $('#dirPickerPickBtn');
    pickBtn.disabled = !p || atRoot || !!p.error;
    pickBtn.textContent = atRoot ? '请先进入具体目录' : '选择当前目录';
  }
  async function loadDirPicker(fid) {
    const p = state.dirPicker; if (!p) return;
    p.error = '';
    $('#dirPickerError').textContent = '';
    $('#dirPickerPickBtn').disabled = true;
    $('#dirPickerNewBtn').disabled = true;
    const q = new URLSearchParams({ accountId: String(p.accountId) });
    if (fid) q.set('fid', fid);
    try {
      const entries = await api('/api/tianyi/browse?' + q.toString()) || [];
      p.currentFid = fid || null;
      renderPickerCrumb();
      const list = $('#dirPickerList');
      const dirs = entries.filter(x => x.isDir);
      if (!dirs.length) list.innerHTML = '<div class="browse-empty">此目录为空（进入后可直接选择）</div>';
      else list.innerHTML = dirs.map(d => `<div class="browse-item" data-dir-id="${esc(d.id)}" data-dir-name="${esc(d.name)}"><span class="ic">📁</span><span>${esc(d.name)}</span></div>`).join('');
      $('#dirPickerNewBtn').disabled = false;
      updatePickerButtons();
    } catch (err) {
      p.error = err.message;
      renderPickerCrumb();
      $('#dirPickerList').innerHTML = `<div class="browse-empty error-text">${esc(err.message)}</div>`;
      updatePickerButtons();
    }
  }
  function openDirPicker(fieldId, title, mode) {
    if (!state.accounts.length) { toast('请先添加并扫码登录天翼账号', true); return; }
    let accountId = 0;
    if (mode === 'root') accountId = Number($('#rootAccount').value) || 0;
    if (!accountId && state.dirPickerAccountId && state.accounts.some(a => a.id === state.dirPickerAccountId)) accountId = state.dirPickerAccountId;
    if (!accountId) { const def = state.accounts.find(a => a.isDefault) || state.accounts[0]; accountId = def.id; }
    state.dirPicker = { field: fieldId, mode, accountId, stack: [], currentFid: null, error: '' };
    $('#dirPickerTitle').textContent = title;
    const sel = $('#dirPickerAccount');
    sel.innerHTML = pickerAccountOptions(accountId);
    sel.value = String(accountId);
    $('#dirPickerError').textContent = '';
    $('#dirPickerModal').classList.remove('hidden');
    renderPickerCrumb();
    loadDirPicker(null);
  }
  function closeDirPicker() {
    state.dirPicker = null;
    $('#dirPickerModal').classList.add('hidden');
  }
  $('#rootRemotePickBtn').addEventListener('click', async () => { if (!state.accounts.length) await loadAccounts(); openDirPicker('rootRemotePath', '选择天翼监控目录', 'root'); });
  $('#tempDirPickBtn').addEventListener('click', async () => { if (!state.accounts.length) await loadAccounts(); openDirPicker('setTempDir', '选择天翼临时还原目录', 'settings'); });
  $('#dirPickerCloseBtn').addEventListener('click', closeDirPicker);
  $('#dirPickerCancelBtn').addEventListener('click', closeDirPicker);
  $('#dirPickerAccount').addEventListener('change', () => {
    const p = state.dirPicker; if (!p) return;
    p.accountId = Number($('#dirPickerAccount').value) || 0;
    state.dirPickerAccountId = p.accountId;
    if (p.mode === 'root') { const sel = $('#rootAccount'); if (sel) sel.value = String(p.accountId); }
    p.stack = []; p.currentFid = null; p.error = '';
    renderPickerCrumb();
    loadDirPicker(null);
  });
  $('#dirPickerList').addEventListener('click', e => {
    const item = e.target.closest('[data-dir-id]'); const p = state.dirPicker;
    if (!item || !p) return;
    p.stack.push({ fid: item.dataset.dirId, name: item.dataset.dirName });
    p.error = '';
    loadDirPicker(item.dataset.dirId);
  });
  $('#dirPickerCrumb').addEventListener('click', e => {
    const btn = e.target.closest('[data-dir-crumb]'); const p = state.dirPicker;
    if (!btn || !p) return;
    const idx = Number(btn.dataset.dirCrumb);
    p.error = '';
    if (idx === -1) { p.stack = []; loadDirPicker(null); return; }
    p.stack = p.stack.slice(0, idx + 1);
    loadDirPicker(p.stack[idx].fid);
  });
  $('#dirPickerNewBtn').addEventListener('click', async () => {
    const p = state.dirPicker; if (!p) return;
    const raw = await uiPrompt({
      title: '新建文件夹', subtitle: '在当前天翼目录下创建',
      input: { label: '文件夹名称', placeholder: '请输入新建文件夹名称' },
      confirmText: '创建',
    });
    if (raw === null) return;
    const name = String(raw).trim();
    if (!name) { toast('文件夹名称不能为空', true); return; }
    try {
      const currentPath = p.stack.length ? '/' + p.stack.map(x => x.name).join('/') : '/';
      const r = await api('/api/tianyi/mkdir', { method: 'POST', body: { accountId: p.accountId, path: currentPath, name } });
      toast('文件夹已创建');
      if (r && r.id) { p.stack.push({ fid: r.id, name }); await loadDirPicker(r.id); }
      else { await loadDirPicker(p.currentFid); }
    } catch (err) { toast(err.message, true); }
  });
  $('#dirPickerPickBtn').addEventListener('click', () => {
    const p = state.dirPicker; if (!p || !p.stack.length) return;
    const value = '/' + p.stack.map(x => x.name).join('/');
    const input = $('#' + p.field); if (input) input.value = value;
    if (p.mode === 'root' && p.stack.length) {
      const nameInput = $('#rootName');
      if (nameInput && !nameInput.value.trim()) nameInput.value = p.stack[p.stack.length - 1].name;
    }
    closeDirPicker();
  });
  document.addEventListener('keydown', e => { if (e.key === 'Escape' && state.dirPicker) closeDirPicker(); });

  // roots
  async function loadRoots() {
    try { state.roots = await api('/api/roots') || []; renderRoots(); } catch (err) { toast(err.message, true); }
  }
  function renderRoots() {
    const box = $('#rootsList');
    if (!state.roots.length) { box.innerHTML = '<div class="card empty-state">还没有监控目录。</div>'; return; }
    box.innerHTML = state.roots.map(r => {
      const acc = state.accounts.find(a => a.id === r.accountId);
      return `<div class="card"><div class="card-head">${esc(r.name || r.remotePath)} <span class="badge ${r.enabled ? 'ok' : 'warn'}">${r.enabled ? '已启用' : '已停用'}</span></div>
        <div class="muted small">账号：${esc(acc ? acc.name : '#' + r.accountId)}<br>天翼路径：${esc(r.remotePath)}<br>本地子目录：${esc(r.localSubdir || '自动取目录名')}<br>排除：${esc(r.exclude || '无')}</div>
        <div class="row" style="margin-top:10px"><button class="btn small ghost" data-root-edit="${r.id}">编辑</button><button class="btn small danger" data-root-del="${r.id}">删除</button></div></div>`;
    }).join('');
  }
  $('#rootResetBtn').addEventListener('click', () => { $('#rootId').value = ''; $('#rootName').value = ''; $('#rootRemotePath').value = ''; $('#rootLocalSubdir').value = ''; $('#rootExclude').value = ''; $('#rootEnabled').checked = true; });
  $('#rootForm').addEventListener('submit', async e => {
    e.preventDefault();
    const id = $('#rootId').value;
    const payload = { accountId: Number($('#rootAccount').value) || 0, name: $('#rootName').value.trim(), remotePath: $('#rootRemotePath').value.trim(), localSubdir: $('#rootLocalSubdir').value.trim(), exclude: $('#rootExclude').value.trim(), enabled: $('#rootEnabled').checked };
    try { if (id) await api(`/api/roots/${id}`, { method: 'PUT', body: payload }); else await api('/api/roots', { method: 'POST', body: payload }); toast('监控目录已保存'); $('#rootResetBtn').click(); await loadRoots(); }
    catch (err) { toast(err.message, true); }
  });
  $('#rootsList').addEventListener('click', async e => {
    const btn = e.target.closest('button'); if (!btn) return;
    const id = btn.dataset.rootEdit || btn.dataset.rootDel;
    const r = state.roots.find(x => x.id === Number(id)); if (!r) return;
    if (btn.dataset.rootEdit !== undefined) { $('#rootId').value = r.id; fillRootAccounts(); $('#rootAccount').value = String(r.accountId); $('#rootName').value = r.name || ''; $('#rootRemotePath').value = r.remotePath; $('#rootLocalSubdir').value = r.localSubdir || ''; $('#rootExclude').value = r.exclude || ''; $('#rootEnabled').checked = !!r.enabled; return; }
    if (!(await uiConfirm({ title: '删除监控目录', message: `确定删除监控目录「${r.name || r.remotePath}」？`, detail: ['不会删除天翼文件', '不会删除已有 STRM'], confirmText: '删除目录', danger: true }))) return;
    try { await api(`/api/roots/${r.id}`, { method: 'DELETE' }); toast('监控目录已删除'); await loadRoots(); } catch (err) { toast(err.message, true); }
  });

  // settings
  function parseProxy(raw) {
    try {
      const u = new URL(raw);
      let user = '', pass = '';
      if (u.username) { user = decodeURIComponent(u.username); pass = u.password ? decodeURIComponent(u.password) : ''; }
      return { proto: u.protocol.replace(':', '').toUpperCase(), host: u.hostname, port: u.port, user, pass };
    } catch (_) { return { proto: '', host: '', port: '', user: '', pass: '' }; }
  }
  function buildProxy() {
    const proto = $('#proxyProto').value, host = $('#proxyHost').value.trim();
    if (!proto || !host) return '';
    const port = $('#proxyPort').value.trim(), user = $('#proxyUser').value, pass = $('#proxyPass').value;
    const auth = user ? encodeURIComponent(user) + (pass ? ':' + encodeURIComponent(pass) : '') + '@' : '';
    return `${proto.toLowerCase()}://${auth}${host}${port ? ':' + port : ''}`;
  }
  function proxyPayload() {
    return { url: buildProxy(), useForTMDB: $('#proxyUseTmdb').checked };
  }
  async function loadSettings() {
    try {
      const s = await api('/api/settings'); state.settings = s;
      $('#setPlayBase').value = s.playBaseUrl || ''; $('#setBackend').value = s.backendUrl || '';
      $('#setEmbyKey').value = ''; $('#setClearEmbyKey').checked = false;
      $('#setTempDir').value = s.tempDir || '/189pic_emby_temp'; $('#setStrmDir').value = s.strmDir || '';
      $('#setScanInterval').value = s.scanIntervalMinutes || 60; $('#setReqInterval').value = s.requestIntervalMs ?? 500;
      $('#setMaxDirs').value = s.maxDirsPerScan || 500; $('#setMaxReqs').value = s.maxRequestsPerScan || 500; $('#setMaxSeconds').value = s.maxScanSeconds || 300;
      $('#setTianyiHosts').value = s.tianyiExtraHosts || ''; $('#setEmbyPathMap').value = s.embyPathMap || '';
      $('#setAutoRefresh').checked = !!s.embyAutoRefresh; $('#setEmbyStrictStream').checked = s.embyStrictStream !== false; $('#setStrictHost').checked = !!s.strictDirectHost;
      $('#setDirectCache').value = s.directUrlCacheSeconds ?? 1800;
      $('#setTmdbKey').value = ''; $('#setClearTmdbKey').checked = false;
      $('#setTmdbLang').value = s.tmdbLanguage || 'zh-CN';
      $('#setTmdbApiBase').value = s.tmdbApiBase || ''; $('#setTmdbImageBase').value = s.tmdbImageBase || '';
      const px = (s.proxy && s.proxy.url) ? parseProxy(s.proxy.url) : { proto: '', host: '', port: '', user: '', pass: '' };
      $('#proxyProto').value = px.proto; $('#proxyHost').value = px.host; $('#proxyPort').value = px.port;
      $('#proxyUser').value = px.user; $('#proxyPass').value = px.pass;
      $('#proxyUseTmdb').checked = !!(s.proxy && s.proxy.useForTMDB);
      $('#setOrganizeEnabled').checked = s.organizeEnabled !== false;
      $('#setOrganizedDir').value = s.organizedDir || './emby-organized';
      $('#setMovieTemplate').value = s.organizeMovieTemplate || '';
      $('#setTvTemplate').value = s.organizeTvTemplate || '';
      $('#setRulesJson').value = s.organizeRulesJson || '';
      const strmDirText = s.strmDir || '/emby-strm';
      $('#strmDirHint').textContent = `Emby 媒体库根目录请指向整个 STRM 目录对应位置（当前模块路径：${strmDirText}）；路径挂载不同也能自动匹配。`;
      $('#embyPathMapHint').textContent = `一般留空即可：只要 Emby 媒体库根目录指向整个 STRM 根目录，模块会自动按相对路径匹配。仅特殊挂载无法匹配时才填写，格式：Emby看到的目录=本模块STRM目录，例如 /media=${strmDirText}。`;
      $('#portInfo').textContent = ` · 管理/STRM ${s.adminPort || 9999} · Emby 客户端 ${s.clientPort || 6666}`;
      const ips = s.localIPs || [];
      $('#ipHints').innerHTML = ips.length ? '本机建议：' + ips.map(ip => `<a href="#" data-ip="${esc(ip)}">http://${esc(ip)}:${s.adminPort || 9999}</a>`).join('、') : '未检测到局域网 IP，可手动填写完整地址';
      state.settings = s;
    } catch (err) { toast(err.message, true); }
  }
  $('#ipHints').addEventListener('click', e => {
    const a = e.target.closest('[data-ip]'); if (!a) return; e.preventDefault();
    const port = (state.settings && state.settings.adminPort) || 9999;
    $('#setPlayBase').value = `http://${a.dataset.ip}:${port}`;
  });
  $('#settingsForm').addEventListener('submit', async e => {
    e.preventDefault();
    const payload = {
      playBaseUrl: $('#setPlayBase').value.trim(), backendUrl: $('#setBackend').value.trim(),
      embyAutoRefresh: $('#setAutoRefresh').checked, embyStrictStream: $('#setEmbyStrictStream').checked, tempDir: $('#setTempDir').value.trim(),
      strmDir: $('#setStrmDir').value.trim(), scanIntervalMinutes: Number($('#setScanInterval').value),
      requestIntervalMs: Number($('#setReqInterval').value), maxDirsPerScan: Number($('#setMaxDirs').value),
      maxRequestsPerScan: Number($('#setMaxReqs').value), maxScanSeconds: Number($('#setMaxSeconds').value),
      tianyiExtraHosts: $('#setTianyiHosts').value.trim(), embyPathMap: $('#setEmbyPathMap').value.trim(),
      strictDirectHost: $('#setStrictHost').checked, clearEmbyApiKey: $('#setClearEmbyKey').checked,
      directUrlCacheSeconds: Number($('#setDirectCache').value),
      clearTmdbApiKey: $('#setClearTmdbKey').checked,
      tmdbLanguage: $('#setTmdbLang').value.trim() || 'zh-CN',
      tmdbApiBase: $('#setTmdbApiBase').value.trim(), tmdbImageBase: $('#setTmdbImageBase').value.trim(),
      proxy: proxyPayload(),
      organizeEnabled: $('#setOrganizeEnabled').checked,
      organizedDir: $('#setOrganizedDir').value.trim(),
      organizeMovieTemplate: $('#setMovieTemplate').value.trim(),
      organizeTvTemplate: $('#setTvTemplate').value.trim(),
      organizeRulesJson: $('#setRulesJson').value.trim(),
    };
    const key = $('#setEmbyKey').value.trim(); if (key) payload.embyApiKey = key;
    const tmdbKey = $('#setTmdbKey').value.trim(); if (tmdbKey) payload.tmdbApiKey = tmdbKey;
    try {
      const r = await api('/api/settings', { method: 'PUT', body: payload });
      toast('设置已保存' + (r.rewritten ? `，已重建 ${r.rewritten} 个 STRM` : ''));
      await loadSettings(); await loadStatus();
    } catch (err) { toast(err.message, true); }
  });
  $('#embyTestBtn').addEventListener('click', async () => {
    try { const r = await api('/api/emby/test', { method: 'POST' }); toast('Emby 连接成功：' + ((r.info && (r.info.ServerName || r.info.Version)) || 'OK')); }
    catch (err) { toast(err.message, true); }
  });
  $('#tmdbTestBtn').addEventListener('click', async () => {
    try {
      // Save key/proxy first so the test uses what is filled in the form.
      const payload = { tmdbLanguage: $('#setTmdbLang').value.trim() || 'zh-CN', tmdbApiBase: $('#setTmdbApiBase').value.trim(), tmdbImageBase: $('#setTmdbImageBase').value.trim(), proxy: proxyPayload() };
      const tk = $('#setTmdbKey').value.trim(); if (tk) payload.tmdbApiKey = tk;
      if ($('#setClearTmdbKey').checked) payload.clearTmdbApiKey = true;
      await api('/api/settings', { method: 'PUT', body: payload });
      await api('/api/tmdb/test', { method: 'POST' }); toast('TMDB 连接成功'); await loadSettings();
    } catch (err) { toast(err.message, true); }
  });
  $('#resetTemplatesBtn').addEventListener('click', () => {
    $('#setMovieTemplate').value = `{tmdb_category}/{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}.strm`;
    $('#setTvTemplate').value = `{tmdb_category}/{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/Season {season:02}/{title}{if:year} ({year}){/if} - {season_episode}{if:tmdbid} {tmdb={tmdbid}}{/if}.strm`;
    $('#setRulesJson').value = '';
    toast('已填入默认模板，保存设置后生效');
  });

  // resources
  const RES_STATUS_LABELS = { active: '正常', strm_missing: 'STRM 待重建', cas_missing: 'CAS 缺失', cas_deleted: 'CAS 已删除', invalid: '无效', strm_manual_deleted: 'STRM 已删除' };
  function resStatusBadge(st) {
    const cls = st === 'active' ? 'ok' : (st === 'invalid' ? 'bad' : 'warn');
    return `<span class="badge ${cls}">${esc(RES_STATUS_LABELS[st] || st || '未知')}</span>`;
  }
  function resourceActionButtons(r) {
    return `<button class="btn small danger" data-res-del-strm="${esc(r.token)}" data-res-name="${esc(r.targetName || r.relPath || r.casName || '该资源')}">删除 STRM</button>`;
  }
  function fillResCategories(items) {
    const sel = $('#resCategory'); if (!sel) return;
    const cur = state.res.category;
    const cats = [...DEFAULT_CATEGORIES];
    if (cur && !cats.includes(cur)) cats.push(cur);
    (items || []).forEach(r => { if (r.category && !cats.includes(r.category)) cats.push(r.category); });
    sel.innerHTML = '<option value="">全部分类</option>' + cats.map(c => `<option value="${esc(c)}">${esc(c)}</option>`).join('');
    sel.value = cur || '';
  }
  async function loadResources() {
    const o = state.res;
    const q = new URLSearchParams();
    q.set('page', String(o.page)); q.set('pageSize', String(o.pageSize));
    if (o.q) q.set('q', o.q);
    if (o.path) q.set('path', o.path);
    if (o.scope) q.set('scope', o.scope);
    if (o.status) q.set('status', o.status);
    if (o.category) q.set('category', o.category);
    q.set('sort', o.sort); q.set('order', o.order);
    try {
      const r = await api('/api/resources?' + q.toString()) || {};
      o.items = r.items || []; o.total = r.total || 0; o.page = r.page || 1; o.pageSize = r.pageSize || 50;
      const maxPage = Math.max(1, Math.ceil(o.total / o.pageSize));
      if (o.page > maxPage) { o.page = maxPage; return loadResources(); }
      fillResCategories(o.items);
      renderResources();
    } catch (err) { toast(err.message, true); }
  }
  function renderResources() {
    const o = state.res;
    const body = $('#resourcesTable tbody');
    if (!o.items.length) {
      body.innerHTML = '<tr><td colspan="6" class="muted">暂无资源</td></tr>';
      renderResPager();
      $('#resCheckPage').checked = false;
      updateResSelectionInfo();
      return;
    }
    const pageAllChecked = o.items.length > 0 && (o.selectAllFiltered || o.items.every(r => o.selected.has(r.token)));
    $('#resCheckPage').checked = pageAllChecked;
    body.innerHTML = o.items.map(r => {
      const checked = o.selectAllFiltered || o.selected.has(r.token);
      const srcPath = r.relPath || r.casPath || r.casName || '—';
      const meta = r.metadataLoaded
        ? `${fmtBytes(r.size)}<div class="muted small">有效分片 ${fmtBytes(r.effectiveSliceSize)} · ${esc(r.sliceSource)}</div>`
        : '<div class="muted small">首次播放时读取 CAS 元数据</div>';
      const status = resStatusBadge(r.status) + `<div class="cell-meta">${meta}</div>` + (r.strmManualDeleted ? '<div class="muted small">STRM 已手动删除</div>' : '');
      const metaLine = [];
      if (r.tmdbTitle) metaLine.push(`<b>${esc(r.tmdbTitle)}</b>${r.year ? ` (${esc(r.year)})` : ''}${r.mediaType ? ` <span class="badge info">${r.mediaType === 'tv' ? '剧集' : '电影'}</span>` : ''}`);
      if (r.category) metaLine.push(`<div style="margin-top:4px"><span class="badge info">${esc(r.category)}</span></div>`);
      if (r.matchSource) metaLine.push(`<div class="cell-meta muted">${esc(orgMatchLabel(r.matchSource))}${r.organizedAt ? ' · ' + esc(fmtTime(r.organizedAt)) : ''}</div>`);
      const orgHtml = r.targetRel ? pathCell(r.targetRel) : `<div class="path-cell muted">${r.organizeStatus ? esc(orgStatusBadge(r.organizeStatus)[1]) : '尚未整理'}</div>`;
      return `<tr>
        <td><input type="checkbox" data-res-check="${esc(r.token)}" ${checked ? 'checked' : ''}></td>
        <td>${pathCell(srcPath, '—')}<div class="cell-meta muted">CAS：${esc(r.casPath || '—')}</div></td>
        <td>${pathCell(r.strmFullPath || r.strmPath, 'STRM 待重建')}<div class="cell-meta muted">Token：${esc(r.token || '—')}</div></td>
        <td>${status}</td>
        <td>${orgHtml}${metaLine.length ? `<div style="margin-top:4px">${metaLine.join(' ')}</div>` : ''}</td>
        <td><div class="row">${resourceActionButtons(r)}</div></td>
      </tr>`;
    }).join('');
    renderResPager();
    updateResSelectionInfo();
  }
  function updateResSelectionInfo() {
    const o = state.res;
    const count = o.selectAllFiltered ? o.total : o.selected.size;
    $('#resSelectedInfo').textContent = o.selectAllFiltered ? `已全选筛选结果 ${count} 项` : `已选 ${count} 项`;
    $('#resBatchDeleteBtn').disabled = count === 0;
    $('#resSelectAllFilteredBtn').disabled = o.total === 0;
  }
  function renderResPager() {
    const o = state.res;
    const pages = Math.max(1, Math.ceil(o.total / o.pageSize));
    const parts = [`<span class="muted small">共 ${o.total} 条 · 第 ${o.page}/${pages} 页</span>`];
    parts.push(`<button type="button" data-res-page="${Math.max(1, o.page - 1)}" ${o.page <= 1 ? 'disabled' : ''}>上一页</button>`);
    const start = Math.max(1, o.page - 2), end = Math.min(pages, o.page + 2);
    for (let i = start; i <= end; i++) parts.push(`<button type="button" data-res-page="${i}" class="${i === o.page ? 'active' : ''}">${i}</button>`);
    parts.push(`<button type="button" data-res-page="${Math.min(pages, o.page + 1)}" ${o.page >= pages ? 'disabled' : ''}>下一页</button>`);
    $('#resPager').innerHTML = parts.join(' ');
  }
  function applyResFilters(resetPage = true) {
    const o = state.res;
    o.q = $('#resSearch').value.trim(); o.path = $('#resPath').value.trim();
    o.scope = $('#resScope').value; o.status = $('#resStatus').value; o.category = $('#resCategory').value;
    o.sort = $('#resSort').value; o.order = $('#resOrder').value;
    o.pageSize = Number($('#resPageSize').value) || 50;
    if (resetPage) {
      o.page = 1;
      o.selected.clear(); o.selectAllFiltered = false;
    }
    loadResources();
  }
  $('#resSearchBtn').addEventListener('click', () => applyResFilters(true));
  $('#resSearch').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); applyResFilters(true); } });
  $('#resPath').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); applyResFilters(true); } });
  $('#resResetBtn').addEventListener('click', () => {
    $('#resSearch').value = ''; $('#resPath').value = ''; $('#resScope').value = 'all'; $('#resStatus').value = ''; $('#resCategory').value = '';
    $('#resSort').value = 'updated_at'; $('#resOrder').value = 'desc'; $('#resPageSize').value = '50';
    state.res.page = 1; state.res.selected.clear(); state.res.selectAllFiltered = false; loadResources();
  });
  ['#resScope','#resStatus','#resCategory','#resSort','#resOrder','#resPageSize'].forEach(sel => {
    $(sel).addEventListener('change', () => applyResFilters(true));
  });
  $('#resourcesTable thead').addEventListener('click', e => {
    const th = e.target.closest('th[data-sort]'); if (!th) return;
    const o = state.res; const field = th.dataset.sort;
    if (o.sort === field) o.order = o.order === 'asc' ? 'desc' : 'asc'; else { o.sort = field; o.order = 'asc'; }
    $('#resSort').value = o.sort; $('#resOrder').value = o.order; o.page = 1; loadResources();
  });
  $('#resPager').addEventListener('click', e => {
    const b = e.target.closest('[data-res-page]'); if (!b || b.disabled) return;
    state.res.page = Number(b.dataset.resPage) || 1; loadResources();
  });
  $('#resCheckPage').addEventListener('change', () => {
    const o = state.res; const checked = $('#resCheckPage').checked;
    o.selectAllFiltered = false;
    o.items.forEach(r => { if (checked) o.selected.add(r.token); else o.selected.delete(r.token); });
    renderResources();
  });
  $('#resourcesTable tbody').addEventListener('change', e => {
    const cb = e.target.closest('[data-res-check]'); if (!cb) return;
    const o = state.res;
    if (o.selectAllFiltered) {
      o.selectAllFiltered = false;
      o.items.forEach(r => o.selected.add(r.token));
    }
    if (cb.checked) o.selected.add(cb.dataset.resCheck); else o.selected.delete(cb.dataset.resCheck);
    updateResSelectionInfo();
    const allChecked = o.items.length > 0 && o.items.every(r => o.selected.has(r.token));
    $('#resCheckPage').checked = allChecked;
  });
  $('#resSelectAllFilteredBtn').addEventListener('click', () => {
    state.res.selectAllFiltered = true; state.res.selected.clear(); renderResources();
  });
  $('#resClearSelBtn').addEventListener('click', () => {
    state.res.selected.clear(); state.res.selectAllFiltered = false; renderResources();
  });
  $('#resBatchDeleteBtn').addEventListener('click', async () => {
    const o = state.res; if (!o.selectAllFiltered && !o.selected.size) return;
    const count = o.selectAllFiltered ? o.total : o.selected.size;
    if (!(await uiConfirm({
      title: '批量删除 STRM', subtitle: `已选 ${count} 项`,
      message: '将同步删除选中资源关联的本地文件与记录：',
      detail: ['原始 STRM 及变空的目录', '整理硬链接及变空的整理目录', '资源记录、整理记录、队列任务', '不会删除天翼 CAS 和 CAS 维度手动 TMDB 匹配', '下次扫描会自动重建 STRM 并重新整理'],
      confirmText: `删除 ${count} 项 STRM`, danger: true,
    }))) return;
    const payload = o.selectAllFiltered ? {
      selectAll: true, q: o.q, path: o.path, scope: o.scope, status: o.status, category: o.category,
    } : { tokens: Array.from(o.selected) };
    const btn = $('#resBatchDeleteBtn'); btn.disabled = true;
    try {
      const r = await api('/api/resources/batch-delete-strm', { method: 'POST', body: payload });
      const failed = r.failed || 0;
      toast(failed ? `已删除 ${r.deleted || 0} 项 STRM，失败 ${failed} 项${r.errors && r.errors.length ? '：' + r.errors[0] : ''}` : `已删除 ${r.deleted || 0} 项 STRM`, failed > 0);
      o.selected.clear(); o.selectAllFiltered = false;
      await Promise.all([loadResources(), loadOrganizerRecords(), loadStatus(), loadBlocked()]);
    } catch (err) { toast(err.message, true); }
    finally { updateResSelectionInfo(); }
  });
  $('#resourcesTable').addEventListener('click', async e => {
    const btn = e.target.closest('[data-res-del-strm]'); if (!btn) return;
    const token = btn.dataset.resDelStrm; const name = btn.dataset.resName || '该资源';
    if (!(await uiConfirm({
      title: '删除 STRM', subtitle: name,
      message: '将同步删除该资源关联的本地文件与记录：',
      detail: ['原始 STRM 及变空的目录', '整理硬链接及变空的整理目录', '资源记录、整理记录、队列任务', '不会删除天翼 CAS 和 CAS 维度手动 TMDB 匹配', '下次扫描会自动重建 STRM 并重新整理'],
      confirmText: '删除 STRM', danger: true,
    }))) return;
    btn.disabled = true;
    try {
      await api(`/api/resources/${encodeURIComponent(token)}/delete-strm`, { method: 'POST' });
      toast('STRM、资源记录及对应空文件夹已删除，下次扫描将自动重建');
      state.res.selected.delete(token);
      if (state.res.selectAllFiltered) state.res.selectAllFiltered = false;
      await Promise.all([loadResources(), loadOrganizerRecords(), loadStatus(), loadBlocked()]);
    } catch (err) { toast(err.message, true); }
    finally { btn.disabled = false; }
  });
  $('#reloadResourcesBtn').addEventListener('click', loadResources);

  // blocked
  async function loadBlocked() {
    try {
      const list = await api('/api/blocked') || [];
      const body = $('#blockedTable tbody');
      if (!list.length) { body.innerHTML = '<tr><td colspan="6" class="muted">暂无和谐资源留档</td></tr>'; return; }
      body.innerHTML = list.map(b => `<tr>
        <td><b>${esc(b.targetName)}</b><div class="muted small">${esc(b.casPath)}</div></td>
        <td class="small">${esc(b.reason)}</td>
        <td>${b.attempts}</td>
        <td class="mono small">${esc(b.strmFullPath || b.strmPath)}</td>
        <td><span class="badge ${b.status === 'active' ? 'bad' : 'warn'}">${esc(b.status)}</span></td>
        <td><div class="row"><button class="btn small ghost" data-block-recheck="${esc(b.token)}">重新检测</button><button class="btn small danger" data-block-del="${esc(b.token)}" data-block-name="${esc(b.targetName || '')}">删除 CAS</button></div></td></tr>`).join('');
    } catch (err) { toast(err.message, true); }
  }
  $('#blockedTable').addEventListener('click', async e => {
    const del = e.target.closest('[data-block-del]');
    if (del) {
      const name = del.dataset.blockName || '该资源';
      if (!(await uiConfirm({
        title: '删除 CAS 与全部关联数据', subtitle: name,
        message: '此操作不可恢复，将级联删除：',
        detail: ['天翼云端 CAS 文件', '原始 STRM、整理硬链接及空目录', '和谐留档、资源、整理记录、队列和缓存'],
        confirmText: '确认彻底删除', danger: true,
      }))) return;
      del.disabled = true;
      try {
        await api(`/api/blocked/${encodeURIComponent(del.dataset.blockDel)}/delete`, { method: 'POST' });
        toast('资源已完整删除'); await Promise.all([loadBlocked(), loadResources(), loadOrganizerRecords(), loadStatus()]);
      } catch (err) { toast(err.message, true); }
      finally { del.disabled = false; }
      return;
    }
    const rb = e.target.closest('[data-block-recheck]'); if (!rb) return;
    const btn = rb; btn.disabled = true;
    try {
      const r = await api(`/api/blocked/${encodeURIComponent(rb.dataset.blockRecheck)}/recheck`, { method: 'POST' });
      toast(r.message || '重新检测通过'); await Promise.all([loadBlocked(), loadResources(), loadOrganizerRecords(), loadStatus()]);
    } catch (err) { toast(err.message, true); await Promise.all([loadBlocked(), loadResources()]); }
    finally { btn.disabled = false; }
  });

  // ---------- playback interception logs ----------
  function playLogEventBadge(ev) {
    const map = {
      redirect: ['ok', '302 成功'],
      play_error: ['bad', '还原失败'],
      fallback_blocked: ['bad', '禁止回退'],
      hls_blocked: ['bad', '转码拦截'],
      hls_proxy: ['warn', '转码回退'],
      proxy_fallback: ['warn', '回退代理'],
    };
    const [cls, text] = map[ev] || ['warn', ev || '未知'];
    return `<span class="badge ${cls}">${esc(text)}</span>`;
  }
  async function loadPlayLogs(reset = false) {
    if (state.playLogs.loading) return;
    if (reset) { state.playLogs.after = 0; state.playLogs.items = []; }
    state.playLogs.loading = true;
    try {
      const q = new URLSearchParams({ after: String(state.playLogs.after || 0), limit: '200' });
      const r = await api('/api/playback/logs?' + q.toString()) || {};
      const items = r.items || [];
      if (items.length) {
        const seen = new Set(state.playLogs.items.map(x => x.id));
        items.forEach(x => { if (!seen.has(x.id)) state.playLogs.items.push(x); });
        state.playLogs.items.sort((a, b) => a.id - b.id);
        if (state.playLogs.items.length > 500) state.playLogs.items = state.playLogs.items.slice(-500);
      }
      state.playLogs.after = Math.max(Number(r.last) || 0, state.playLogs.after || 0);
      renderPlayLogs();
    } catch (err) { toast(err.message, true); }
    finally { state.playLogs.loading = false; }
  }
  function renderPlayLogs() {
    const body = $('#playLogsTable tbody'); if (!body) return;
    const items = state.playLogs.items.slice().reverse();
    if (!items.length) {
      body.innerHTML = '<tr><td colspan="6" class="muted">暂无播放拦截日志，播放一次媒体后会自动出现</td></tr>';
      return;
    }
    body.innerHTML = items.map(e => `<tr>
      <td class="small">${esc(fmtTime(e.time))}</td>
      <td class="mono small">${esc(e.method || '')} ${esc(e.host || '')}${esc(e.path || '')}${e.query ? '?' + esc(e.query) : ''}</td>
      <td class="small">${esc(e.itemId || '—')}<div class="muted small">${esc(e.kind || '')}${e.strict ? ' · 严格模式' : ''}</div></td>
      <td>${playLogEventBadge(e.event)}${e.status ? ` <span class="muted small">HTTP ${esc(e.status)}</span>` : ''}${e.reason ? `<div class="cell-meta error-text">${esc(e.reason)}</div>` : ''}</td>
      <td class="mono small">${esc(e.embyPath || '—')}</td>
      <td class="small">${e.tokenSource ? `<span class="badge info">${esc(e.tokenSource)}</span>` : ''}${e.matchedBy ? `<div class="cell-meta">匹配：${esc(e.matchedBy)}</div>` : ''}${e.locationHost ? `<div class="cell-meta muted">→ ${esc(e.locationHost)}</div>` : ''}</td>
    </tr>`).join('');
  }
  $('#playLogRefreshBtn').addEventListener('click', () => loadPlayLogs(true));
  $('#playLogAuto').addEventListener('change', () => { if ($('#playLogAuto').checked) loadPlayLogs(false); });
  $('#playLogClearBtn').addEventListener('click', async () => {
    try {
      await api('/api/playback/logs/clear', { method: 'POST' });
      state.playLogs.after = 0; state.playLogs.items = []; renderPlayLogs(); toast('播放日志已清空');
    } catch (err) { toast(err.message, true); }
  });

  // ---------- organizer records & TMDB manual match ----------
  const ORG_CATEGORIES = DEFAULT_CATEGORIES;
  function recordSourceRel(r) {
    let src = r.sourceRel || '';
    if (r.sourceName) {
      const i = src.lastIndexOf('/');
      const dir = i >= 0 ? src.slice(0, i + 1) : '';
      src = dir + r.sourceName;
    }
    if (!src) src = r.casPath || r.sourceName || '';
    return src;
  }
  function splitDisplayPath(p) {
    const i = p.lastIndexOf('/');
    if (i < 0) return ['', p];
    return [p.slice(0, i + 1), p.slice(i + 1)];
  }
  function pathCell(p, emptyText) {
    if (!p) return `<div class="path-cell muted">${esc(emptyText || '—')}</div>`;
    const [dir, name] = splitDisplayPath(p);
    return `<div class="path-cell"><span class="path-dir">${esc(dir)}</span><span class="path-name">${esc(name)}</span></div>`;
  }
  function orgStatusBadge(st) {
    const map = { organized: ['ok','已整理'], waiting: ['warn','待识别'], pending: ['warn','待整理'], pending_tmdb: ['warn','TMDB等待'], needs_confirm: ['bad','待确认'], blocked: ['bad','和谐留档'], unavailable: ['warn','不可用'], failed: ['bad','失败'], conflict: ['bad','冲突'], removed: ['bad','已删除'] };
    return map[st] || ['warn', st || '未知'];
  }
  function orgMatchLabel(src) {
    return ({ embedded: '原路径 TMDB ID', auto: '自动匹配', manual: '手动整理', local: '本地识别' })[src] || (src ? src : '未匹配');
  }
  function fillOrgCategories(items) {
    const sel = $('#orgCategory'); if (!sel) return;
    const cur = state.org.category;
    const cats = [...ORG_CATEGORIES];
    (items || []).forEach(r => { if (r.category && !cats.includes(r.category)) cats.push(r.category); });
    sel.innerHTML = '<option value="">全部分类</option>' + cats.map(c => `<option value="${esc(c)}">${esc(c)}</option>`).join('');
    sel.value = cur || '';
  }
  async function loadOrganizerRecords() {
    const o = state.org;
    const q = new URLSearchParams();
    q.set('page', String(o.page)); q.set('pageSize', String(o.pageSize));
    if (o.q) q.set('q', o.q);
    if (o.path) q.set('path', o.path);
    if (o.scope) q.set('scope', o.scope);
    if (o.category) q.set('category', o.category);
    if (o.status) q.set('status', o.status);
    q.set('sort', o.sort); q.set('order', o.order);
    try {
      const r = await api('/api/organize/records?' + q.toString());
      o.items = r.items || []; o.total = r.total || 0; o.page = r.page || 1; o.pageSize = r.pageSize || 50;
      const maxPage = Math.max(1, Math.ceil(o.total / o.pageSize));
      if (o.page > maxPage) { o.page = maxPage; return loadOrganizerRecords(); }
      fillOrgCategories(o.items);
      renderOrganizerRecords(r.organize || {}, r.tmdb || {});
    } catch (err) { toast(err.message, true); }
  }
  function updateOrgSelectionInfo() {
    const o = state.org;
    const count = o.selectAllFiltered ? o.total : o.selected.size;
    $('#orgSelectedInfo').textContent = o.selectAllFiltered ? `已全选筛选结果 ${count} 项` : `已选 ${count} 项`;
    $('#orgBatchReorganizeBtn').disabled = count === 0;
    $('#orgBatchManualBtn').disabled = count === 0;
    $('#orgBatchDeleteBtn').disabled = count === 0;
    $('#orgSelectAllFilteredBtn').disabled = o.total === 0;
  }
  function renderOrganizerRecords(org, tmdb) {
    const o = state.org;
    const body = $('#organizeTable tbody');
    const tmdbState = ({ ok: '正常', not_configured: '未配置', auth_error: 'API Key 错误', backoff: '退避中', retrying: '重试中' })[tmdb.state] || tmdb.state || '未知';
    $('#orgStatusInfo').textContent = `整理${org.running ? '中' : '空闲'} · 队列 ${org.pending || 0} · TMDB ${tmdbState}${tmdb.lastError ? ' · ' + tmdb.lastError : ''}`;
    const pageAllChecked = o.items.length > 0 && (o.selectAllFiltered || o.items.every(r => o.selected.has(r.token)));
    $('#orgCheckPage').checked = pageAllChecked;
    if (!o.items.length) {
      body.innerHTML = '<tr><td colspan="6" class="muted">暂无整理记录</td></tr>';
      renderOrgPager();
      updateOrgSelectionInfo();
      return;
    }
    body.innerHTML = o.items.map(r => {
      const checked = o.selectAllFiltered || o.selected.has(r.token);
      const [badgeCls, badgeText] = orgStatusBadge(r.status);
      const src = recordSourceRel(r);
      const meta = [];
      meta.push(`<b>${esc(r.title || r.tmdbTitle || '—')}</b> ${r.year ? `(${esc(r.year)})` : ''} ${r.mediaType ? `<span class="badge info">${r.mediaType === 'movie' ? '电影' : '剧集'}</span>` : ''}`);
      if (r.mediaType === 'tv' && r.season && r.episode) meta.push(`S${String(r.season).padStart(2,'0')}E${String(r.episode).padStart(2,'0')}`);
      if (r.tmdbId) meta.push(`TMDB ${esc(r.tmdbId)} · ${esc(orgMatchLabel(r.matchSource))}`);
      else if (r.matchSource === 'local') meta.push('本地识别 · TMDB 待补全/未匹配');
      else meta.push('TMDB 未匹配');
      return `<tr>
        <td><input type="checkbox" data-org-check="${esc(r.token)}" ${checked ? 'checked' : ''}></td>
        <td>${pathCell(src, '—')}${r.sourceName ? `<div class="cell-meta muted">原 CAS：${esc(r.sourceName)}</div>` : ''}</td>
        <td>${pathCell(r.targetRel, '尚未生成')}</td>
        <td><div class="cell-meta">${meta.join(' · ')}</div><div style="margin-top:4px"><span class="badge info">${esc(r.category || '未分类')}</span></div></td>
        <td><span class="badge ${badgeCls}">${esc(badgeText)}</span>${r.error ? `<div class="cell-meta ${r.status === 'organized' ? 'muted' : 'error-text'}">${esc(r.error)}</div>` : ''}<div class="cell-meta muted">${fmtTime(r.updatedAt)}</div></td>
        <td><div class="row"><button class="btn small primary" data-org-reorganize="${esc(r.token)}">手动整理</button><button class="btn small danger" data-org-delete="${esc(r.token)}" data-org-name="${esc(r.title || r.sourceName || r.token.slice(0, 8))}">删除</button></div></td>
      </tr>`;
    }).join('');
    renderOrgPager();
    updateOrgSelectionInfo();
  }
  function renderOrgPager() {
    const o = state.org;
    const pages = Math.max(1, Math.ceil(o.total / o.pageSize));
    const parts = [`<span class="muted small">共 ${o.total} 条 · 第 ${o.page}/${pages} 页</span>`];
    parts.push(`<button type="button" data-org-page="${Math.max(1, o.page - 1)}" ${o.page <= 1 ? 'disabled' : ''}>上一页</button>`);
    const start = Math.max(1, o.page - 2), end = Math.min(pages, o.page + 2);
    for (let i = start; i <= end; i++) parts.push(`<button type="button" data-org-page="${i}" class="${i === o.page ? 'active' : ''}">${i}</button>`);
    parts.push(`<button type="button" data-org-page="${Math.min(pages, o.page + 1)}" ${o.page >= pages ? 'disabled' : ''}>下一页</button>`);
    $('#orgPager').innerHTML = parts.join(' ');
  }
  function applyOrgFilters(resetPage = true) {
    const o = state.org;
    o.q = $('#orgSearch').value.trim(); o.path = $('#orgPath').value.trim();
    o.scope = $('#orgScope').value; o.status = $('#orgStatus').value; o.category = $('#orgCategory').value;
    o.sort = $('#orgSort').value; o.order = $('#orgOrder').value;
    o.pageSize = Number($('#orgPageSize').value) || 50;
    if (resetPage) o.page = 1;
    loadOrganizerRecords();
  }
  $('#orgSearchBtn').addEventListener('click', () => applyOrgFilters(true));
  $('#orgSearch').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); applyOrgFilters(true); } });
  $('#orgPath').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); applyOrgFilters(true); } });
  $('#orgResetBtn').addEventListener('click', () => {
    $('#orgSearch').value = ''; $('#orgPath').value = ''; $('#orgScope').value = 'all'; $('#orgStatus').value = ''; $('#orgCategory').value = '';
    $('#orgSort').value = 'updated_at'; $('#orgOrder').value = 'desc'; $('#orgPageSize').value = '50';
    state.org.page = 1; state.org.selected.clear(); state.org.selectAllFiltered = false; loadOrganizerRecords();
  });
  ['#orgScope','#orgStatus','#orgCategory','#orgSort','#orgOrder','#orgPageSize'].forEach(sel => {
    $(sel).addEventListener('change', () => applyOrgFilters(true));
  });
  $('#organizeTable thead').addEventListener('click', e => {
    const th = e.target.closest('th[data-sort]'); if (!th) return;
    const o = state.org; const field = th.dataset.sort;
    if (o.sort === field) o.order = o.order === 'asc' ? 'desc' : 'asc'; else { o.sort = field; o.order = 'asc'; }
    $('#orgSort').value = o.sort; $('#orgOrder').value = o.order; o.page = 1; loadOrganizerRecords();
  });
  $('#orgPager').addEventListener('click', e => {
    const b = e.target.closest('[data-org-page]'); if (!b || b.disabled) return;
    state.org.page = Number(b.dataset.orgPage) || 1; loadOrganizerRecords();
  });
  $('#orgCheckPage').addEventListener('change', () => {
    const o = state.org; const checked = $('#orgCheckPage').checked;
    o.selectAllFiltered = false;
    o.items.forEach(r => { if (checked) o.selected.add(r.token); else o.selected.delete(r.token); });
    renderOrganizerRecords(state.status?.organize || {}, state.status?.tmdb || {});
  });
  $('#organizeTable tbody').addEventListener('change', e => {
    const cb = e.target.closest('[data-org-check]'); if (!cb) return;
    const o = state.org;
    if (o.selectAllFiltered) {
      // Convert select-all-filtered into explicit current-page selection, then apply toggle.
      o.selectAllFiltered = false;
      o.items.forEach(r => o.selected.add(r.token));
    }
    if (cb.checked) o.selected.add(cb.dataset.orgCheck); else o.selected.delete(cb.dataset.orgCheck);
    updateOrgSelectionInfo();
    const allChecked = o.items.length > 0 && o.items.every(r => o.selected.has(r.token));
    $('#orgCheckPage').checked = allChecked;
  });
  $('#orgSelectAllFilteredBtn').addEventListener('click', () => {
    state.org.selectAllFiltered = true; state.org.selected.clear(); renderOrganizerRecords({}, {});
    updateOrgSelectionInfo();
  });
  $('#orgClearSelBtn').addEventListener('click', () => {
    state.org.selected.clear(); state.org.selectAllFiltered = false; loadOrganizerRecords();
  });
  $('#orgBatchReorganizeBtn').addEventListener('click', async () => {
    const o = state.org; if (!o.selectAllFiltered && !o.selected.size) return;
    const payload = o.selectAllFiltered ? {
      selectAll: true, q: o.q, path: o.path, scope: o.scope, category: o.category, status: o.status,
    } : { tokens: Array.from(o.selected) };
    const btn = $('#orgBatchReorganizeBtn'); btn.disabled = true;
    try {
      const r = await api('/api/organize/reorganize', { method: 'POST', body: payload });
      toast(`已提交批量重新整理 ${r.queued || 0} 项`);
      o.selected.clear(); o.selectAllFiltered = false;
      await loadOrganizerRecords(); await loadStatus();
    } catch (err) { toast(err.message, true); }
    finally { btn.disabled = false; }
  });
  $('#orgBatchManualBtn').addEventListener('click', () => {
    const o = state.org; if (!o.selectAllFiltered && !o.selected.size) return;
    openBatchManualModal();
  });
  $('#orgBatchDeleteBtn').addEventListener('click', async () => {
    const o = state.org; if (!o.selectAllFiltered && !o.selected.size) return;
    const count = o.selectAllFiltered ? o.total : o.selected.size;
    if (!(await uiConfirm({
      title: '批量删除整理记录', subtitle: `已选 ${count} 项`,
      message: '将联动删除以下本地内容：',
      detail: ['整理硬链接与空整理目录', '原始 STRM 与空 STRM 目录', '整理记录、资源/STRM 记录、队列任务', '手动匹配覆盖；不会删除天翼 CAS 文件', '下次扫描遇到同一 CAS 会重新整理'],
      confirmText: `删除 ${count} 项`, danger: true,
    }))) return;
    const payload = o.selectAllFiltered ? {
      selectAll: true, q: o.q, path: o.path, scope: o.scope, category: o.category, status: o.status,
    } : { tokens: Array.from(o.selected) };
    const btn = $('#orgBatchDeleteBtn'); btn.disabled = true;
    try {
      const r = await api('/api/organize/batch-delete', { method: 'POST', body: payload });
      const failed = r.failed || 0;
      toast(failed ? `已删除 ${r.deleted || 0} 条，失败 ${failed} 条${r.errors && r.errors.length ? '：' + r.errors[0] : ''}` : `已删除 ${r.deleted || 0} 条整理记录`, failed > 0);
      o.selected.clear(); o.selectAllFiltered = false;
      await Promise.all([loadOrganizerRecords(), loadResources(), loadStatus(), loadBlocked()]);
    } catch (err) { toast(err.message, true); }
    finally { updateOrgSelectionInfo(); }
  });
  $('#organizeRunBtn').addEventListener('click', async () => {
    try { await api('/api/organize/run', { method: 'POST' }); toast('已触发增量整理'); await loadOrganizerRecords(); }
    catch (err) { toast(err.message, true); }
  });
  $('#organizeVerifyBtn').addEventListener('click', async () => {
    try { const r = await api('/api/organize/verify', { method: 'POST' }); toast(`已提交校验整理 ${r.queued || 0} 项`); await loadOrganizerRecords(); }
    catch (err) { toast(err.message, true); }
  });

  function orgModalClose() {
    $('#organizeModal').classList.add('hidden');
    state.tm = { token: null, record: null, results: [], selected: null, seasons: [], searchSeq: 0, batch: null };
  }
  function tmSelectedInfoHtml() {
    const sel = state.tm.selected; if (!sel) return '';
    return `<b>${esc(sel.title || '')}</b>${sel.year ? ` (${esc(sel.year)})` : ''} · ${sel.mediaType === 'tv' ? '剧集' : '电影'} · TMDB ${esc(sel.id)}${sel.originalTitle ? `<br>原始标题：${esc(sel.originalTitle)}` : ''}`;
  }
  function renderTmResults() {
    const box = $('#tmResults'); const list = state.tm.results || [];
    if (!list.length) { box.innerHTML = '<div class="browse-empty">没有匹配结果</div>'; return; }
    box.innerHTML = list.map((x, idx) => {
      const selected = state.tm.selected && state.tm.selected.id === x.id && state.tm.selected.mediaType === x.mediaType;
      return `<div class="tm-item ${selected ? 'selected' : ''}" data-tm-idx="${idx}">
        ${x.posterUrl ? `<img src="${esc(x.posterUrl)}" alt="poster" loading="lazy">` : '<div class="tm-item-placeholder"></div>'}
        <div class="tm-info">
          <div class="tm-title">${esc(x.title || x.originalTitle || '')}</div>
          <div class="muted small">${x.mediaType === 'tv' ? '剧集' : '电影'} · ${esc(x.year || '未知年份')}${x.originalTitle ? ' · ' + esc(x.originalTitle) : ''}</div>
          <div class="muted small">${esc((x.overview || '').slice(0, 140))}</div>
        </div>
      </div>`;
    }).join('');
  }
  function showTmMatchPanel(show) {
    $('#tmMatchPanel').classList.toggle('hidden', !show);
    if (!show) $('#tmSelectedInfo').innerHTML = '';
  }
  function updateTmTypeUI() {
    const mt = $('#tmMediaType').value;
    const isTV = mt === 'tv';
    $('#tmSeasonWrap').classList.toggle('hidden', !isTV);
    $('#tmEpisodeWrap').classList.toggle('hidden', !isTV);
  }
  function updateTmConfirmState() {
    const sel = state.tm.selected;
    const batch = state.tm.batch;
    const title = ($('#tmLocalTitle') && $('#tmLocalTitle').value.trim()) || '';
    const ok = !!(batch || sel || title);
    $('#tmConfirmBtn').disabled = !ok;
  }
  function manualPayload() {
    const sel = state.tm.selected;
    const payload = { mediaType: $('#tmMediaType').value };
    if (sel) {
      payload.tmdbId = sel.id;
      payload.mediaType = sel.mediaType || payload.mediaType;
      payload.title = sel.title || '';
      payload.originalTitle = sel.originalTitle || '';
      payload.year = sel.year || 0;
      payload.posterPath = sel.posterPath || '';
    } else {
      payload.tmdbId = 0;
      payload.title = $('#tmLocalTitle').value.trim();
    }
    const cat = $('#tmLocalCategory').value.trim(); if (cat) payload.category = cat;
    const sv = $('#tmSeason').value.trim(); if (sv !== '') payload.season = Number(sv);
    const ev = $('#tmEpisode').value.trim(); if (ev !== '') payload.episode = Number(ev);
    return payload;
  }
  function batchScopePayload() {
    const b = state.tm.batch || {};
    if (b.selectAll) return { selectAll: true, q: b.q || '', path: b.path || '', scope: b.scope || 'all', status: b.status || '', categoryFilter: b.category || '' };
    return { tokens: Array.from(b.tokens || []) };
  }
  function renderBatchPreview(r) {
    const lines = [];
    const pv = r.previews || [];
    lines.push(`将应用：${r.total || 0} 项${r.queued ? `，已入队 ${r.queued} 项` : ''}`);
    pv.slice(0, 5).forEach(x => {
      if (x.error) lines.push(`✗ ${String(x.token || '').slice(0, 8)}：${x.error}`);
      else lines.push(`✓ ${x.preview || ''}`);
    });
    if (pv.length > 5) lines.push(`…其余 ${pv.length - 5} 项`);
    if ((r.errors || []).length) lines.push(`错误 ${r.errors.length} 项：${r.errors.slice(0, 3).join('；')}`);
    $('#tmPreview').textContent = lines.join('\n');
  }
  async function previewTm() {
    const batch = state.tm.batch;
    const sel = state.tm.selected;
    const localTitle = $('#tmLocalTitle').value.trim();
    $('#tmError').textContent = '';
    if (!batch && !sel && !localTitle) { $('#tmError').textContent = '请选择 TMDB 结果或填写本地标题'; updateTmConfirmState(); return; }
    try {
      const payload = manualPayload();
      if (batch) {
        const r = await api('/api/organize/batch-manual-match', { method: 'POST', body: { ...batchScopePayload(), ...payload, preview: true } });
        renderBatchPreview(r);
      } else {
        const r = await api('/api/organize/preview', { method: 'POST', body: { token: state.tm.token, ...payload } });
        const src = recordSourceRel(state.tm.record || {});
        $('#tmPreview').textContent = `原路径：${src}\n整理后：${r.preview}${r.category ? `\n分类：${r.category}` : ''}`;
      }
      updateTmConfirmState();
    } catch (err) {
      $('#tmPreview').textContent = '';
      $('#tmError').textContent = err.message;
      updateTmConfirmState();
    }
  }
  async function selectTmResult(item) {
    state.tm.selected = item;
    $('#tmMediaType').value = item.mediaType === 'tv' ? 'tv' : 'movie';
    $('#tmSelectedInfo').innerHTML = tmSelectedInfoHtml();
    showTmMatchPanel(true);
    updateTmTypeUI();
    renderTmResults();
    updateTmConfirmState();
    await previewTm();
  }
  async function searchTmdb() {
    const q = $('#tmSearch').value.trim();
    if (!q) { toast('请输入搜索关键词', true); return; }
    const type = $('#tmType').value; const year = $('#tmYear').value.trim();
    const seq = ++state.tm.searchSeq;
    $('#tmResults').innerHTML = '<div class="browse-empty">搜索中…</div>';
    try {
      const params = new URLSearchParams({ q }); if (type) params.set('type', type); if (year) params.set('year', year);
      const res = await api('/api/tmdb/search?' + params.toString());
      if (seq !== state.tm.searchSeq) return;
      state.tm.results = res || [];
      renderTmResults();
    } catch (err) {
      if (seq !== state.tm.searchSeq) return;
      state.tm.results = []; $('#tmResults').innerHTML = `<div class="browse-empty error-text">${esc(err.message)}</div>`;
    }
  }
  // Strip CAS suffix, separators and quality/episode tags so the TMDB search
  // keyword matches the clean title instead of the raw cloud file name.
  function cleanSearchTitle(name) {
    if (!name) return '';
    let s = String(name).replace(/\.cas$/i, '');
    s = s.replace(/\[[^\]]*\]|【[^】]*】/g, ' ');
    s = s.replace(/[._]+/g, ' ');
    s = s.replace(/\b(S\d{1,3}E\d{1,4}|E\d{1,4}|EP?\d{1,4})\b.*$/i, ' ');
    s = s.replace(/第\s*\d{1,4}\s*[集话期].*$/, ' ');
    s = s.replace(/\b(4K|2160p|1080p|720p|576p|480p|H\.?26[45]|HEVC|XviD|x26[45]|AAC|AC3|EAC3|DTS(?:-HD)?|TrueHD|Atmos|FLAC|WEB-?DL|WEBRip|BluRay|BDRip|BRRip|HDTV|REMUX|HDR(?:10)?|DoVi|DV|SDR|Proper|REPACK|Extended|Unrated|Remastered|IMAX)\b/gi, ' ');
    s = s.replace(/\b(mkv|mp4|avi|mov|wmv|flv|ts)\b/gi, ' ');
    return s.replace(/[\s\-–—]+/g, ' ').trim();
  }
  function guessMediaTypeFromName(name) {
    const s = String(name || '');
    return /(?:S\d{1,2}E\d{1,3}|E\d{1,3}\b|第\s*\d+\s*[集话期])/i.test(s) ? 'tv' : 'movie';
  }
  function openOrganizeModal(token) {
    const rec = state.org.items.find(x => x.token === token);
    if (!rec) { toast('记录不存在', true); return; }
    state.tm = { token, record: rec, results: [], selected: null, seasons: [], searchSeq: 0, batch: null };
    $('#organizeModalTitle').textContent = `手动整理 · ${rec.title || rec.sourceName || rec.token.slice(0, 8)}`;
    const src = recordSourceRel(rec);
    $('#orgCurrentInfo').innerHTML = `原始路径：${esc(src)}<br>当前整理路径：${esc(rec.targetRel || '尚未生成')}<br>当前分类：${esc(rec.category || '未分类')} · TMDB：${rec.tmdbId ? esc(rec.tmdbId) + '（' + esc(orgMatchLabel(rec.matchSource)) + '）' : '未匹配'}${rec.error ? '<br><span class="error-text">' + esc(rec.error) + '</span>' : ''}`;
    const searchSeed = rec.title || rec.tmdbTitle || cleanSearchTitle(rec.sourceName) || rec.sourceName || '';
    $('#tmSearch').value = searchSeed;
    $('#tmType').value = ''; $('#tmYear').value = '';
    state.tm.results = []; $('#tmResults').innerHTML = '<div class="browse-empty">输入关键词搜索 TMDB（不选也可按本地信息整理）</div>';
    $('#tmError').textContent = ''; $('#tmPreview').textContent = '';
    $('#tmLocalTitle').value = searchSeed;
    $('#tmLocalCategory').value = '';
    // 季/集默认留空：只有填写时才覆盖文件名解析结果。
    $('#tmSeason').value = ''; $('#tmEpisode').value = '';
    $('#tmSeason').placeholder = '留空则使用文件名解析的季';
    $('#tmEpisode').placeholder = '留空则使用文件名解析的集';
    $('#tmMediaType').value = rec.mediaType === 'tv' || rec.tmdbType === 'tv' ? 'tv' : (rec.mediaType === 'movie' ? 'movie' : guessMediaTypeFromName(rec.sourceName));
    $('#organizeModal').classList.remove('hidden');
    showTmMatchPanel(false);
    updateTmTypeUI();
    updateTmConfirmState();
    if (rec.tmdbId) {
      selectTmResult({
        id: rec.tmdbId, mediaType: rec.mediaType || rec.tmdbType || 'movie',
        title: rec.title || rec.tmdbTitle || '', originalTitle: rec.originalTitle || rec.tmdbOriginalTitle || '',
        year: rec.year || rec.tmdbYear || 0, posterPath: rec.posterPath || '',
      });
    } else {
      searchTmdb();
    }
  }
  function openBatchManualModal() {
    const o = state.org;
    const first = o.items.find(r => o.selectAllFiltered || o.selected.has(r.token)) || o.items[0] || {};
    const count = o.selectAllFiltered ? o.total : o.selected.size;
    state.tm = {
      token: null, record: null, results: [], selected: null, seasons: [], searchSeq: 0,
      batch: o.selectAllFiltered
        ? { selectAll: true, q: o.q, path: o.path, scope: o.scope, category: o.category, status: o.status }
        : { selectAll: false, tokens: Array.from(o.selected) },
    };
    $('#organizeModalTitle').textContent = `批量手动整理 · ${count} 项`;
    $('#orgCurrentInfo').innerHTML = `已选 <b>${count}</b> 项。可搜索并选择一个 TMDB 结果统一应用，或填写本地标题（留空则各条使用自己文件名/文件夹解析的标题）；季、集留空时每项使用各自文件名解析的季和集，填写则统一覆盖。`;
    $('#tmSearch').value = ''; $('#tmType').value = ''; $('#tmYear').value = '';
    state.tm.results = []; $('#tmResults').innerHTML = '<div class="browse-empty">输入关键词搜索 TMDB（不选也可直接按本地信息整理）</div>';
    $('#tmError').textContent = ''; $('#tmPreview').textContent = '';
    $('#tmLocalTitle').value = ''; $('#tmLocalCategory').value = '';
    $('#tmSeason').value = ''; $('#tmEpisode').value = '';
    $('#tmSeason').placeholder = '留空则每项使用自身文件名解析的季';
    $('#tmEpisode').placeholder = '留空则每项使用自身文件名解析的集';
    $('#tmMediaType').value = first.mediaType === 'movie' ? 'movie' : 'tv';
    $('#organizeModal').classList.remove('hidden');
    showTmMatchPanel(false);
    updateTmTypeUI();
    updateTmConfirmState();
  }
  $('#organizeModalClose').addEventListener('click', orgModalClose);
  $('#organizeModalCancel').addEventListener('click', orgModalClose);
  $('#tmSearchBtn').addEventListener('click', searchTmdb);
  $('#tmSearch').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); searchTmdb(); } });
  $('#tmResults').addEventListener('click', e => {
    const item = e.target.closest('[data-tm-idx]'); if (!item) return;
    const x = state.tm.results[Number(item.dataset.tmIdx)]; if (x) selectTmResult(x);
  });
  $('#tmMediaType').addEventListener('change', () => {
    updateTmTypeUI();
    updateTmConfirmState();
    previewTm();
  });
  ['#tmSeason', '#tmEpisode'].forEach(sel => $(sel).addEventListener('input', () => previewTm()));
  ['#tmLocalTitle', '#tmLocalCategory'].forEach(sel => $(sel).addEventListener('input', () => updateTmConfirmState()));
  $('#tmPreviewBtn').addEventListener('click', previewTm);
  $('#tmConfirmBtn').addEventListener('click', async () => {
    const sel = state.tm.selected;
    const batch = state.tm.batch;
    const payload = manualPayload();
    if (!batch && !sel && !payload.title) { toast('请选择 TMDB 结果或填写本地标题', true); return; }
    const btn = $('#tmConfirmBtn'); btn.disabled = true;
    try {
      if (batch) {
        const r = await api('/api/organize/batch-manual-match', { method: 'POST', body: { ...batchScopePayload(), ...payload } });
        toast(`已提交批量手动整理 ${r.queued || 0} 项`);
      } else {
        await api(`/api/organize/records/${encodeURIComponent(state.tm.token)}/manual-match`, { method: 'POST', body: payload });
        toast('已保存手动整理，正在重新整理');
      }
      orgModalClose();
      await loadOrganizerRecords(); await loadStatus();
      setTimeout(() => { if ($('#tab-organize').classList.contains('active')) loadOrganizerRecords(); }, 800);
    } catch (err) { toast(err.message, true); updateTmConfirmState(); }
  });
  document.addEventListener('keydown', e => {
    if (e.key === 'Escape' && !$('#organizeModal').classList.contains('hidden')) orgModalClose();
  });
  $('#organizeTable tbody').addEventListener('click', async e => {
    const delBtn = e.target.closest('[data-org-delete]');
    if (delBtn) {
      const token = delBtn.dataset.orgDelete; const name = delBtn.dataset.orgName || '该记录';
      if (!(await uiConfirm({
        title: '删除整理记录', subtitle: name,
        message: '将联动删除以下本地内容：',
        detail: ['整理硬链接与空整理目录', '原始 STRM 与空 STRM 目录', '整理记录、资源/STRM 记录、队列任务', '手动匹配覆盖；不会删除天翼 CAS 文件', '下次扫描遇到同一 CAS 会重新整理'],
        confirmText: '删除记录', danger: true,
      }))) return;
      delBtn.disabled = true;
      try {
        await api(`/api/organize/records/${encodeURIComponent(token)}/delete`, { method: 'POST' });
        toast('整理记录及联动本地文件/数据已删除（未删除天翼 CAS）');
        state.org.selected.delete(token); state.org.selectAllFiltered = false;
        await Promise.all([loadOrganizerRecords(), loadResources(), loadStatus(), loadBlocked()]);
      } catch (err) { toast(err.message, true); delBtn.disabled = false; }
      return;
    }
    const btn = e.target.closest('[data-org-reorganize]'); if (!btn) return;
    openOrganizeModal(btn.dataset.orgReorganize);
  });
  setInterval(() => {
    const active = $('#tab-organize').classList.contains('active');
    const modalOpen = !$('#organizeModal').classList.contains('hidden');
    if (active && !document.hidden && !modalOpen) loadOrganizerRecords();
  }, 5000);

  (async () => {
    try { await api('/api/me'); showApp(); } catch (_) { showLogin(); }
  })();
  setInterval(() => { const active = $('#tab-status').classList.contains('active'); if (active && !document.hidden) loadStatus(); }, 5000);
  setInterval(() => {
    const active = $('#tab-playlogs').classList.contains('active');
    if (active && !document.hidden && $('#playLogAuto').checked) loadPlayLogs(false);
  }, 1500);
})();
