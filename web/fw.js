// 「固件」页：刷固件、备份参数、同步参考飞机的参数。逻辑都在后端（fwflash.go / fwparams.go），这里只显示和点按钮。
window.Fw = (function () {
  const $ = (s) => document.querySelector(s);
  const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
  const num = (v) => v == null ? '--' : (Number.isInteger(v) ? String(v) : (Math.abs(v) < 0.001 && v !== 0 ? v.toExponential(3) : String(+v.toPrecision(6))));
  async function api(method, url, body, raw) {
    const r = await fetch(url, { method, headers: body && !raw ? { 'Content-Type': 'application/json' } : {}, body: raw ? body : (body ? JSON.stringify(body) : undefined) });
    const j = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(j.error || r.statusText);
    return j;
  }
  const sel = () => (window.App && App.sel()) || 0;
  let images = {}, cur = null, diff = null, flashTimer = null, syncTimer = null, lastSource = 'builtin';

  function fwText(f) {
    if (!f) return '<span class="muted">没有</span>';
    return `编译 ${esc(f.build_time)}，${(f.size / 1024).toFixed(0)} KB，板子 ID ${f.board_id}`;
  }
  function renderImages() {
    $('#fwBuiltin').innerHTML = fwText(images.builtin);
    $('#fwFlashBuiltin').disabled = !images.builtin;
    $('#fwUpInfo').innerHTML = images.upload ? '已载入：' + esc(images.upload.name) + '，' + fwText(images.upload) : '';
    $('#fwFlashUp').disabled = !images.upload;
    const r = images.ref;
    $('#refInfo').innerHTML = r ? `参考参数：sysid ${r.sys} 的飞机，${esc(r.time)} 存的，共 ${r.count} 项。${esc(r.note || '')}` : '这个版本的地面站没有内置参考参数。';
    renderCur();
  }
  function renderCur() {
    if (!cur) { $('#fwCur').innerHTML = '<span class="muted">点“读取”（要连着飞控）</span>'; return; }
    if (cur.err) { $('#fwCur').textContent = cur.err; return; }
    let s = `${esc(cur.hw || '')} ${esc(cur.variant || '')}，编译 ${esc(cur.build || '?')}`;
    const b = images.builtin;
    if (b && cur.build_unix) {
      const d = cur.build_unix - b.build_unix;
      s += Math.abs(d) < 300 ? ' <b style="color:var(--ok)">和内置固件是同一版</b>'
        : (d < 0 ? ' <b style="color:var(--warn)">比内置固件旧，可以更新</b>' : ' <span class="muted">（比内置固件新）</span>');
    }
    $('#fwCur').innerHTML = s;
  }
  async function loadImages() { images = await api('GET', '/api/fw/images').catch(() => ({})); renderImages(); }
  async function readCur() {
    if (!sel()) { cur = { err: '没有连着飞机' }; renderCur(); return; }
    $('#fwCur').textContent = '读取中…';
    cur = await api('GET', '/api/fw/version?sys=' + sel()).catch((e) => ({ err: e.message }));
    renderCur();
  }

  // ---------- 刷写 ----------
  async function flash(source, force) {
    lastSource = source;
    const inBL = $('#fwInBL').checked;
    const sys = inBL ? 0 : sel();
    if (!inBL && !sys) { alertMsg('没有连着飞机。如果飞控停在 bootloader，勾上下面那个选项再点。'); return; }
    if (!force && !confirm('确认刷固件？\n\n刷的过程中不要拔 USB 线，大约 1–2 分钟。飞控会重启，刷完自动重连。')) return;
    $('#fwForce').innerHTML = '';
    try {
      await api('POST', '/api/fw/flash', { sys, source, force: !!force });
      pollFlash();
    } catch (e) { alertMsg(e.message); }
  }
  function alertMsg(m) { $('#fwPhase').textContent = m; }
  function pollFlash() {
    clearInterval(flashTimer);
    flashTimer = setInterval(async () => {
      const j = await api('GET', '/api/fw/flash').catch(() => null);
      if (!j) return;
      $('#fwBar').style.width = (j.pct || 0) + '%';
      $('#fwBar').parentElement.className = 'bar' + (j.done ? (j.err ? ' bad' : ' ok') : '');
      $('#fwPhase').textContent = j.running ? j.phase + '…' : (j.done ? (j.err ? '' : '刷写完成') : '');
      $('#fwLog').textContent = (j.log || []).join('\n');
      $('#fwLog').scrollTop = 1e9;
      if (!j.running) {
        clearInterval(flashTimer);
        if (j.err && j.err.startsWith('NEED_FORCE:')) {
          $('#fwForce').innerHTML = esc(j.err.slice(11)) + '<br><button id="fwForceGo" class="danger">我确认，继续刷</button> <span class="muted">（飞控已重启回原来的固件，点了会重新进 bootloader）</span>';
          $('#fwForceGo').onclick = () => flash(lastSource, true);
          $('#fwPhase').textContent = '板子 ID 需要确认';
        } else if (j.err) {
          $('#fwPhase').textContent = '失败：' + j.err;
        } else if (j.done) {
          setTimeout(readCur, 4000);
        }
      }
    }, 500);
  }

  // ---------- 备份 ----------
  async function loadBackups() {
    const s = sel();
    const list = s ? await api('GET', '/api/fw/backups?sys=' + s).catch(() => []) : [];
    $('#pbList').innerHTML = list.length ? list.slice(0, 40).map((b) =>
      `<div><a href="/api/fw/backups/${encodeURIComponent(b.name)}">${esc(b.name)}</a> <span class="muted">${(b.size / 1024).toFixed(0)} KB</span></div>`).join('')
      : '<span class="muted">还没有备份</span>';
  }
  async function backup() {
    if (!sel()) { $('#pbMsg').textContent = '没有连着飞机'; return; }
    $('#pbBackup').disabled = true; $('#pbMsg').textContent = '从飞控读取全部参数…';
    try {
      const r = await api('POST', '/api/fw/backup?sys=' + sel());
      $('#pbMsg').textContent = `已存 ${r.count} 项：${r.file}`;
    } catch (e) { $('#pbMsg').textContent = '失败：' + e.message; }
    $('#pbBackup').disabled = false;
    loadBackups();
  }

  // ---------- 同步 ----------
  const CAT = { motor: '电机', cal: '本机校准', id: '身份', missing: '飞控没有' };
  function renderDiff(results) {
    const tb = $('#rdTable tbody');
    if (!diff) { tb.innerHTML = ''; return; }
    const showEx = $('#rdShowEx').checked;
    const res = {};
    (results || []).forEach((r) => res[r.name] = r);
    const rows = diff.diff.filter((d) => showEx || !d.cat);
    tb.innerHTML = rows.map((d) => {
      const r = res[d.name];
      const cls = d.cat ? 'ex' : (r ? (r.ok ? 'ok' : 'fail') : '');
      const note = r ? (r.ok ? '已写入，读回一致' : esc(r.msg || '失败')) : (d.cat ? `不同步（${CAT[d.cat]}）：${esc(d.why)}` : '');
      return `<tr class="${cls}"><td>${d.cat ? '' : `<input type="checkbox" class="rdc" data-n="${esc(d.name)}" ${d._off ? '' : 'checked'}>`}</td>
        <td>${esc(d.name)}</td><td>${d.hasCur ? num(d.cur) : '--'}</td><td>${num(d.ref)}</td><td class="muted">${note}</td></tr>`;
    }).join('') || '<tr><td colspan="5" class="muted">没有不同的参数</td></tr>';
    tb.querySelectorAll('.rdc').forEach((c) => c.onchange = () => { diff.diff.find((d) => d.name === c.dataset.n)._off = !c.checked; count(); });
    count();
  }
  function count() {
    if (!diff) return;
    const n = diff.diff.filter((d) => !d.cat && !d._off).length;
    const ex = diff.diff.filter((d) => d.cat).length;
    $('#rdMsg').textContent = `参考 ${diff.refCount} 项：${diff.same} 项相同，${diff.diff.length - ex} 项可同步（选中 ${n}），${ex} 项不同步`;
    $('#rdSync').disabled = n === 0;
  }
  async function loadDiff() {
    if (!sel()) { $('#rdMsg').textContent = '没有连着飞机'; return; }
    $('#rdMsg').textContent = '比对中…';
    try { diff = await api('GET', '/api/fw/refdiff?sys=' + sel()); renderDiff(); }
    catch (e) { diff = null; renderDiff(); $('#rdMsg').textContent = e.message; }
  }
  async function doSync() {
    const names = diff ? diff.diff.filter((d) => !d.cat && !d._off).map((d) => d.name) : [];
    if (!names.length) return;
    if (!confirm(`把 ${names.length} 个参数改成参考值？\n\n飞机必须未解锁。写之前会整份存档，写完要重启飞控。`)) return;
    try { await api('POST', '/api/fw/sync?sys=' + sel(), { names }); } catch (e) { $('#rdMsg').textContent = e.message; return; }
    $('#rdSync').disabled = true;
    clearInterval(syncTimer);
    syncTimer = setInterval(async () => {
      const j = await api('GET', '/api/fw/sync').catch(() => null);
      if (!j) return;
      $('#rdMsg').textContent = j.err ? j.err : `写入 ${j.done}/${j.total}…`;
      renderDiff(j.results);
      if (!j.running) {
        clearInterval(syncTimer);
        const ok = (j.results || []).filter((r) => r.ok).length;
        $('#rdMsg').textContent = (j.err ? j.err + '；' : '') + `完成：${ok}/${j.total} 项读回一致。改前存档 ${String(j.backup || '').split(/[\\/]/).pop()}。请等几秒再重启飞控。`;
        loadBackups();
      }
    }, 600);
  }
  async function reboot() {
    if (!sel()) return;
    if (!confirm('重启飞控？（必须未解锁）')) return;
    try { await api('POST', `/api/v/${sel()}/reboot`); $('#rdMsg').textContent = '已发送重启，十几秒后重新连上，再点“比对”核对。'; }
    catch (e) { $('#rdMsg').textContent = e.message; }
  }

  function init() {
    $('#fwCurBtn').onclick = readCur;
    $('#fwFlashBuiltin').onclick = () => flash('builtin');
    $('#fwFlashUp').onclick = () => flash('upload');
    $('#fwFile').onchange = async () => {
      const f = $('#fwFile').files[0];
      if (!f) return;
      try { await api('POST', '/api/fw/upload?name=' + encodeURIComponent(f.name), await f.arrayBuffer(), true); }
      catch (e) { $('#fwUpInfo').textContent = '读取失败：' + e.message; return; }
      loadImages();
    };
    $('#pbBackup').onclick = backup;
    $('#rdLoad').onclick = loadDiff;
    $('#rdAll').onclick = () => { if (diff) { diff.diff.forEach((d) => d._off = false); renderDiff(); } };
    $('#rdNone').onclick = () => { if (diff) { diff.diff.forEach((d) => d._off = true); renderDiff(); } };
    $('#rdShowEx').onchange = () => renderDiff();
    $('#rdSync').onclick = doSync;
    $('#rdReboot').onclick = reboot;
  }
  let inited = false, lastSel = 0;
  // 页面开着时每 3 秒看一下：刚连上飞机、换了飞机，就把当前固件和备份列表读出来
  setInterval(() => {
    if (!inited || !window.App || App.tab() !== 'fw') return;
    const s = sel();
    if (s && s !== lastSel) { lastSel = s; cur = null; readCur(); loadBackups(); }
  }, 3000);
  return {
    onShow() {
      if (!inited) { init(); inited = true; }
      loadImages(); loadBackups();
      if (sel()) { lastSel = sel(); if (!cur || cur.err) readCur(); }
      api('GET', '/api/fw/flash').then((j) => { if (j.running) pollFlash(); }).catch(() => {});
    },
  };
})();
