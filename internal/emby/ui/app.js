(() => {
  'use strict';
  const $ = (s, r = document) => r.querySelector(s);
  const $$ = (s, r = document) => Array.from(r.querySelectorAll(s));
  const state = { accounts: [], roots: [], settings: null, status: null, qr: null, qrTimer: null, dirPicker: null, dirPickerAccountId: 0 };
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
    el.textContent = msg; el.className = 'toast' + (bad ? ' bad' : '');
    clearTimeout(el._t); el._t = setTimeout(() => el.classList.add('hidden'), 2800);
  }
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
  async function loadAll() { await Promise.all([loadSettings(), loadAccounts(), loadRoots(), loadStatus(), loadResources(), loadBlocked()]); }

  // tabs
  $$('#tabs .tab').forEach(btn => btn.addEventListener('click', () => {
    $$('#tabs .tab').forEach(b => b.classList.toggle('active', b === btn));
    $$('.tab-panel').forEach(p => p.classList.toggle('active', p.id === 'tab-' + btn.dataset.tab));
    if (btn.dataset.tab === 'status') loadStatus();
    if (btn.dataset.tab === 'resources') loadResources();
    if (btn.dataset.tab === 'blocked') loadBlocked();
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
      $('#statusConfigGrid').innerHTML = [
        kvRow('模块访问地址', esc(s.playBaseUrl || '—'), 'mono'),
        kvRow('Emby 后端地址', esc(s.backendUrl || '—'), 'mono'),
        kvRow('本地 STRM 输出目录', esc(strmDir || '—'), 'mono'),
        kvRow('天翼临时还原目录', esc(s.tempDir || '—'), 'mono'),
        kvRow('天翼账号数量', esc(String(st.accounts ?? 0))),
        kvRow('扫描间隔', esc(`每 ${s.scanIntervalMinutes || 1} 分钟`)),
        kvRow('请求最小间隔', esc(`${s.requestIntervalMs ?? 0} 毫秒`)),
        kvRow('本轮扫描预算', esc(`目录 ${s.maxDirsPerScan || 0} / 请求 ${s.maxRequestsPerScan || 0} / 耗时 ${s.maxScanSeconds || 0} 秒`)),
        kvRow('Emby API Key', s.hasEmbyApiKey ? '已配置' : '未配置'),
        kvRow('自动刷新 Emby 媒体库', s.embyAutoRefresh ? '已开启' : '已关闭'),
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
      if (btn.dataset.acctDel !== undefined) { if (!confirm(`确定删除天翼账号「${a.name}」？`)) return; await api(`/api/accounts/${a.id}`, { method: 'DELETE' }); toast('账号已删除'); await loadAccounts(); return; }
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
    const raw = prompt('请输入新建文件夹名称');
    if (raw === null) return;
    const name = raw.trim();
    if (!name) { toast('文件夹名称不能为空', true); return; }
    if (/[\\/]/.test(name) || name === '.' || name === '..') { toast('文件夹名称不能包含斜杠', true); return; }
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
    if (!confirm(`确定删除监控目录「${r.name || r.remotePath}」？不会删除天翼文件和已有 STRM。`)) return;
    try { await api(`/api/roots/${r.id}`, { method: 'DELETE' }); toast('监控目录已删除'); await loadRoots(); } catch (err) { toast(err.message, true); }
  });

  // settings
  async function loadSettings() {
    try {
      const s = await api('/api/settings'); state.settings = s;
      $('#setPlayBase').value = s.playBaseUrl || ''; $('#setBackend').value = s.backendUrl || '';
      $('#setEmbyKey').value = ''; $('#setClearEmbyKey').checked = false;
      $('#setTempDir').value = s.tempDir || '/189pic_emby_temp'; $('#setStrmDir').value = s.strmDir || '';
      $('#setScanInterval').value = s.scanIntervalMinutes || 60; $('#setReqInterval').value = s.requestIntervalMs ?? 500;
      $('#setMaxDirs').value = s.maxDirsPerScan || 500; $('#setMaxReqs').value = s.maxRequestsPerScan || 500; $('#setMaxSeconds').value = s.maxScanSeconds || 300;
      $('#setTianyiHosts').value = s.tianyiExtraHosts || ''; $('#setEmbyPathMap').value = s.embyPathMap || '';
      $('#setAutoRefresh').checked = !!s.embyAutoRefresh; $('#setStrictHost').checked = !!s.strictDirectHost;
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
      embyAutoRefresh: $('#setAutoRefresh').checked, tempDir: $('#setTempDir').value.trim(),
      strmDir: $('#setStrmDir').value.trim(), scanIntervalMinutes: Number($('#setScanInterval').value),
      requestIntervalMs: Number($('#setReqInterval').value), maxDirsPerScan: Number($('#setMaxDirs').value),
      maxRequestsPerScan: Number($('#setMaxReqs').value), maxScanSeconds: Number($('#setMaxSeconds').value),
      tianyiExtraHosts: $('#setTianyiHosts').value.trim(), embyPathMap: $('#setEmbyPathMap').value.trim(),
      strictDirectHost: $('#setStrictHost').checked, clearEmbyApiKey: $('#setClearEmbyKey').checked,
    };
    const key = $('#setEmbyKey').value.trim(); if (key) payload.embyApiKey = key;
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

  // resources
  function resourceActionButtons(token) {
    return `<button class="btn small danger" data-res-del-cas="${esc(token)}">删除 CAS</button><button class="btn small ghost" data-res-del-strm="${esc(token)}">删除 STRM</button>`;
  }
  async function loadResources() {
    try {
      const list = await api('/api/resources') || [];
      const body = $('#resourcesTable tbody');
      if (!list.length) { body.innerHTML = '<tr><td colspan="6" class="muted">暂无资源</td></tr>'; return; }
      body.innerHTML = list.map(r => `<tr>
        <td><b>${esc(r.targetName)}</b><div class="muted small">${fmtBytes(r.size)}</div></td>
        <td><span class="badge ${r.status === 'active' ? 'ok' : 'warn'}">${esc(r.status)}</span>${r.strmManualDeleted ? '<div class="muted small">STRM 已手动删除</div>' : ''}</td>
        <td>${fmtBytes(r.effectiveSliceSize)}<div class="muted small">${esc(r.sliceSource)}</div></td>
        <td class="mono small">${esc(r.casPath)}</td>
        <td class="mono small">${esc(r.strmFullPath || r.strmPath)}</td>
        <td><div class="row">${resourceActionButtons(r.token)}</div></td></tr>`).join('');
    } catch (err) { toast(err.message, true); }
  }
  document.addEventListener('click', async e => {
    const dcas = e.target.closest('[data-res-del-cas]'); const dstrm = e.target.closest('[data-res-del-strm]');
    if (!dcas && !dstrm) return;
    const btn = dcas || dstrm; const token = btn.dataset.resDelCas || btn.dataset.resDelStrm;
    if (dcas) {
      if (!confirm('确定手动删除天翼上的对应 .cas 文件？不会自动删除 STRM 或目录，删除后无法恢复。')) return;
      try { await api(`/api/resources/${encodeURIComponent(token)}/delete-cas`, { method: 'POST' }); toast('CAS 已手动删除'); await Promise.all([loadResources(), loadBlocked(), loadStatus()]); } catch (err) { toast(err.message, true); }
    } else {
      if (!confirm('确定手动删除本地对应 .strm 文件？')) return;
      try { await api(`/api/resources/${encodeURIComponent(token)}/delete-strm`, { method: 'POST' }); toast('STRM 已手动删除'); await Promise.all([loadResources(), loadBlocked()]); } catch (err) { toast(err.message, true); }
    }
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
        <td><div class="row"><button class="btn small ghost" data-block-recheck="${esc(b.token)}">重新检测</button>${resourceActionButtons(b.token)}</div></td></tr>`).join('');
    } catch (err) { toast(err.message, true); }
  }
  $('#blockedTable').addEventListener('click', async e => {
    const rb = e.target.closest('[data-block-recheck]'); if (!rb) return;
    const btn = rb; btn.disabled = true;
    try {
      const r = await api(`/api/blocked/${encodeURIComponent(rb.dataset.blockRecheck)}/recheck`, { method: 'POST' });
      toast(r.message || '重新检测通过'); await Promise.all([loadBlocked(), loadResources(), loadStatus()]);
    } catch (err) { toast(err.message, true); await Promise.all([loadBlocked(), loadResources()]); }
    finally { btn.disabled = false; }
  });

  (async () => {
    try { await api('/api/me'); showApp(); } catch (_) { showLogin(); }
  })();
  setInterval(() => { const active = $('#tab-status').classList.contains('active'); if (active && !document.hidden) loadStatus(); }, 5000);
})();
