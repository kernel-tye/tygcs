(function () {
  const $ = (s) => document.querySelector(s);
  const $$ = (s) => document.querySelectorAll(s);
  let snap = { links: [], vehicles: [] };
  let sel = null;            // 选中的 sysid
  let params = [];           // 当前飞机的参数缓存
  let paramMap = {};
  let ports = [];
  let curTab = 'fly';

  async function api(method, url, body) {
    const r = await fetch(url, { method, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body ? JSON.stringify(body) : undefined });
    const j = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(j.error || r.statusText);
    return j;
  }
  const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
  const nf = (x, d) => (x == null || !isFinite(x)) ? '--' : (+x).toFixed(d);
  const fmtNum = (v) => Number.isInteger(v) ? String(v) : (Math.abs(v) < 0.001 && v !== 0 ? v.toExponential(3) : String(+v.toPrecision(6)));

  // ---------- 标签页 ----------
  $$('#tabs button').forEach((b) => b.onclick = () => {
    $$('#tabs button').forEach((x) => x.classList.toggle('on', x === b));
    curTab = b.dataset.tab;
    $$('.tab').forEach((t) => t.classList.toggle('on', t.id === 'tab-' + curTab));
    if (curTab === 'tune' || curTab === 'params') loadParams();
    if (curTab === 'ctl') Ctl.onShow();
    if (curTab === 'fw') Fw.onShow();
  });

  // ---------- 连接 ----------
  async function refreshPorts() {
    ports = await api('GET', '/api/ports').catch(() => []);
    const cur = $('#port').value;
    $('#port').innerHTML = ports.length ? ports.map((p) =>
      `<option value="${esc(p.name)}">${esc(p.name)}${p.hint ? ' · ' + esc(p.hint) : p.product ? ' · ' + esc(p.product) : ''}</option>`).join('')
      : '<option value="">（没有串口）</option>';
    if (cur && ports.some((p) => p.name === cur)) $('#port').value = cur;
    applyPortHint();
  }
  function applyPortHint() {
    const p = ports.find((x) => x.name === $('#port').value);
    if (!p) return;
    $('#baud').value = String(p.baud);
    $('#v1').checked = !!p.v1;
  }
  $('#port').onchange = applyPortHint;
  $('#portRefresh').onclick = refreshPorts;
  $('#connSerial').onclick = async () => {
    try {
      await api('POST', '/api/links', { kind: 'serial', device: $('#port').value, baud: +$('#baud').value, v1: $('#v1').checked });
    } catch (e) { note('连接失败：' + e.message, true); }
  };
  $('#connUdp').onclick = async () => {
    try { await api('POST', '/api/links', { kind: 'udp', addr: $('#udpAddr').value, v1: $('#v1').checked }); }
    catch (e) { note('UDP 失败：' + e.message, true); }
  };

  function renderLinks() {
    $('#links').innerHTML = snap.links.map((l) =>
      `<span class="lk">${esc(l.desc)} <b>${esc(l.status)}</b> ${l.rx} <button data-id="${l.id}" class="lkx" title="断开">✕</button></span>`).join('');
    $$('.lkx').forEach((b) => b.onclick = () => api('DELETE', '/api/links/' + b.dataset.id));
  }
  function renderVehSel() {
    const ids = snap.vehicles.map((v) => v.sys);
    if (sel === null && ids.length) { sel = ids[0]; loadParams(); }
    const html = ids.length ? ids.map((i) => `<option value="${i}">sysid ${i}</option>`).join('') : '<option>无</option>';
    if ($('#vehSel').dataset.h !== html) { $('#vehSel').innerHTML = html; $('#vehSel').dataset.h = html; }
    if (sel !== null) $('#vehSel').value = String(sel);
  }
  $('#vehSel').onchange = () => { sel = +$('#vehSel').value; params = []; paramMap = {}; loadParams(); };
  const cur = () => snap.vehicles.find((v) => v.sys === sel);

  // ---------- 实时数据 ----------
  function connectStream() {
    const es = new EventSource('/api/stream');
    es.onmessage = (e) => { snap = JSON.parse(e.data); };
    es.onerror = () => { es.close(); setTimeout(connectStream, 1000); };
  }

  const pfd = PFD.setup($('#pfd'));
  const trk = Track.setup($('#trackCv'));
  const cmp = Gauges.setup($('#cmpCv')), bat = Gauges.setup($('#batCv')), mot = Gauges.setup($('#motCv'));
  const mini = PFD.setup($('#miniPfd'));
  $('#miniToggle').onclick = () => { const m = $('#mini'); m.classList.toggle('fold'); $('#miniToggle').textContent = m.classList.contains('fold') ? '＋' : '—'; };
  // 每块单独 try：一块出错不能把整个绘图循环停掉（以前切页回来姿态仪就没了）
  window.__drawErr = [];
  function safeDraw(name, fn) {
    try { fn(); } catch (e) { if (window.__drawErr.length < 20) window.__drawErr.push(name + ': ' + (e && e.stack || e)); }
  }
  function frame() {
    requestAnimationFrame(frame);
    const v = cur();
    safeDraw('track.push', () => Track.push(v));
    if (curTab === 'fly') {
      safeDraw('pfd', () => PFD.draw(pfd.ctx, v));
      safeDraw('track', () => Track.draw(trk, v));
      safeDraw('compass', () => Gauges.compass(cmp, v));
      safeDraw('battery', () => Gauges.battery(bat, v));
      safeDraw('motors', () => Gauges.motors(mot, v));
    } else {
      if (curTab === 'ctl') safeDraw('ctl', () => Ctl.draw(v));
      if (curTab !== 'ctl' && !$('#mini').classList.contains('fold')) safeDraw('mini', () => PFD.draw(mini.ctx, v));
    }
  }

  let lastSlow = 0;
  function slow() {
    renderLinks(); renderVehSel();
    const v = cur();
    try { Sound.watch(v); } catch (e) { /* 声音出错不影响界面 */ }
    if (curTab !== 'fly') renderAnnun(v);
    $('#mini').classList.toggle('show', curTab !== 'fly' && curTab !== 'ctl'); // 单机控制页右侧栏自己有姿态仪
    $('#mini').classList.toggle('armed', !!(v && v.armed));
    if (curTab === 'ctl') { try { Ctl.slow(v, snap); } catch (e) { if (window.__drawErr.length < 20) window.__drawErr.push('ctl.slow: ' + (e && e.stack || e)); } }
    if (curTab === 'fly') {
      renderSide(v);
      const ti = Track.info(v);
      $('#trackInfo').textContent = v ? `${ti.pts} 点　红绿相差 ${nf(ti.gap, 2)} m　光流速度 ${v.flowValid ? nf(Math.hypot(v.flowVN, v.flowVE), 2) + ' m/s' : '无效（贴地或质量 0）'}` : '';
    }
    if (curTab === 'msgs') renderMsgs(v);
    if (curTab === 'fleet') renderFleet();
    if (curTab === 'tune' && v && v.paramGot !== lastParamGot && !v.paramFetching) loadParams();
  }
  let lastParamGot = -1;

  function age(a) { return a < 0 ? '<span class="bad">无</span>' : a < 1.5 ? '<span class="ok">' + a.toFixed(1) + ' s</span>' : '<span class="warn">' + a.toFixed(1) + ' s</span>'; }
  function renderSide(v) {
    if (!v) { renderAnnun(null); $('#flySide').innerHTML = '<div class="card s3 muted">选择串口后点「连接串口」。<br>数传（CP210x）会自动填 921600 和 MAVLink1，飞控 USB 用 115200。</div>'; return; }
    const cell = v.cells > 0 && v.batV ? v.batV / v.cells : 0;
    renderAnnun(v);
    $('#flySide').innerHTML = `
      <div class="card s3"><h3>链路</h3><div class="kv">
        <span>sysid</span><span>${v.sys}　${esc(v.link)}</span>
        <span>心跳</span><span>${age(v.hbAge)}</span>
        <span>消息</span><span>${v.rate} 条/s</span>
        <span>CPU 负载</span><span>${nf(v.load, 0)} %</span>
        <span>MAV_TYPE</span><span>${v.mavType}${v.mavType === 0 ? ' <span class="warn">(通用，QGC 不显示 PID 页)</span>' : ''}</span>
      </div></div>
      <div class="card s2"><h3>光流 / 测距</h3><div class="kv">
        <span>测距</span><span>${v.distAge >= 0 ? nf(v.dist, 2) + ' m' : '--'}　${age(v.distAge)}</span>
        <span>光流质量</span><span>${v.flowAge >= 0 ? v.flowQ + ' / 255' : '--'}　${age(v.flowAge)}</span>
      </div></div>
      <div class="card s3"><h3>本地位置（NED，EKF 估计）</h3><div class="kv">
        <span>x / y</span><span>${nf(v.x, 2)} / ${nf(v.y, 2)} m</span>
        <span>高度</span><span>${nf(-v.z, 2)} m</span>
        <span>速度</span><span>${nf(v.vx, 2)} / ${nf(v.vy, 2)} / ${nf(v.vz, 2)} m/s</span>
        <span>数据</span><span>${age(v.posAge)}</span>
      </div></div>
      <div class="card"><h3>最近消息</h3><div style="font-size:12px">${(v.texts || []).slice(-6).reverse().map((t) =>
        `<div class="${t.sev <= 3 ? 'bad' : t.sev === 4 ? 'warn' : ''}">${t.t} ${esc(t.text)}</div>`).join('')}</div></div>`;
  }

  // 警告灯板。good：亮=绿；bad：亮=黄/红；其余亮=绿但不亮也不算问题。
  const LAMPS = [
    ['姿态', 'good'], ['水平速度', 'good'], ['垂直速度', 'good'], ['水平相对位置', 'good'], ['垂直相对位置', 'good'],
    ['垂直绝对位置', 'good'], ['水平绝对位置', 'opt'], ['预测相对位置', 'opt'],
    ['定点模式(无位置)', 'a'], ['GPS 跳变', 'a'], ['加计异常', 'r'],
  ];
  function ratioLamp(name, x) {
    if (x == null || !isFinite(x)) return `<div class="lamp">${name} --</div>`;
    return `<div class="lamp ${x > 1 ? 'r' : x > 0.5 ? 'a' : 'g'}">${name} ${x.toFixed(2)}</div>`;
  }
  // GPS 定位 + 飞控时间。时间来自 SYSTEM_TIME（飞控系统时钟，通常由 GPS 授时，也可能来自 RTC）。
  const FIX = ['无定位', '无定位', '2D', '3D', 'DGPS', 'RTK 浮点', 'RTK 固定', '静态', 'PPP'];
  function gpsLamps(v) {
    let h = '';
    if (!v || v.gpsAge < 0 || v.gpsAge > 5) h += '<div class="lamp">无 GPS 数据</div>';
    else {
      const f = v.gpsFix, sats = v.gpsSats >= 0 ? v.gpsSats + ' 星' : '';
      const c = f >= 3 ? 'g' : f === 2 ? 'a' : '';
      h += `<div class="lamp ${c}">${FIX[f] || '定位 ' + f} ${sats}</div>`;
    }
    const ok = v && v.unixAge >= 0 && v.unixAge < 5 && v.unixMs > Date.UTC(2020, 0, 1);
    if (ok) {
      const t = new Date(v.unixMs + v.unixAge * 1000);
      const p = (n) => String(n).padStart(2, '0');
      const skew = Math.round((Date.now() - t.getTime()) / 1000);
      h += `<div class="lamp g" style="width:150px" title="飞控系统时间，本机显示时区；与电脑相差 ${skew} s">飞控时间 ${p(t.getHours())}:${p(t.getMinutes())}:${p(t.getSeconds())}</div>`;
    } else h += '<div class="lamp" style="width:150px">无时间</div>';
    return h;
  }
  // T5820 日志同步：连上绿灯；有文件在传黄灯；连不上暗灯。鼠标悬停看详情。
  function syncLamp() {
    const y = snap.sync;
    if (!y) return '';
    const tip = (t) => esc(t + (y.lastErr ? '\n最近一次失败：' + y.lastErr : ''));
    if (!y.enabled) return `<div class="lamp" style="width:110px" title="启动参数 -upload=false，或编译时没有配置日志服务器（见 build.sh）">日志上传未开</div>`;
    if (y.server && (y.uploading || y.pending > 0))
      return `<div class="lamp a" style="width:110px" title="${tip('正在上传到 ' + y.server + (y.uploading ? '\n' + y.uploading : ''))}">T5820 上传中 ${y.pending}</div>`;
    if (y.server)
      return `<div class="lamp g" style="width:110px" title="${tip('已连接 ' + y.server + '\n本次运行已上传 ' + y.done + ' 个文件，日志都已同步')}">T5820 已连接</div>`;
    return `<div class="lamp" style="width:110px" title="${tip(y.lastTry < 0 ? '还没开始尝试' : '连不上 T5820，' + Math.round(y.lastTry) + ' 秒前试过；日志先存在本机，连上后自动补传')}">T5820 未连接</div>`;
  }
  // 自动更新：新版已下载时亮黄灯，点一下重启（后端会拒绝解锁中、单机控制中、刷固件中的重启）。
  function updLamp() {
    const u = snap.update;
    if (!u || !u.enabled) return '';
    if (u.ready) return `<div class="lamp a" style="width:150px;cursor:pointer" data-act="update" title="新版（${esc(u.newTime)}）已下载，点这里重启换成新版；连着的飞控会自动重连">新版已下载 点此重启</div>`;
    return `<div class="lamp" style="width:150px" title="${esc('当前版本 ' + u.build + (u.checked ? '，' + u.checked + ' 检查过' : '') + (u.err ? '\n' + u.err : '，已是最新'))}">版本 ${esc(u.build)}</div>`;
  }
  $('#annun').addEventListener('click', async (e) => {
    if (!e.target.closest('[data-act="update"]')) return;
    if (!confirm('重启换成新版？连着的飞控会自动重连，正在录的遥测日志会先收尾。')) return;
    try { await api('POST', '/api/update/restart'); } catch (err) { alert(err.message); return; }
    document.body.insertAdjacentHTML('beforeend', '<div style="position:fixed;inset:0;background:rgba(0,0,0,.7);display:flex;align-items:center;justify-content:center;font-size:20px;z-index:99">正在重启到新版…</div>');
    const t0 = Date.now();
    await new Promise((r) => setTimeout(r, 1500));
    for (;;) {
      try { const r = await fetch('/api/state', { cache: 'no-store' }); if (r.ok) { location.reload(); return; } } catch (_) {}
      if (Date.now() - t0 > 30000) { alert('30 秒没等到新版启动，请手动重新打开地面站'); return; }
      await new Promise((r) => setTimeout(r, 500));
    }
  });
  // 电池灯：颜色阈值和声音提醒共用（顶栏「低压 / 严重」，存在 localStorage）。
  function batLamp(v) {
    const st = 'style="width:190px"';
    if (!v || !(v.batV > 0.5)) return `<div class="lamp" ${st}>电池 --</div>`;
    if (v.batV <= 5) return `<div class="lamp" ${st} title="电压低于 5 V，按 USB 供电处理">电池 USB 供电</div>`;
    const n = v.cells > 0 ? v.cells : 0, cell = n ? v.batV / n : 0;
    const warn = parseFloat(localStorage.getItem('snd_warn') || '3.3'), crit = parseFloat(localStorage.getItem('snd_crit') || '3.1');
    const c = !n ? '' : cell < crit ? 'r' : cell < warn ? 'a' : 'g';
    const mah = v.batMah >= 0 ? `　已用 ${v.batMah.toFixed(0)}${v.batCap > 0 ? ' / ' + v.batCap.toFixed(0) : ''} mAh` : '';
    return `<div class="lamp ${c}" ${st} title="单节低于 ${warn} V 黄、低于 ${crit} V 红（瞬时值，声音提醒用 3 s 平均）${mah}">`
      + `电池 ${v.batV.toFixed(2)} V${n ? '　' + cell.toFixed(2) + '/节' : ''}　${(v.batA || 0).toFixed(1)} A</div>`;
  }
  function renderAnnun(v) {
    let h = '<div class="lamp lbl">电池</div>' + batLamp(v) + '<div class="lamp lbl">EKF</div>';
    if (!v || v.estAge < 0) {
      h += LAMPS.map(([n]) => `<div class="lamp">${n}</div>`).join('');
    } else {
      const stale = v.estAge > 3;
      h += LAMPS.map(([n, k]) => {
        const on = !stale && v.estFlags && v.estFlags.includes(n);
        const c = !on ? '' : k === 'good' || k === 'opt' ? 'g' : k;
        return `<div class="lamp ${c}">${n === '定点模式(无位置)' ? '定点无位置' : n}</div>`;
      }).join('');
      h += ratioLamp('速度', v.estVel) + ratioLamp('位置', v.estPos) + ratioLamp('测距', v.estHagl) + ratioLamp('磁', v.estMag);
      if (stale) h += `<div class="lamp r">中断 ${v.estAge.toFixed(0)} s</div>`;
    }
    h += '<div class="lamp lbl">GPS</div>' + gpsLamps(v);
    h += syncLamp();
    h += updLamp();
    if ($('#annun').dataset.h !== h) { $('#annun').innerHTML = h; $('#annun').dataset.h = h; }
  }

  function renderMsgs(v) {
    if (!v) return;
    $('#msgList').innerHTML = (v.texts || []).slice().reverse().map((t) =>
      `<span class="${t.sev <= 3 ? 'bad' : t.sev === 4 ? 'warn' : ''}">${t.t} [${t.sev}] ${esc(t.text)}</span>`).join('\n');
  }

  function renderFleet() {
    $('#fleetTable tbody').innerHTML = snap.vehicles.map((v) => `<tr><td>${v.sys}</td><td>${esc(v.link)}</td><td>${esc(v.mode)}</td>
      <td>${v.armed ? '<span class="warn">是</span>' : '否'}</td><td>${nf(v.x, 2)}</td><td>${nf(v.y, 2)}</td><td>${nf(-v.z, 2)}</td>
      <td>${nf(v.batV, 2)}</td><td>${age(v.hbAge)}</td></tr>`).join('');
  }

  let noteTimer;
  function note(s, bad) {
    const el = $('#tuneLog');
    el.textContent = new Date().toLocaleTimeString() + ' ' + s + '\n' + el.textContent;
    if (bad) { clearTimeout(noteTimer); document.title = '⚠ ' + s; noteTimer = setTimeout(() => document.title = '甜源创新无人系统地面站', 4000); }
  }

  // ---------- 参数 ----------
  async function loadParams() {
    if (sel === null) return;
    try {
      params = await api('GET', `/api/v/${sel}/params`);
      paramMap = Object.fromEntries(params.map((p) => [p.name, p]));
      const v = cur(); lastParamGot = v ? v.paramGot : -1;
      renderTune(); renderParams();
    } catch (e) { /* 飞机还没出现 */ }
  }

  async function setParam(name, value, btn) {
    if (sel === null) return;
    if (!isFinite(value)) { note(name + '：输入不是数字', true); return; }
    if (btn) { btn.disabled = true; btn.textContent = '…'; }
    try {
      const r = await api('POST', `/api/v/${sel}/param`, { name, value });
      note(`${name}: ${fmtNum(r.old)} → ${fmtNum(r.want)}，读回 ${fmtNum(r.readback)} ${r.ok ? '✔' : '✘'} ${r.msg}\n  备份：${r.backup}`, !r.ok);
      await loadParams();
    } catch (e) { note(name + ' 写入失败：' + e.message, true); }
    if (btn) { btn.disabled = false; btn.textContent = '写入'; }
  }

  const GROUPS = [
    { t: '滚转角速度环', p: [['MC_ROLLRATE_P', 'P'], ['MC_ROLLRATE_I', 'I'], ['MC_ROLLRATE_D', 'D'], ['MC_ROLLRATE_FF', '前馈'], ['MC_ROLLRATE_K', '总增益 K'], ['MC_RR_INT_LIM', '积分限幅']] },
    { t: '俯仰角速度环', p: [['MC_PITCHRATE_P', 'P'], ['MC_PITCHRATE_I', 'I'], ['MC_PITCHRATE_D', 'D'], ['MC_PITCHRATE_FF', '前馈'], ['MC_PITCHRATE_K', '总增益 K'], ['MC_PR_INT_LIM', '积分限幅']] },
    { t: '偏航角速度环', p: [['MC_YAWRATE_P', 'P'], ['MC_YAWRATE_I', 'I'], ['MC_YAWRATE_D', 'D'], ['MC_YAWRATE_FF', '前馈'], ['MC_YAWRATE_K', '总增益 K'], ['MC_YR_INT_LIM', '积分限幅']] },
    { t: '角度环', p: [['MC_ROLL_P', '滚转 P'], ['MC_PITCH_P', '俯仰 P'], ['MC_YAW_P', '偏航 P'], ['MC_YAW_WEIGHT', '偏航权重'], ['MC_ROLLRATE_MAX', '最大滚转速率 °/s'], ['MC_PITCHRATE_MAX', '最大俯仰速率 °/s'], ['MC_YAWRATE_MAX', '最大偏航速率 °/s']] },
    { t: '水平位置 / 速度环（定点）', p: [['MPC_XY_P', '位置 P'], ['MPC_XY_VEL_P_ACC', '速度 P'], ['MPC_XY_VEL_I_ACC', '速度 I'], ['MPC_XY_VEL_D_ACC', '速度 D'], ['MPC_POS_MODE', '摇杆模式'], ['MPC_XY_VEL_MAX', '最大水平速度']] },
    { t: '垂直位置 / 速度环（定高）', p: [['MPC_Z_P', '高度 P'], ['MPC_Z_VEL_P_ACC', '速度 P'], ['MPC_Z_VEL_I_ACC', '速度 I'], ['MPC_Z_VEL_D_ACC', '速度 D'], ['MPC_THR_HOVER', '悬停油门'], ['MPC_USE_HTE', '自动估悬停油门']] },
    { t: '手感（推杆多快）', p: [['MPC_VEL_MANUAL', '满杆水平速度 m/s'], ['MPC_ACC_HOR', '水平加速度'], ['MPC_ACC_HOR_MAX', '最大水平加速度'], ['MPC_JERK_MAX', '最大加加速度'], ['MPC_MAN_TILT_MAX', '手动最大倾角 °'], ['MPC_Z_VEL_MAX_UP', '最大上升速度'], ['MPC_Z_VEL_MAX_DN', '最大下降速度']] },
    { t: '滤波', p: [['IMU_GYRO_CUTOFF', '陀螺低通 Hz'], ['IMU_DGYRO_CUTOFF', 'D 项低通 Hz'], ['IMU_GYRO_DNF_EN', '动态陷波'], ['IMU_GYRO_RATEMAX', '陀螺频率上限']] },
    { t: '电池与低电保护', p: [['BAT1_N_CELLS', '节数'], ['BAT1_V_EMPTY', '单节空电压'], ['BAT1_V_CHARGED', '单节满电压'], ['BAT1_R_INTERNAL', '内阻 Ω（-1 自动）'], ['BAT_LOW_THR', '低电阈值'], ['BAT_CRIT_THR', '严重低电阈值'], ['COM_LOW_BAT_ACT', '低电动作'], ['COM_ARM_BAT_MIN', '最低解锁电压']] },
    { t: '其他常看', p: [['MAV_TYPE', '飞行器类型(2=四旋翼)'], ['MAV_SYS_ID', '系统号（多机必须不同）'], ['EKF2_MAG_TYPE', '罗盘融合方式'], ['EKF2_OF_CTRL', '光流融合'], ['SYS_HAS_MAG', '要求罗盘'], ['SYS_HAS_GPS', '要求 GPS'], ['MAV_0_RATE', 'TELEM1 数据量上限 B/s']] },
    { t: '图传 OSD（DJI O4）', p: [['OSD_ARM_MODE', '告诉图传的解锁状态：0 真实 / 1 总是未解锁 / 2 总是已解锁（台架测试，拆桨）'], ['OSD_STATUS_FMT', 'MSP_STATUS 格式：0 PX4 短 / 1 Betaflight'], ['OSD_SYMBOLS', '显示项位掩码']] },
  ];

  function rowHTML(name, desc) {
    const p = paramMap[name];
    if (!p) return `<tr><td class="n muted">${name}</td><td class="d">${desc}</td><td class="v muted" colspan="3">无此参数</td></tr>`;
    return `<tr data-n="${name}"><td class="n">${name}</td><td class="d">${desc}</td><td class="v">${fmtNum(p.value)}</td>
      <td><button class="st" data-k="0.9">−10%</button><input value="${fmtNum(p.value)}"><button class="st" data-k="1.1">+10%</button></td>
      <td><button class="wr">写入</button></td></tr>`;
  }
  function bindRows(root) {
    root.querySelectorAll('tr[data-n]').forEach((tr) => {
      const name = tr.dataset.n, inp = tr.querySelector('input');
      const mark = () => tr.classList.toggle('changed', +inp.value !== paramMap[name].value);
      inp.oninput = mark;
      inp.onkeydown = (e) => { if (e.key === 'Enter') setParam(name, +inp.value, tr.querySelector('.wr')); };
      tr.querySelectorAll('.st').forEach((b) => b.onclick = () => { inp.value = fmtNum(+((+inp.value) * +b.dataset.k).toPrecision(4)); mark(); });
      tr.querySelector('.wr').onclick = (e) => setParam(name, +inp.value, e.target);
    });
  }
  function renderTune() {
    const v = cur();
    const head = v && v.paramFetching ? `<div class="card warn">正在读取参数 ${v.paramGot}/${v.paramCount}…</div>` : '';
    $('#tuneGroups').innerHTML = head + GROUPS.map((g) => `<div class="card grp"><h3>${g.t}</h3><table>${g.p.map(([n, d]) => rowHTML(n, d)).join('')}</table></div>`).join('');
    bindRows($('#tuneGroups'));
  }
  $('#tuneReload').onclick = () => sel !== null && api('POST', `/api/v/${sel}/params/refresh`).then(() => note('开始重新读取参数'));
  $('#pRefresh').onclick = $('#tuneReload').onclick;
  $('#snapshot').onclick = async () => {
    try { const r = await api('POST', `/api/v/${sel}/params/snapshot`); note('已存档：' + r.file); } catch (e) { note('存档失败：' + e.message, true); }
  };

  function renderParams() {
    const f = $('#pFilter').value.trim().toUpperCase();
    const list = params.filter((p) => !f || p.name.includes(f));
    $('#pCount').textContent = `${list.length} / ${params.length} 个`;
    const shown = list.slice(0, 400);
    $('#pTable tbody').innerHTML = shown.map((p) => `<tr data-n="${p.name}"><td>${p.name}</td><td>${fmtNum(p.value)}</td>
      <td><input value="${fmtNum(p.value)}"></td><td><button class="wr">写入</button></td></tr>`).join('') +
      (list.length > shown.length ? `<tr><td colspan="4" class="muted">还有 ${list.length - shown.length} 个，请输入更具体的搜索词</td></tr>` : '');
    $('#pTable tbody').querySelectorAll('tr[data-n]').forEach((tr) => {
      const name = tr.dataset.n, inp = tr.querySelector('input');
      inp.oninput = () => tr.classList.toggle('changed', +inp.value !== paramMap[name].value);
      inp.onkeydown = (e) => { if (e.key === 'Enter') setParam(name, +inp.value, tr.querySelector('.wr')); };
      tr.querySelector('.wr').onclick = (e) => setParam(name, +inp.value, e.target);
    });
  }
  $('#pFilter').oninput = renderParams;

  // ---------- MAVLink 原始数据 ----------
  let rawSel = null;
  async function pollRaw() {
    if (curTab === 'raw') {
      try {
        const rows = await api('GET', '/api/inspector' + (rawSel ? '?detail=' + encodeURIComponent(rawSel) : ''));
        const f = $('#rawFilter').value.trim().toUpperCase();
        $('#rawTable tbody').innerHTML = rows.filter((r) => !f || r.name.includes(f)).map((r) =>
          `<tr data-k="${r.key}" class="${r.key === rawSel ? 'sel' : ''}"><td>${r.sys}</td><td>${r.comp}</td><td>${r.name} <span class="muted">#${r.id}</span></td>
           <td>${r.rate.toFixed(1)}</td><td>${r.count}</td></tr>`).join('');
        $$('#rawTable tbody tr').forEach((tr) => tr.onclick = () => { rawSel = tr.dataset.k; });
        const d = rows.find((r) => r.key === rawSel);
        if (d && d.fields) {
          $('#rawDetail').textContent = `${d.name} (#${d.id})  sys ${d.sys}  comp ${d.comp}  ${d.rate.toFixed(1)} Hz  共 ${d.count} 条\n\n` +
            Object.entries(d.fields).map(([k, v]) => `${k.padEnd(28)} ${Array.isArray(v) ? '[' + v.join(', ') + ']' : JSON.stringify(v)}`).join('\n');
        }
      } catch (e) { /* ignore */ }
    }
    setTimeout(pollRaw, 300);
  }

  // ---------- 控制台 ----------
  let shellPrimed = false;
  async function runShell(cmd) {
    if (sel === null) return;
    const out = $('#shOut');
    out.textContent += `\n$ ${cmd}\n`;
    try {
      if (!shellPrimed) { await api('POST', `/api/v/${sel}/shell`, { cmd: '', wait: 0.6 }); shellPrimed = true; } // 第一条常被吞，先发空行
      const r = await api('POST', `/api/v/${sel}/shell`, { cmd, wait: cmd.startsWith('dmesg') ? 4 : 2 });
      out.textContent += r.out.replace(/\x1b\[K/g, '').replace(/\r/g, '');
    } catch (e) { out.textContent += '错误：' + e.message + '\n'; }
    out.scrollTop = out.scrollHeight;
  }
  $('#shRun').onclick = () => { const c = $('#shCmd').value.trim(); if (c) runShell(c); };
  $('#shCmd').onkeydown = (e) => { if (e.key === 'Enter') $('#shRun').onclick(); };
  $$('.shq').forEach((b) => b.onclick = () => runShell(b.dataset.cmd));
  let rebootArm = 0;
  $('#reboot').onclick = async () => {
    const b = $('#reboot');
    if (Date.now() - rebootArm > 3000) { rebootArm = Date.now(); b.textContent = '再点一次确认重启'; setTimeout(() => b.textContent = '重启飞控', 3000); return; }
    b.textContent = '重启飞控';
    try { await api('POST', `/api/v/${sel}/reboot`); $('#shOut').textContent += '\n已发送重启命令\n'; shellPrimed = false; }
    catch (e) { $('#shOut').textContent += '\n重启失败：' + e.message + '\n'; }
  };

  $('#trackReset').onclick = () => sel !== null && api('POST', `/api/v/${sel}/track/reset`).catch(() => {});

  window.App = { snap: () => snap, sel: () => sel, cur, tab: () => curTab };

  // 地址带 #tune 之类时直接打开那一页
  { const b = document.querySelector(`#tabs button[data-tab="${location.hash.slice(1)}"]`); if (b) b.click(); }

  // ---------- 界面缩放 ----------
  // 用 CSS zoom 放大整个页面（Edge/Chrome 支持）。不靠浏览器自带缩放：触屏和 --app 窗口里不好调。
  const ZS = [0.5, 0.67, 0.75, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2];
  let zoom = parseFloat(localStorage.getItem('ui_zoom') || '1');
  function applyZoom(z) {
    zoom = Math.min(2, Math.max(0.5, z));
    document.documentElement.style.zoom = zoom;
    localStorage.setItem('ui_zoom', String(zoom));
    $('#zVal').textContent = Math.round(zoom * 100) + '%';
    window.dispatchEvent(new Event('resize'));
  }
  const zStep = (d) => { let i = ZS.findIndex((x) => x >= zoom - 1e-3); if (i < 0) i = ZS.length - 1; applyZoom(ZS[Math.min(ZS.length - 1, Math.max(0, i + d))]); };
  $('#zIn').onclick = () => zStep(1);
  $('#zOut').onclick = () => zStep(-1);
  $('#zVal').ondblclick = () => applyZoom(1);
  window.addEventListener('keydown', (e) => {
    if (!e.ctrlKey) return;
    if (e.key === '=' || e.key === '+') { e.preventDefault(); zStep(1); }
    else if (e.key === '-') { e.preventDefault(); zStep(-1); }
    else if (e.key === '0') { e.preventDefault(); applyZoom(1); }
  });
  window.addEventListener('wheel', (e) => { if (e.ctrlKey) { e.preventDefault(); zStep(e.deltaY < 0 ? 1 : -1); } }, { passive: false });
  applyZoom(zoom);

  Sound.bindUI();
  refreshPorts();
  connectStream();
  requestAnimationFrame(frame);
  setInterval(slow, 250);
  pollRaw();
})();
