/* 189pic-share admin UI */
(() => {
  'use strict';
  const state = {
    view: 'shares', shares: [], shareView: localStorage.getItem('q2s-share-view') || 'card',
    defaultExts: 'mp4,mkv,avi,ts,m2ts,rmvb,rm,wmv,mov,flv,webm,mpg,mpeg,vob,3gp,m4v,f4v,asf,iso',
    picker: null, tmdb: null, dir: null, renamePlan: null,
  };
  const $ = (s, r = document) => r.querySelector(s);
  const $$ = (s, r = document) => Array.from(r.querySelectorAll(s));
  function on(sel, ev, fn) { const el = $(sel); if (el) el.addEventListener(ev, fn); return el; }
  function esc(s) { return String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c])); }
  function fmtBytes(n) { n = Number(n) || 0; if (n < 1024) return n + ' B'; const u = ['KiB', 'MiB', 'GiB', 'TiB']; let i = -1; do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1); return n.toFixed(n >= 10 ? 1 : 2) + ' ' + u[i]; }
  function fmtTime(ts) { if (!ts) return '—'; const d = new Date(ts * 1000); if (isNaN(d.getTime())) return '—'; const p = x => String(x).padStart(2, '0'); return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`; }
  function statusLabel(s) { return ({ running: '运行中', success: '成功', partial: '部分失败', failed: '失败', canceled: '已停止', complete: '追更完成', following: '追更中', paused: '暂停' }[s] || s || '—'); }
  function badge(s) { return `<span class="badge ${esc(s)}">${esc(statusLabel(s))}</span>`; }
  function toast(msg, isError = false) { const el = $('#toast'); el.textContent = msg; el.className = 'toast' + (isError ? ' error' : ''); clearTimeout(toast._t); toast._t = setTimeout(() => el.classList.add('hidden'), 3500); }
  async function api(path, opts = {}) {
    const options = { headers: {}, ...opts };
    if (options.body && typeof options.body !== 'string') { options.body = JSON.stringify(options.body); options.headers['Content-Type'] = 'application/json'; }
    const res = await fetch(path, options);
    let data = null; try { data = await res.json(); } catch (_) {}
    if (res.status === 401) { showLogin(); throw new Error('未登录'); }
    if (!res.ok) throw new Error((data && data.error) || `请求失败 (${res.status})`);
    return data;
  }
  function showLogin() { $('#loginPage').classList.remove('hidden'); $('#app').classList.add('hidden'); }
  function showApp() { $('#loginPage').classList.add('hidden'); $('#app').classList.remove('hidden'); loadShares(); }
  on('#loginForm', 'submit', async e => {
    e.preventDefault(); $('#loginError').textContent = '';
    try { await api('/api/login', { method: 'POST', body: { password: $('#loginPassword').value } }); showApp(); } catch (err) { $('#loginError').textContent = err.message; }
  });
  on('#logoutBtn', 'click', async () => { try { await api('/api/logout', { method: 'POST' }); } catch (_) {} showLogin(); });

  function switchView(v) {
    state.view = v;
    $$('.tab').forEach(t => t.classList.toggle('active', t.dataset.view === v));
    $$('.view').forEach(x => x.classList.toggle('active', x.id === 'view-' + v));
    if (v === 'shares') loadShares();
    if (v === 'settings') loadSettings();
  }
  $$('.tab').forEach(t => t.addEventListener('click', () => switchView(t.dataset.view)));

  // ---------- modal plumbing ----------
  function showModal(id) { $('#' + id).classList.remove('hidden'); }
  function hideModal(id) { $('#' + id).classList.add('hidden'); }
  document.addEventListener('click', e => {
    const c = e.target.closest('[data-close]'); if (c) hideModal(c.dataset.close);
    if (e.target.classList.contains('modal')) e.target.classList.add('hidden');
  });
  document.addEventListener('keydown', e => { if (e.key === 'Escape') $$('.modal').forEach(m => m.classList.add('hidden')); });

  // ---------- shares ----------
  async function loadShares() {
    try { state.shares = (await api('/api/shares')) || []; renderShares(); } catch (err) { toast(err.message, true); }
  }
  function setShareView(v) {
    state.shareView = v; localStorage.setItem('q2s-share-view', v);
    $('#shareViewList').className = 'btn small ' + (v === 'list' ? 'primary' : 'ghost');
    $('#shareViewCard').className = 'btn small ' + (v === 'card' ? 'primary' : 'ghost');
    renderShares();
  }
  on('#shareViewList', 'click', () => setShareView('list'));
  on('#shareViewCard', 'click', () => setShareView('card'));

  function posterUrl(p) { return p ? `/api/tmdb/image?size=w342&path=${encodeURIComponent(p)}` : ''; }
  function progressHtml(t) {
    const p = t.progress || {};
    return `<div class="progress-label">${esc(p.label || '—')}</div>
      <div class="progress thin"><i style="width:${Math.max(0, Math.min(100, p.percent || 0))}%"></i></div>`;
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
      <button class="btn small ghost" data-share-action="reset" data-id="${t.id}" ${t.running ? 'disabled' : ''}>重置记录</button>
      <button class="btn small danger" data-share-action="delete" data-id="${t.id}" ${t.running ? 'disabled' : ''}>删除</button>`;
  }
  function selectedSummary(t) {
    const items = t.selectedItems || [];
    if (!items.length) return '<span class="muted small">全部内容</span>';
    return items.slice(0, 4).map(it => `<span class="share-chip">${it.isDir ? '📁 ' : '🎬 '}${esc(it.path)}</span>`).join('') + (items.length > 4 ? `<span class="share-chip">+${items.length - 4}</span>` : '');
  }
  function renderShares() {
    const box = $('#sharesList');
    if (!box) return;
    if (!state.shares.length) { box.innerHTML = '<div class="card empty-state">还没有分享任务。点击「新建分享任务」，粘贴分享链接并选择要转存的目录。</div>'; return; }
    if (state.shareView === 'list') {
      box.innerHTML = `<div class="table-wrap card"><table><thead><tr><th>封面</th><th>任务 / TMDB</th><th>目标目录</th><th>已选内容</th><th>追更进度</th><th>状态</th><th>操作</th></tr></thead><tbody>${state.shares.map(t => `
        <tr>
          <td>${t.tmdbPosterPath ? `<img src="${posterUrl(t.tmdbPosterPath)}" style="width:42px;aspect-ratio:2/3;object-fit:cover;border-radius:4px">` : (t.tmdbMediaType === 'movie' ? '🎬' : '📺')}</td>
          <td><b>${esc(t.name)}</b><br><span class="muted small">${t.tmdbId ? esc(t.tmdbTitle || '') + ' · ' + esc(t.tmdbMediaType) + (t.tmdbYear ? ' · ' + t.tmdbYear : '') : '未匹配 TMDB'}</span><br><span class="muted small">${esc(t.shareUrl)}</span></td>
          <td>${esc(t.savePath)}</td>
          <td>${selectedSummary(t)}</td>
          <td style="min-width:150px">${progressHtml(t)}</td>
          <td>${badge(t.running ? 'running' : (t.lastStatus || ''))}<br><span class="muted small">${esc(t.lastMessage || '尚未检查')}</span></td>
          <td><div class="row">${shareActions(t)}</div></td>
        </tr>`).join('')}</tbody></table></div>`;
      return;
    }
    box.innerHTML = `<div class="share-grid">${state.shares.map(t => `
      <div class="card share-card">
        ${t.tmdbPosterPath ? `<img class="share-poster" loading="lazy" src="${posterUrl(t.tmdbPosterPath)}" alt="封面">` : `<div class="share-poster">${t.tmdbMediaType === 'movie' ? '🎬' : '📺'}</div>`}
        <div class="share-card-body">
          <div class="job-title">${esc(t.name)} ${badge(t.running ? 'running' : (t.lastStatus || ''))}</div>
          <div class="muted small">${t.tmdbId ? `${esc(t.tmdbTitle || '')}${t.tmdbYear ? ' (' + t.tmdbYear + ')' : ''} · ${t.tmdbMediaType === 'tv' ? '剧集 S' + String(t.tmdbSeason || 1).padStart(2, '0') : '电影'}` : '未匹配 TMDB'}</div>
          ${progressHtml(t)}
          <div class="muted small">📁 ${esc(t.savePath)}<br>🎞 ${esc(t.extensions)} · ⏱ 每 ${t.intervalMinutes} 分钟<br>📦 已转存 ${t.savedCount || 0} 个${t.enabled ? ' · 自动追更' : ' · 手动'}</div>
          <div class="share-chips">${selectedSummary(t)}</div>
          <div class="muted small">${t.lastCheckAt ? '上次：' + fmtTime(t.lastCheckAt) + ' · ' + esc(t.lastMessage || '') : '尚未检查'}</div>
        </div>
        <div class="share-card-actions">${shareActions(t)}</div>
      </div>`).join('')}</div>`;
  }
  on('#addShareBtn', 'click', () => openShareModal(null));
  on('#sharesList', 'click', async e => {
    const btn = e.target.closest('[data-share-action]'); if (!btn) return;
    const id = Number(btn.dataset.id); const t = state.shares.find(x => x.id === id);
    try {
      const act = btn.dataset.shareAction;
      if (act === 'edit') openShareModal(t);
      else if (act === 'check') { await api(`/api/shares/${id}/check`, { method: 'POST' }); toast('已开始检查'); loadShares(); }
      else if (act === 'stop') { await api(`/api/shares/${id}/stop`, { method: 'POST' }); toast('已发送停止信号'); loadShares(); }
      else if (act === 'complete' || act === 'reopen') {
        const res = await api(`/api/shares/${id}/complete`, { method: 'POST', body: { complete: act === 'complete' } });
        toast(res.warning || (act === 'complete' ? '已标记追更完成' : '已重新打开追更'));
        loadShares();
      } else if (act === 'reset') {
        if (!confirm('清空该任务的已转存记录？下次检查会重新扫描已选内容。')) return;
        const res = await api(`/api/shares/${id}/reset`, { method: 'POST' }); toast(`已清空 ${res.cleared || 0} 条记录`); loadShares();
      } else if (act === 'delete') {
        if (!confirm(`确定删除分享任务「${t ? t.name : id}」？`)) return;
        await api(`/api/shares/${id}`, { method: 'DELETE' }); toast('已删除'); loadShares();
      }
    } catch (err) { toast(err.message, true); }
  });

  // selected share content tree
  function selKey(it) { return it.fid || it.path; }
  function isAncestorSel(it) {
    if (!state.picker) return false;
    for (const x of state.picker.selected.values()) {
      if (x.isDir && x.path !== it.path && it.path.startsWith(x.path + '/')) return true;
    }
    return false;
  }
  function isChecked(it) { return state.picker.selected.has(selKey(it)) || isAncestorSel(it); }
  function initPicker(url, passcode, selected) {
    state.picker = { url: url || '', passcode: passcode || '', root: [], children: {}, expanded: {}, loading: {}, selected: new Map() };
    (selected || []).forEach(it => state.picker.selected.set(selKey(it), { fid: it.fid, path: it.path, name: it.name, isDir: !!it.isDir }));
  }
  function renderPickSummary() {
    const p = state.picker; if (!p) return;
    const items = Array.from(p.selected.values());
    $('#sharePickSummary').innerHTML = items.length
      ? items.map(it => `<span class="share-chip">${it.isDir ? '📁 ' : '🎬 '}${esc(it.path)} <a href="#" data-unselect="${esc(selKey(it))}" style="text-decoration:none">×</a></span>`).join('')
      : '<span class="muted small">未选择（旧任务/留空按全部内容转存；建议勾选）</span>';
  }
  async function loadPickerRoot() {
    const p = state.picker; if (!p) return;
    $('#shareTree').innerHTML = '<span class="muted small">读取中…</span>';
    try {
      const entries = await api('/api/shares/browse', { method: 'POST', body: { shareUrl: p.url, passcode: p.passcode } });
      p.root = (entries || []).map(e => ({ fid: e.fid, name: e.name, isDir: e.isDir, size: e.size, path: '/' + e.name }));
      p.children = {}; p.expanded = {};
      renderTree(); renderPickSummary();
    } catch (err) { $('#shareTree').innerHTML = `<span class="error-text">${esc(err.message)}</span>`; }
  }
  function treeRows(items, depth) {
    const p = state.picker;
    return items.map(it => {
      const key = it.fid || it.path;
      const checked = isChecked(it);
      const covered = isAncestorSel(it);
      const exp = p.expanded[it.fid];
      const kids = it.isDir && exp ? (p.children[it.fid] ? treeRows(p.children[it.fid], depth + 1) : `<div class="share-tree-row" style="padding-left:${(depth + 2) * 16}px"><span class="muted small">加载中…</span></div>`) : '';
      return `<div class="share-tree-row" style="padding-left:${depth * 16}px">
        <input type="checkbox" data-tree-check="${esc(key)}" ${checked ? 'checked' : ''} ${covered ? 'disabled' : ''}>
        ${it.isDir ? `<button type="button" class="icon-btn" style="padding:0 4px" data-tree-expand="${esc(it.fid)}">${exp ? '▾' : '▸'}</button>` : '<span class="spacer"></span>'}
        <span>${it.isDir ? '📁' : '🎬'}</span>
        <span class="tname" title="${esc(it.path)}">${esc(it.name)}</span>
        ${!it.isDir ? `<span class="tsize">${fmtBytes(it.size)}</span>` : ''}
      </div>${kids}`;
    }).join('');
  }
  function renderTree() {
    const p = state.picker; if (!p) return;
    $('#shareTree').innerHTML = p.root.length ? treeRows(p.root, 0) : '<span class="muted small">分享内没有内容</span>';
    renderPickSummary();
  }
  function findItemByKey(key) {
    const p = state.picker; if (!p) return null;
    const stack = [...p.root];
    for (const items of Object.values(p.children)) stack.push(...items);
    return stack.find(it => (it.fid || it.path) === key) || null;
  }
  on('#shareTree', 'click', async e => {
    const exp = e.target.closest('[data-tree-expand]');
    if (exp) {
      const fid = exp.dataset.treeExpand; const p = state.picker;
      if (p.expanded[fid]) { delete p.expanded[fid]; renderTree(); return; }
      p.expanded[fid] = true;
      if (!p.children[fid]) {
        renderTree();
        try {
          const entries = await api('/api/shares/browse', { method: 'POST', body: { shareUrl: p.url, passcode: p.passcode, pdirFid: fid } });
          const parent = (() => { const st = [...p.root]; for (const items of Object.values(p.children)) st.push(...items); return st.find(x => x.fid === fid); })();
          const base = parent ? parent.path : '';
          p.children[fid] = (entries || []).map(x => ({ fid: x.fid, name: x.name, isDir: x.isDir, size: x.size, path: base + '/' + x.name }));
        } catch (err) { toast(err.message, true); delete p.expanded[fid]; }
      }
      renderTree(); return;
    }
    const cb = e.target.closest('[data-tree-check]');
    if (cb) {
      const key = cb.dataset.treeCheck; const it = findItemByKey(key); if (!it) return;
      const p = state.picker;
      if (cb.checked) {
        p.selected.set(selKey(it), { fid: it.fid, path: it.path, name: it.name, isDir: it.isDir });
        if (it.isDir) {
          for (const [k, x] of Array.from(p.selected.entries())) {
            if (x.path !== it.path && x.path.startsWith(it.path + '/')) p.selected.delete(k);
          }
        }
      } else {
        p.selected.delete(selKey(it));
        if (it.isDir) {
          for (const [k, x] of Array.from(p.selected.entries())) {
            if (x.path.startsWith(it.path + '/')) p.selected.delete(k);
          }
        }
      }
      renderTree();
    }
  });
  on('#sharePickSummary', 'click', e => {
    const a = e.target.closest('[data-unselect]'); if (!a || !state.picker) return;
    e.preventDefault(); state.picker.selected.delete(a.dataset.unselect); renderTree();
  });
  on('#loadShareBtn', 'click', () => {
    const url = $('#shareUrl').value.trim(), pass = $('#sharePasscode').value.trim();
    if (!url) { toast('请填写分享链接', true); return; }
    if (state.picker && (state.picker.url !== url || state.picker.passcode !== pass)) {
      state.picker.selected.clear();
    }
    if (!state.picker || state.picker.url !== url || state.picker.passcode !== pass) initPicker(url, pass, []);
    loadPickerRoot();
  });

  // ---------- directory picker (select/create/rename) ----------
  function dirPath() { return '/' + state.dir.stack.map(x => x.name).join('/'); }
  async function openDirPicker(fieldId) {
    state.dir = { stack: [], fieldId };
    $('#dirModalTitle').textContent = '选择夸克目录';
    showModal('dirModal');
    loadDirCurrent();
  }
  async function loadDirCurrent() {
    const d = state.dir; if (!d) return;
    const fid = d.stack.length ? d.stack[d.stack.length - 1].fid : '';
    try {
      const entries = await api('/api/browse?cloud=quark' + (fid ? '&fid=' + encodeURIComponent(fid) : ''));
      d.entries = (entries || []).filter(x => x.isDir);
      $('#dirError').textContent = '';
      renderDir();
    } catch (err) { $('#dirError').textContent = err.message; $('#dirList').innerHTML = ''; }
  }
  function renderDir() {
    const d = state.dir;
    const cur = dirPath();
    const parts = ['<button type="button" data-crumb="-1">根目录</button>'];
    d.stack.forEach((s, i) => { parts.push('<span>/</span>', `<button type="button" data-crumb="${i}">${esc(s.name)}</button>`); });
    parts.push('<span class="muted small">（当前：' + esc(cur) + '）</span>');
    $('#dirCrumb').innerHTML = parts.join('');
    $('#dirRenameCurrentBtn').disabled = d.stack.length === 0;
    const items = d.entries || [];
    $('#dirList').innerHTML = items.length ? items.map(e => `<div class="dir-row">
      <span>📁</span><span class="dname" data-dir-enter="${esc(e.id)}" data-dir-name="${esc(e.name)}">${esc(e.name)}</span>
      <button type="button" class="btn ghost small" data-dir-rename="${esc(e.id)}" data-dir-name="${esc(e.name)}">重命名</button>
    </div>`).join('') : '<div class="empty-state muted small" style="padding:16px">此目录为空</div>';
  }
  function updateFormPath(oldPrefix, newPath) {
    if (!state.dir || !state.dir.fieldId) return;
    const el = $('#' + state.dir.fieldId); if (!el) return;
    const v = el.value.trim();
    if (!v) { if (state.dir.fieldId !== 'shareSavePath') el.value = newPath; return; }
    if (v === oldPrefix || v.startsWith(oldPrefix + '/')) el.value = newPath + v.slice(oldPrefix.length);
  }
  on('#dirCrumb', 'click', e => { const b = e.target.closest('[data-crumb]'); if (!b) return; const i = Number(b.dataset.crumb); state.dir.stack = i < 0 ? [] : state.dir.stack.slice(0, i + 1); loadDirCurrent(); });
  on('#dirList', 'click', e => {
    const enter = e.target.closest('[data-dir-enter]');
    if (enter) { state.dir.stack.push({ fid: enter.dataset.dirEnter, name: enter.dataset.dirName }); loadDirCurrent(); return; }
    const ren = e.target.closest('[data-dir-rename]');
    if (ren) renameDirRow(ren.dataset.dirRename, ren.dataset.dirName);
  });
  async function renameDirRow(fid, oldName) {
    const nn = prompt(`重命名目录「${oldName}」为：`, oldName); if (!nn || nn.trim() === oldName) return;
    try {
      const parentPath = dirPath();
      const res = await api('/api/quark/rename-dir', { method: 'POST', body: { fid, parentPath, oldName, newName: nn.trim() } });
      updateFormPath(parentPath === '/' ? '/' + oldName : parentPath + '/' + oldName, res.path);
      toast('目录已重命名'); loadDirCurrent();
    } catch (err) { $('#dirError').textContent = err.message; toast(err.message, true); }
  }
  on('#dirNewBtn', 'click', async () => {
    const name = prompt('新建文件夹名称：'); if (!name || !name.trim()) return;
    try {
      await api('/api/quark/mkdir', { method: 'POST', body: { parentPath: dirPath(), name: name.trim() } });
      toast('文件夹已创建'); loadDirCurrent();
    } catch (err) { $('#dirError').textContent = err.message; toast(err.message, true); }
  });
  on('#dirRenameCurrentBtn', 'click', async () => {
    const d = state.dir; if (!d || !d.stack.length) return;
    const last = d.stack[d.stack.length - 1];
    const parentPath = '/' + d.stack.slice(0, -1).map(x => x.name).join('/');
    const oldPath = dirPath();
    const nn = prompt(`重命名当前目录「${last.name}」为：`, last.name); if (!nn || nn.trim() === last.name) return;
    try {
      const res = await api('/api/quark/rename-dir', { method: 'POST', body: { fid: last.fid, parentPath, oldName: last.name, newName: nn.trim() } });
      last.name = nn.trim();
      updateFormPath(oldPath, res.path);
      toast('目录已重命名'); loadDirCurrent();
    } catch (err) { $('#dirError').textContent = err.message; toast(err.message, true); }
  });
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

  // ---------- share modal + TMDB ----------
  async function loadTransferJobs(selectedId) {
    const sel = $('#shareTransferJob');
    sel.innerHTML = '<option value="0">不关联</option>';
    try {
      const jobs = await api('/api/transfer/jobs');
      (jobs || []).forEach(j => { sel.innerHTML += `<option value="${j.id}">${esc(j.name)}（${esc(j.sourcePath)}）${j.externalGate ? ' 🔒' : ''}</option>`; });
    } catch (_) { /* not configured */ }
    sel.value = String(selectedId || 0);
    if (sel.value !== String(selectedId || 0)) sel.value = '0';
  }
  function resetTmdb() {
    state.tmdb = { selected: null, seasons: [], results: [] };
    $('#tmdbResults').innerHTML = '';
    const box = $('#tmdbSelected'); box.classList.add('hidden'); box.innerHTML = '';
  }
  function initTmdbFromTask(t) {
    state.tmdb = { selected: null, seasons: [], results: [] };
    if (t && t.tmdbId) {
      state.tmdb.selected = {
        id: t.tmdbId, mediaType: t.tmdbMediaType, title: t.tmdbTitle || '', originalTitle: t.tmdbOriginalTitle || '',
        year: t.tmdbYear || 0, posterPath: t.tmdbPosterPath || '', season: t.tmdbSeason || 1, totalEpisodes: t.tmdbTotalEpisodes || 0,
      };
    }
    renderTmdbSelected();
  }
  function renderTmdbSelected() {
    const box = $('#tmdbSelected'); const s = state.tmdb && state.tmdb.selected;
    if (!s) { box.classList.add('hidden'); box.innerHTML = ''; return; }
    box.classList.remove('hidden');
    const seasons = state.tmdb.seasons || [];
    const seasonSelect = s.mediaType === 'tv' && seasons.length
      ? `<label class="field" style="max-width:180px"><span>季</span><select id="tmdbSeasonSelect">${seasons.map(x => `<option value="${x.seasonNumber}" ${x.seasonNumber === s.season ? 'selected' : ''}>第 ${x.seasonNumber} 季（${x.episodeCount} 集）</option>`).join('')}</select></label>`
      : '';
    box.innerHTML = `${s.posterPath ? `<img src="${posterUrl(s.posterPath)}">` : '<div style="width:74px;height:111px;background:#e8eef5;border-radius:6px;display:flex;align-items:center;justify-content:center">' + (s.mediaType === 'movie' ? '🎬' : '📺') + '</div>'}
      <div style="flex:1">
        <div><b>${esc(s.title)}</b> ${s.year ? '(' + s.year + ')' : ''} <span class="badge">${s.mediaType === 'tv' ? '剧集' : '电影'}</span></div>
        <div class="muted small">${esc(s.originalTitle || '')}</div>
        <div class="muted small">TMDB ID: ${s.id}${s.mediaType === 'tv' && s.totalEpisodes ? ' · 已选 ' + s.season + ' 季 · 共 ' + s.totalEpisodes + ' 集' : ''}</div>
        <div style="margin-top:6px">${seasonSelect}</div>
      </div>`;
    const ss = $('#tmdbSeasonSelect');
    if (ss) ss.addEventListener('change', () => {
      const sn = Number(ss.value); const found = (state.tmdb.seasons || []).find(x => x.seasonNumber === sn);
      s.season = sn; s.totalEpisodes = found ? found.episodeCount : 0; renderTmdbSelected();
    });
  }
  async function selectTmdb(r) {
    state.tmdb.selected = { id: r.id, mediaType: r.mediaType, title: r.title, originalTitle: r.originalTitle || '', year: r.year || 0, posterPath: r.posterPath || '', season: 1, totalEpisodes: 0 };
    state.tmdb.seasons = [];
    renderTmdbSelected();
    if (r.mediaType === 'tv') {
      try {
        const seasons = await api(`/api/tmdb/tv/${r.id}/seasons`);
        const regular = (seasons || []).filter(x => x.seasonNumber > 0);
        state.tmdb.seasons = regular.length ? regular : (seasons || []);
        const pick = state.tmdb.seasons.find(x => x.seasonNumber === 1) || state.tmdb.seasons[0];
        if (pick) { state.tmdb.selected.season = pick.seasonNumber; state.tmdb.selected.totalEpisodes = pick.episodeCount || 0; }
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
    $$('.tmdb-item').forEach(x => x.classList.remove('selected')); el.classList.add('selected');
    selectTmdb(r);
  });
  on('#tmdbClearBtn', 'click', resetTmdb);

  async function openShareModal(t) {
    $('#shareModalTitle').textContent = t ? '编辑分享任务' : '新建分享任务';
    $('#shareId').value = t ? t.id : '';
    $('#shareName').value = t ? t.name : '';
    $('#shareUrl').value = t ? t.shareUrl : '';
    $('#sharePasscode').value = t ? (t.passcode || '') : '';
    $('#shareInterval').value = t ? t.intervalMinutes : 30;
    $('#shareSavePath').value = t ? t.savePath : '';
    $('#shareExtensions').value = t ? t.extensions : state.defaultExts;
    $('#shareRenamePattern').value = t ? (t.renamePattern || '') : '';
    $('#shareRenameTemplate').value = t ? (t.renameTemplate || '') : '';
    $('#shareEnabled').checked = t ? t.enabled : true;
    $('#shareFormError').textContent = '';
    $('#tmdbQuery').value = t ? (t.tmdbTitle || t.name || '') : '';
    $('#tmdbYear').value = '';
    initTmdbFromTask(t);
    initPicker(t ? t.shareUrl : '', t ? (t.passcode || '') : '', t ? t.selectedItems : []);
    $('#shareTree').innerHTML = '<span class="muted small">点击「读取分享」加载内容</span>';
    renderPickSummary();
    loadTransferJobs(t ? t.transferJobId : 0);
    showModal('shareModal');
    if (t && t.shareUrl) loadPickerRoot();
  }
  on('#shareForm', 'submit', async e => {
    e.preventDefault();
    const id = $('#shareId').value;
    const p = state.picker || { selected: new Map() };
    const s = state.tmdb && state.tmdb.selected;
    const payload = {
      name: $('#shareName').value, shareUrl: $('#shareUrl').value, passcode: $('#sharePasscode').value,
      savePath: $('#shareSavePath').value, extensions: $('#shareExtensions').value,
      intervalMinutes: Math.max(1, Math.floor(Number($('#shareInterval').value)) || 30),
      enabled: $('#shareEnabled').checked, renamePattern: $('#shareRenamePattern').value, renameTemplate: $('#shareRenameTemplate').value,
      selectedItems: Array.from(p.selected.values()),
      transferJobId: Number($('#shareTransferJob').value) || 0,
    };
    if (s) {
      Object.assign(payload, {
        tmdbId: s.id, tmdbMediaType: s.mediaType, tmdbTitle: s.title, tmdbOriginalTitle: s.originalTitle,
        tmdbYear: s.year, tmdbPosterPath: s.posterPath, tmdbSeason: s.season, tmdbTotalEpisodes: s.totalEpisodes,
      });
    }
    try {
      if (id) await api(`/api/shares/${id}`, { method: 'PUT', body: payload });
      else await api('/api/shares', { method: 'POST', body: payload });
      hideModal('shareModal'); toast('分享任务已保存'); loadShares();
    } catch (err) { $('#shareFormError').textContent = err.message; }
  });

  // ---------- batch rename ----------
  function renamePayload() { return { path: $('#renamePath').value.trim(), pattern: $('#renamePattern').value, template: $('#renameTemplate').value, recursive: $('#renameRecursive').checked, taskName: $('#renameTaskName').value.trim() }; }
  function renderRename(res, applied) {
    const box = $('#renameResult'), btn = $('#renameApplyBtn');
    if (!res) { box.innerHTML = ''; btn.disabled = true; return; }
    btn.disabled = applied || !res.rename;
    const st = { rename: '待重命名', renamed: '已重命名', skip: '跳过', conflict: '冲突', error: '错误' };
    const summary = applied
      ? `已执行：成功 ${res.renamed || 0}，失败 ${res.failed || 0}，跳过 ${res.skip || 0}，冲突 ${res.conflict || 0}`
      : `共 ${res.total || 0} 个文件，匹配 ${res.matched || 0}：待重命名 ${res.rename || 0}，跳过 ${res.skip || 0}，冲突 ${res.conflict || 0}，错误 ${res.error || 0}`;
    box.innerHTML = `<p class="muted small">${esc(summary)}</p>` + ((res.items || []).length ? `<table><thead><tr><th>文件</th><th>新名称</th><th>状态</th><th>说明</th></tr></thead><tbody>${res.items.map(it => `<tr><td>${esc(it.relPath)}</td><td>${esc(it.newName)}</td><td>${esc(st[it.status] || it.status)}</td><td>${esc(it.reason || '')}</td></tr>`).join('')}</tbody></table>` : '<div class="empty-state">没有匹配的文件</div>');
  }
  on('#renamePreviewBtn', 'click', async () => {
    try { const res = await api('/api/rename/preview', { method: 'POST', body: renamePayload() }); state.renamePlan = res; renderRename(res, false); }
    catch (err) { state.renamePlan = null; renderRename(null, false); toast(err.message, true); }
  });
  on('#renameApplyBtn', 'click', async () => {
    if (!state.renamePlan || !state.renamePlan.rename) return;
    if (!confirm(`确定执行 ${state.renamePlan.rename} 个文件的重命名？`)) return;
    try { const res = await api('/api/rename/apply', { method: 'POST', body: renamePayload() }); state.renamePlan = null; renderRename(res, true); toast(`重命名完成：成功 ${res.renamed || 0}，失败 ${res.failed || 0}`); }
    catch (err) { toast(err.message, true); }
  });

  // ---------- settings ----------
  function parseProxy(raw) {
    try { const u = new URL(raw); let user = '', pass = ''; if (u.username) { user = decodeURIComponent(u.username); pass = u.password ? decodeURIComponent(u.password) : ''; } return { proto: u.protocol.replace(':', '').toUpperCase(), host: u.hostname, port: u.port, user, pass }; }
    catch (_) { return { proto: '', host: '', port: '', user: '', pass: '' }; }
  }
  function buildProxy() {
    const proto = $('#metaProxyProto').value, host = $('#metaProxyHost').value.trim();
    if (!proto || !host) return '';
    const port = $('#metaProxyPort').value.trim(), user = $('#metaProxyUser').value, pass = $('#metaProxyPass').value;
    const auth = user ? encodeURIComponent(user) + (pass ? ':' + encodeURIComponent(pass) : '') + '@' : '';
    return `${proto.toLowerCase()}://${auth}${host}${port ? ':' + port : ''}`;
  }
  async function loadSettings() {
    try {
      const s = await api('/api/settings'); state.defaultExts = s.defaultExts || state.defaultExts;
      $('#quarkCookie').value = s.quarkCookie || '';
      $('#tmdbApiKey').value = s.tmdbApiKey || '';
      const p = parseProxy(s.metaProxy || '');
      $('#metaProxyProto').value = p.proto || ''; $('#metaProxyHost').value = p.host || ''; $('#metaProxyPort').value = p.port || '';
      $('#metaProxyUser').value = p.user || ''; $('#metaProxyPass').value = p.pass || '';
      $('#transferUrl').value = s.transferUrl || ''; $('#transferToken').value = s.transferToken || '';
    } catch (err) { toast(err.message, true); }
  }
  on('#saveQuarkBtn', 'click', async () => { try { await api('/api/settings', { method: 'PUT', body: { quarkCookie: $('#quarkCookie').value } }); toast('夸克 Cookie 已保存'); } catch (err) { toast(err.message, true); } });
  on('#saveTmdbBtn', 'click', async () => { try { await api('/api/settings', { method: 'PUT', body: { tmdbApiKey: $('#tmdbApiKey').value, metaProxy: buildProxy() } }); toast('TMDB 配置已保存'); } catch (err) { toast(err.message, true); } });
  on('#testTmdbBtn', 'click', async () => {
    try {
      await api('/api/settings', { method: 'PUT', body: { tmdbApiKey: $('#tmdbApiKey').value, metaProxy: buildProxy() } });
      const r = await api('/api/tmdb/test', { method: 'POST' }); toast(r.ok ? 'TMDB 连接成功' : '已测试');
    } catch (err) { toast(err.message, true); }
  });
  on('#saveTransferBtn', 'click', async () => { try { await api('/api/settings', { method: 'PUT', body: { transferUrl: $('#transferUrl').value, transferToken: $('#transferToken').value } }); toast('传输模块配置已保存'); } catch (err) { toast(err.message, true); } });
  on('#testTransferBtn', 'click', async () => {
    try {
      await api('/api/settings', { method: 'PUT', body: { transferUrl: $('#transferUrl').value, transferToken: $('#transferToken').value } });
      const r = await api('/api/transfer/test', { method: 'POST' }); toast(r.ok ? '传输模块连接成功' : '已测试');
    } catch (err) { toast(err.message, true); }
  });
  on('#changePwdBtn', 'click', async () => {
    try { await api('/api/password', { method: 'POST', body: { current: $('#pwdCurrent').value, new: $('#pwdNew').value } }); $('#pwdCurrent').value = ''; $('#pwdNew').value = ''; toast('密码已修改'); }
    catch (err) { toast(err.message, true); }
  });

  // ---------- boot ----------
  setShareView(state.shareView);
  (async () => { try { await api('/api/me'); showApp(); } catch (_) { showLogin(); } })();
})();
