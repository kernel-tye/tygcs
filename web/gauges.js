// 模拟表：电压表、电流表、航向罗盘。都画在固定大小的磁贴里。
(function () {
  const D2R = Math.PI / 180;
  const C = { bg: '#0a0c0f', face: '#14181d', rim: '#39414c', tick: '#c9d1da', muted: '#8b95a1',
    g: '#3ee05a', a: '#ffb020', r: '#ff5a4f', ekf: '#ffffff', mag: '#ffb020', imu: '#56b4e9' };
  const FONT = '"Arial Narrow","Roboto Condensed",Arial,sans-serif';

  function setup(canvas) {
    const ctx = canvas.getContext('2d');
    const box = { w: 100, h: 100 };
    function resize() {
      // 尺寸用 clientWidth（不受 CSS zoom 影响的布局尺寸），实际像素再乘缩放倍数，放大后不糊。
      const r = { width: canvas.parentElement.clientWidth, height: canvas.parentElement.clientHeight };
      const dpr = (window.devicePixelRatio || 1) * (parseFloat(document.documentElement.style.zoom) || 1);
      box.w = r.width; box.h = r.height;
      canvas.style.width = box.w + 'px'; canvas.style.height = box.h + 'px';
      canvas.width = Math.round(box.w * dpr); canvas.height = Math.round(box.h * dpr);
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    }
    new ResizeObserver(resize).observe(canvas.parentElement);
    window.addEventListener("resize", resize); // 界面缩放后要按新的像素比重画
    resize();
    return { ctx, box };
  }
  function txt(ctx, s, x, y, size, color, align = 'center', base = 'middle', weight = '') {
    ctx.font = `${weight} ${size}px ${FONT}`; ctx.fillStyle = color; ctx.textAlign = align; ctx.textBaseline = base; ctx.fillText(s, x, y);
  }

  // 圆表：270° 刻度，从左下（min）顺时针到右下（max）。zones: [[from, to, color], ...]
  function dial(ctx, cx, cy, R, o) {
    const a0 = 135 * D2R, sweep = 270 * D2R;
    const ang = (x) => a0 + sweep * Math.min(1, Math.max(0, (x - o.min) / (o.max - o.min)));
    ctx.fillStyle = C.face; ctx.beginPath(); ctx.arc(cx, cy, R, 0, 2 * Math.PI); ctx.fill();
    ctx.strokeStyle = C.rim; ctx.lineWidth = 1.5; ctx.stroke();
    ctx.lineWidth = 5;
    for (const [f, t, col] of o.zones) {
      ctx.strokeStyle = col; ctx.beginPath(); ctx.arc(cx, cy, R - 7, ang(f), ang(t)); ctx.stroke();
    }
    // 刻度
    const n = Math.round((o.max - o.min) / o.minor);
    for (let i = 0; i <= n; i++) {
      const x = o.min + i * o.minor, a = ang(x);
      const major = Math.abs(((x - o.min) / o.major) - Math.round((x - o.min) / o.major)) < 1e-6;
      const r1 = R - 11, r2 = major ? R - 20 : R - 15;
      ctx.strokeStyle = C.tick; ctx.lineWidth = major ? 1.6 : 1;
      ctx.beginPath(); ctx.moveTo(cx + r1 * Math.cos(a), cy + r1 * Math.sin(a)); ctx.lineTo(cx + r2 * Math.cos(a), cy + r2 * Math.sin(a)); ctx.stroke();
      if (major) txt(ctx, +x.toFixed(1) + '', cx + (R - 30) * Math.cos(a), cy + (R - 30) * Math.sin(a), 11, C.muted);
    }
    txt(ctx, o.label, cx, cy - R * 0.32, 12, C.muted);
    // 指针
    if (o.value != null && isFinite(o.value)) {
      const a = ang(o.value);
      ctx.strokeStyle = o.needle || '#fff'; ctx.lineWidth = 2.5; ctx.lineCap = 'round';
      ctx.beginPath(); ctx.moveTo(cx - 8 * Math.cos(a), cy - 8 * Math.sin(a)); ctx.lineTo(cx + (R - 14) * Math.cos(a), cy + (R - 14) * Math.sin(a)); ctx.stroke();
      ctx.lineCap = 'butt';
    }
    ctx.fillStyle = '#5a636e'; ctx.beginPath(); ctx.arc(cx, cy, 4, 0, 2 * Math.PI); ctx.fill();
    txt(ctx, o.text, cx, cy + R * 0.42, 17, o.textColor || '#fff', 'center', 'middle', 'bold');
    if (o.sub) txt(ctx, o.sub, cx, cy + R * 0.42 + 17, 11, C.muted);
  }

  function zoneColor(x, zones) { for (const [f, t, c] of zones) if (x >= f && x <= t) return c; return '#fff'; }

  // 电池：左电压右电流
  function battery(o, v) {
    if (o.box.w < 120 || o.box.h < 120) return; // 页面刚切回来时尺寸还是 0
    const { ctx, box } = o, W = box.w, H = box.h;
    ctx.fillStyle = C.bg; ctx.fillRect(0, 0, W, H);
    txt(ctx, '电池', 10, 12, 13, C.muted, 'left');
    const R = Math.min(W / 4 - 6, H / 2 - 12), cy = H / 2 + 8;
    const has = v && v.batV > 0.5;
    const n = v && v.cells > 0 ? v.cells : 3;
    // 刻度按每节 2.5–4.35 V。颜色分区只是参考：电池类型（LiPo / Li-ion）还没确认。
    const vmin = n * 2.5, vmax = n * 4.35;
    const vz = [[vmin, n * 3.0, C.r], [n * 3.0, n * 3.5, C.a], [n * 3.5, vmax, C.g]];
    const cell = has ? v.batV / n : NaN;
    dial(ctx, W / 4 + 2, cy, R, { min: vmin, max: vmax, major: n * 0.5 > 1.4 ? 1.5 : 1, minor: 0.5, zones: vz, label: `电压 V（${n}S）`,
      value: has ? v.batV : null, text: has ? v.batV.toFixed(2) + ' V' : '无电池',
      textColor: has ? zoneColor(v.batV, vz) : C.muted, sub: has ? cell.toFixed(2) + ' V/节' + (v.batPct >= 0 ? '　' + v.batPct + '%' : '') : 'USB 供电' });
    // 已用毫安时（飞控按电流积分；电流有 0.5 s 低通后积分也不受影响）
    if (v && v.batMah >= 0) {
      const cap = v.batCap > 0 ? v.batCap : 0;
      txt(ctx, `已用 ${v.batMah.toFixed(0)}${cap ? ' / ' + cap.toFixed(0) : ''} mAh${cap ? '（' + (100 * v.batMah / cap).toFixed(0) + '%）' : ''}`,
        W / 2, H - 10, 12, cap && v.batMah > 0.8 * cap ? C.a : C.muted);
    }
    const iz = [[0, 20, C.g], [20, 25, C.a], [25, 30, C.r]];
    dial(ctx, W * 3 / 4 - 2, cy, R, { min: 0, max: 30, major: 5, minor: 1, zones: iz, label: '电流 A（2 s 平滑）',
      value: v ? v.batA : null, text: v ? v.batA.toFixed(1) + ' A' : '--', textColor: v ? zoneColor(v.batA, iz) : C.muted,
      sub: v ? '瞬时 ' + v.batAraw.toFixed(1) + ' A' + (has ? '　' + (v.batV * v.batA).toFixed(0) + ' W' : '') : '' });
  }

  // 航向罗盘：表盘固定北朝上，三根箭头。
  function compass(o, v) {
    if (o.box.w < 120 || o.box.h < 120) return; // 页面刚切回来时尺寸还是 0
    const { ctx, box } = o, W = box.w, H = box.h;
    ctx.fillStyle = C.bg; ctx.fillRect(0, 0, W, H);
    txt(ctx, '航向', 10, 12, 13, C.muted, 'left');
    const R = Math.min(H / 2 - 10, (W - 96) / 2 - 4), cx = R + 12, cy = H / 2 + 6;
    ctx.fillStyle = C.face; ctx.beginPath(); ctx.arc(cx, cy, R, 0, 2 * Math.PI); ctx.fill();
    ctx.strokeStyle = C.rim; ctx.lineWidth = 1.5; ctx.stroke();
    for (let d = 0; d < 360; d += 10) {
      const a = (d - 90) * D2R, major = d % 30 === 0;
      const r1 = R - 2, r2 = R - (major ? 11 : 6);
      ctx.strokeStyle = C.tick; ctx.lineWidth = major ? 1.5 : 1;
      ctx.beginPath(); ctx.moveTo(cx + r1 * Math.cos(a), cy + r1 * Math.sin(a)); ctx.lineTo(cx + r2 * Math.cos(a), cy + r2 * Math.sin(a)); ctx.stroke();
      if (major) {
        const lab = { 0: 'N', 90: 'E', 180: 'S', 270: 'W' }[d] || String(d / 10);
        txt(ctx, lab, cx + (R - 21) * Math.cos(a), cy + (R - 21) * Math.sin(a), d % 90 === 0 ? 13 : 10, d === 0 ? C.r : C.muted, 'center', 'middle', d % 90 === 0 ? 'bold' : '');
      }
    }
    const arrow = (yaw, len, col, w) => {
      const a = yaw - Math.PI / 2, ex = cx + len * Math.cos(a), ey = cy + len * Math.sin(a);
      ctx.strokeStyle = col; ctx.fillStyle = col; ctx.lineWidth = w; ctx.lineCap = 'round';
      ctx.beginPath(); ctx.moveTo(cx, cy); ctx.lineTo(ex, ey); ctx.stroke();
      const h = 7 + w;
      ctx.beginPath(); ctx.moveTo(ex + 2 * Math.cos(a), ey + 2 * Math.sin(a));
      ctx.lineTo(ex - h * Math.cos(a - 0.4), ey - h * Math.sin(a - 0.4));
      ctx.lineTo(ex - h * Math.cos(a + 0.4), ey - h * Math.sin(a + 0.4)); ctx.closePath(); ctx.fill();
      ctx.lineCap = 'butt';
    };
    const deg = (r) => ((Math.round(r / D2R) % 360) + 360) % 360;
    const dif = (a, b) => { let d = Math.round((((a - b) / D2R + 540) % 360) - 180); if (d === 0) d = 0; return (d > 0 ? '+' : '') + d + '°'; };
    const tx = W - 90;
    const row = (y, col, name, val, extra) => {
      ctx.fillStyle = col; ctx.fillRect(tx, y - 5, 12, 3);
      txt(ctx, name, tx + 16, y - 4, 12, C.muted, 'left');
      txt(ctx, val, tx + 16, y + 12, 16, col, 'left', 'middle', 'bold');
      if (extra) [].concat(extra).forEach((e, i) => txt(ctx, e, tx + 16, y + 28 + i * 13, 11, C.muted, 'left'));
    };
    if (!v) { txt(ctx, '未连接', cx, cy, 12, C.muted); return; }
    const magOk = v.magAge >= 0 && v.magAge < 2;
    if (magOk) arrow(v.magHdg, R - 26, C.mag, 2.5);
    arrow(v.imuYaw, R - 34, C.imu, 2.5);
    arrow(v.yaw, R - 16, C.ekf, 3);
    ctx.fillStyle = '#5a636e'; ctx.beginPath(); ctx.arc(cx, cy, 4, 0, 2 * Math.PI); ctx.fill();
    row(42, C.ekf, 'EKF', deg(v.yaw) + '°');
    row(92, C.mag, '罗盘', magOk ? deg(v.magHdg) + '°' : '--', magOk ? ['差 ' + dif(v.magHdg, v.yaw), '场强 ' + v.magField.toFixed(2) + ' G'] : '无磁力计数据');
    row(160, C.imu, 'IMU 积分', deg(v.imuYaw) + '°', '差 ' + dif(v.imuYaw, v.yaw));
  }

  // 电机表（仿波音 EICAS N1）：一块磁贴里 4 个小圆表，按电机号 M1–M4 排列。
  // 表盘 = 输出比例 0–100 %（DShot 值 109–1999 映射，0 = 停），白色指针 + 灰色扇形，100 % 处红线。
  // 右上数字框 = 转速（ESC_STATUS，双向 DShot 回传）；电机最高转速不知道，所以不用转速做刻度。
  const DS_MIN = 109, DS_MAX = 1999;
  function n1(ctx, cx, cy, R, pct, rpmTxt, label, live, online) {
    const a0 = Math.PI, sweep = 210 * D2R, ang = (p) => a0 + sweep * Math.min(1.05, Math.max(0, p));
    if (pct > 0) { // 扇形
      ctx.fillStyle = 'rgba(160,166,175,0.35)';
      ctx.beginPath(); ctx.moveTo(cx, cy); ctx.arc(cx, cy, R, a0, ang(pct)); ctx.closePath(); ctx.fill();
    }
    ctx.strokeStyle = '#fff'; ctx.lineWidth = 1.6; ctx.beginPath(); ctx.arc(cx, cy, R, a0, ang(1)); ctx.stroke();
    for (let i = 0; i <= 10; i++) {
      const a = ang(i / 10), r2 = i % 2 === 0 ? R - 6 : R - 3.5;
      ctx.beginPath(); ctx.moveTo(cx + R * Math.cos(a), cy + R * Math.sin(a)); ctx.lineTo(cx + r2 * Math.cos(a), cy + r2 * Math.sin(a)); ctx.stroke();
    }
    ctx.strokeStyle = C.r; ctx.lineWidth = 2.5; const ar = ang(1);
    ctx.beginPath(); ctx.moveTo(cx + (R - 2) * Math.cos(ar), cy + (R - 2) * Math.sin(ar)); ctx.lineTo(cx + (R + 6) * Math.cos(ar), cy + (R + 6) * Math.sin(ar)); ctx.stroke();
    txt(ctx, '0', cx + (R - 12) * Math.cos(ang(0)), cy + (R - 12) * Math.sin(ang(0)) - 1, 9, C.muted);
    txt(ctx, '10', cx + (R - 13) * Math.cos(ang(1)), cy + (R - 13) * Math.sin(ang(1)), 9, C.muted);
    const an = ang(pct); // 指针
    ctx.strokeStyle = live ? '#fff' : '#5a636e'; ctx.lineWidth = 2.2; ctx.lineCap = 'round';
    ctx.beginPath(); ctx.moveTo(cx, cy); ctx.lineTo(cx + (R - 2) * Math.cos(an), cy + (R - 2) * Math.sin(an)); ctx.stroke(); ctx.lineCap = 'butt';
    // 数字框（右上）
    const bw = 50, bh = 19, bx = cx + 4, by = cy - R - 4;
    ctx.fillStyle = '#000'; ctx.fillRect(bx, by, bw, bh);
    ctx.strokeStyle = online ? '#fff' : C.r; ctx.lineWidth = 1; ctx.strokeRect(bx + 0.5, by + 0.5, bw - 1, bh - 1);
    txt(ctx, rpmTxt, bx + bw - 4, by + bh / 2 + 1, 13, live ? (online ? C.g : C.r) : C.muted, 'right', 'middle', 'bold');
    txt(ctx, (pct * 100).toFixed(0) + '%', cx + 2, cy + 13, 11, pct > 0.9 ? C.r : '#c9d1da');
    txt(ctx, label, cx, cy + 28, 11, C.muted);
  }
  function motors(o, v) {
    if (o.box.w < 120 || o.box.h < 100) return;
    const { ctx, box } = o, W = box.w, H = box.h;
    ctx.fillStyle = C.bg; ctx.fillRect(0, 0, W, H);
    txt(ctx, '电机　输出 %　转速 rpm', 10, 12, 13, C.muted, 'left');
    if (!v || !v.motors || !v.motors.length) { txt(ctx, v ? '读取参数中…' : '未连接', W / 2, H / 2, 12, C.muted); return; }
    txt(ctx, '总油门 ' + (v.thr != null ? v.thr.toFixed(0) : '--') + '%', W - 10, 12, 13, v.armed ? '#fff' : C.muted, 'right', 'middle', 'bold');
    const ms = v.motors.slice(0, 4), n = ms.length, cw = W / n, live = v.escAge >= 0 && v.escAge < 2;
    const R = Math.min(cw / 2 - 18, (H - 70) / 1.25);
    ms.forEach((m, i) => {
      const raw = m.ch >= 0 && v.servo ? v.servo[m.ch] : 0;
      const pct = raw > 0 ? Math.min(1, Math.max(0, (raw - DS_MIN) / (DS_MAX - DS_MIN))) : 0;
      const rpm = m.ch >= 0 && v.escRpm ? v.escRpm[m.ch] : 0;
      const online = m.ch >= 0 && ((v.escOnline >> m.ch) & 1) === 1;
      n1(ctx, cw * i + cw / 2 - 6, 34 + R + 10, R, pct, live ? String(rpm) : '--', 'M' + m.n + (m.ch >= 0 ? ' 口' + (m.ch + 1) : ''), live, online);
    });
    if (!live) txt(ctx, '没有转速数据（DSHOT_BIDIR_EN=0 或电调没上电）', W / 2, H - 9, 10, C.a);
  }

  window.Gauges = { setup, battery, compass, motors };
})();
