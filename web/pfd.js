// 主飞行显示（PFD），参照波音式布局：
// 中间姿态球 + 顶部固定坡度刻度和随动指针，左速度带，右高度带和升降速度，底部航向，顶部模式栏。
// 逻辑坐标 640x480，按容器缩放。
(function () {
  const W = 640, H = 480;
  const C = {
    sky: '#1f78cf', ground: '#86562c', white: '#ffffff', green: '#3ee05a',
    amber: '#ffb020', magenta: '#ff4fe0', tape: 'rgba(70,74,82,0.92)', black: '#000', grey: '#9aa3ad',
  };
  const FONT = '"Arial Narrow","Roboto Condensed","Helvetica Neue",Arial,sans-serif';
  const D2R = Math.PI / 180;

  function setup(canvas) {
    const ctx = canvas.getContext('2d');
    function resize() {
      // 尺寸用 clientWidth（不受 CSS zoom 影响的布局尺寸），实际像素再乘缩放倍数，放大后不糊。
      const r = { width: canvas.parentElement.clientWidth, height: canvas.parentElement.clientHeight };
      const scale = Math.min(r.width / W, r.height / H);
      const dpr = (window.devicePixelRatio || 1) * (parseFloat(document.documentElement.style.zoom) || 1);
      canvas.style.width = (W * scale) + 'px';
      canvas.style.height = (H * scale) + 'px';
      canvas.width = Math.round(W * scale * dpr);
      canvas.height = Math.round(H * scale * dpr);
      ctx.setTransform(scale * dpr, 0, 0, scale * dpr, 0, 0);
    }
    new ResizeObserver(resize).observe(canvas.parentElement);
    window.addEventListener("resize", resize); // 界面缩放后要按新的像素比重画
    resize();
    return { ctx, resize };
  }

  function text(ctx, s, x, y, size, color, align = 'center', base = 'middle', weight = '') {
    ctx.font = `${weight} ${size}px ${FONT}`;
    ctx.fillStyle = color;
    ctx.textAlign = align;
    ctx.textBaseline = base;
    ctx.fillText(s, x, y);
  }

  // 姿态球区域
  const ADI = { cx: 320, cy: 236, l: 170, r: 470, t: 86, b: 386, ch: 26 };
  const PPD = 5; // 每度像素

  function adiClip(ctx) {
    const { l, r, t, b, ch } = ADI;
    ctx.beginPath();
    ctx.moveTo(l + ch, t); ctx.lineTo(r - ch, t); ctx.lineTo(r, t + ch); ctx.lineTo(r, b - ch);
    ctx.lineTo(r - ch, b); ctx.lineTo(l + ch, b); ctx.lineTo(l, b - ch); ctx.lineTo(l, t + ch);
    ctx.closePath();
  }

  function drawADI(ctx, s) {
    const roll = s.roll || 0, pitch = (s.pitch || 0) / D2R;
    const { cx, cy } = ADI;
    ctx.save();
    adiClip(ctx);
    ctx.clip();
    ctx.translate(cx, cy);
    ctx.rotate(-roll);
    ctx.translate(0, pitch * PPD);
    ctx.fillStyle = C.sky; ctx.fillRect(-600, -1200, 1200, 1200);
    ctx.fillStyle = C.ground; ctx.fillRect(-600, 0, 1200, 1200);
    ctx.strokeStyle = C.white; ctx.lineWidth = 2;
    ctx.beginPath(); ctx.moveTo(-600, 0); ctx.lineTo(600, 0); ctx.stroke();
    // 俯仰刻度
    ctx.save();
    ctx.beginPath(); ctx.rect(-95, -pitch * PPD - 112, 190, 205); ctx.clip();
    for (let p = -90; p <= 90; p += 2.5) {
      if (p === 0) continue;
      const y = -p * PPD;
      const isTen = Math.abs(p % 10) < 1e-6, isFive = Math.abs(p % 5) < 1e-6;
      const hw = isTen ? 34 : isFive ? 17 : 8;
      ctx.lineWidth = 1.6;
      ctx.beginPath(); ctx.moveTo(-hw, y); ctx.lineTo(hw, y); ctx.stroke();
      if (isTen) {
        const lab = String(Math.abs(p));
        text(ctx, lab, -hw - 6, y, 15, C.white, 'right');
        text(ctx, lab, hw + 6, y, 15, C.white, 'left');
      }
    }
    ctx.restore();
    ctx.restore();

    // 坡度刻度（固定）
    const R = 136;
    ctx.save();
    ctx.translate(cx, cy);
    ctx.strokeStyle = C.white; ctx.fillStyle = C.white; ctx.lineWidth = 2;
    ctx.beginPath(); ctx.arc(0, 0, R, (-90 - 60) * D2R, (-90 + 60) * D2R); ctx.stroke();
    for (const a of [-60, -45, -30, -20, -10, 10, 20, 30, 45, 60]) {
      const len = (Math.abs(a) === 30 || Math.abs(a) === 60) ? 16 : 9;
      const ang = (a - 90) * D2R;
      ctx.beginPath();
      ctx.moveTo(Math.cos(ang) * R, Math.sin(ang) * R);
      ctx.lineTo(Math.cos(ang) * (R + len), Math.sin(ang) * (R + len));
      ctx.stroke();
    }
    // 0 度固定标记（尖朝下的空心三角）
    ctx.beginPath(); ctx.moveTo(0, -R); ctx.lineTo(-8, -R - 13); ctx.lineTo(8, -R - 13); ctx.closePath(); ctx.stroke();
    // 随动坡度指针 + 侧滑块
    ctx.rotate(-roll);
    const warn = Math.abs(roll) > 35 * D2R;
    ctx.fillStyle = warn ? C.amber : C.white;
    ctx.strokeStyle = ctx.fillStyle;
    ctx.beginPath(); ctx.moveTo(0, -R + 1); ctx.lineTo(-9, -R + 15); ctx.lineTo(9, -R + 15); ctx.closePath(); ctx.fill();
    ctx.beginPath(); ctx.moveTo(-10, -R + 18); ctx.lineTo(10, -R + 18); ctx.lineTo(12, -R + 24); ctx.lineTo(-12, -R + 24); ctx.closePath(); ctx.stroke();
    ctx.restore();

    // 飞机符号：黑底白边 L 形机翼 + 中心方块
    ctx.save();
    ctx.translate(cx, cy);
    ctx.lineWidth = 2; ctx.strokeStyle = C.white; ctx.fillStyle = C.black;
    for (const sgn of [-1, 1]) {
      ctx.beginPath();
      const xo = sgn * 112, xi = sgn * 40;
      ctx.moveTo(xo, -4); ctx.lineTo(xi, -4); ctx.lineTo(xi, 18); ctx.lineTo(xi - sgn * 9, 18);
      ctx.lineTo(xi - sgn * 9, 4); ctx.lineTo(xo, 4); ctx.closePath();
      ctx.fill(); ctx.stroke();
    }
    ctx.fillRect(-5, -5, 10, 10); ctx.strokeRect(-5, -5, 10, 10);
    ctx.restore();

    // 测距高度（RA）
    if (s.distAge >= 0 && s.distAge < 1.5) {
      text(ctx, 'RA ' + s.dist.toFixed(2), cx, ADI.b - 18, 20, C.white, 'center', 'middle', 'bold');
    }
    // 数据过期旗
    if (!(s.attAge >= 0 && s.attAge < 1.0)) {
      flag(ctx, 'ATT', cx - 30, cy - 40);
    }
  }

  function flag(ctx, s, x, y) {
    ctx.fillStyle = C.black; ctx.fillRect(x - 4, y - 14, 68, 28);
    ctx.strokeStyle = C.amber; ctx.lineWidth = 2; ctx.strokeRect(x - 4, y - 14, 68, 28);
    text(ctx, s, x + 30, y, 20, C.amber, 'center', 'middle', 'bold');
  }

  // 竖直刻度带（速度、高度）
  function tape(ctx, o) {
    const { x, w, value, ppu, step, labelEvery, fmt, title, side, valid } = o;
    const t = ADI.t, b = ADI.b, cy = ADI.cy;
    ctx.save();
    ctx.fillStyle = C.tape; ctx.fillRect(x, t, w, b - t);
    ctx.beginPath(); ctx.rect(x, t, w, b - t); ctx.clip();
    if (valid) {
      ctx.strokeStyle = C.white; ctx.lineWidth = 2;
      const range = (b - t) / 2 / ppu + step;
      const first = Math.floor((value - range) / step) * step;
      for (let v = first; v <= value + range; v += step) {
        const y = cy - (v - value) * ppu;
        const vv = Math.round(v / step) * step;
        const big = Math.abs(vv / labelEvery - Math.round(vv / labelEvery)) < 1e-6;
        const tx = side === 'left' ? x + w : x;
        const len = big ? 14 : 8;
        ctx.beginPath(); ctx.moveTo(tx, y); ctx.lineTo(tx + (side === 'left' ? -len : len), y); ctx.stroke();
        if (big) text(ctx, fmt(vv), side === 'left' ? x + w - 20 : x + 20, y, 17, C.white, side === 'left' ? 'right' : 'left');
      }
    }
    ctx.restore();
    // 读数框
    const bw = w + 6, bh = 34;
    const bx = side === 'left' ? x - 6 : x;
    ctx.fillStyle = C.black; ctx.strokeStyle = C.white; ctx.lineWidth = 2;
    ctx.beginPath();
    if (side === 'left') {
      ctx.moveTo(bx, cy - bh / 2); ctx.lineTo(bx + bw - 10, cy - bh / 2); ctx.lineTo(bx + bw - 10, cy - 7);
      ctx.lineTo(bx + bw, cy); ctx.lineTo(bx + bw - 10, cy + 7); ctx.lineTo(bx + bw - 10, cy + bh / 2); ctx.lineTo(bx, cy + bh / 2);
    } else {
      ctx.moveTo(bx + bw, cy - bh / 2); ctx.lineTo(bx + 10, cy - bh / 2); ctx.lineTo(bx + 10, cy - 7);
      ctx.lineTo(bx, cy); ctx.lineTo(bx + 10, cy + 7); ctx.lineTo(bx + 10, cy + bh / 2); ctx.lineTo(bx + bw, cy + bh / 2);
    }
    ctx.closePath(); ctx.fill(); ctx.stroke();
    text(ctx, valid ? fmt(value, true) : '---', side === 'left' ? bx + (bw - 10) / 2 : bx + 10 + (bw - 10) / 2, cy, 22,
      valid ? C.white : C.amber, 'center', 'middle', 'bold');
    text(ctx, title, x + w / 2, t - 12, 14, C.grey);
  }

  function vsi(ctx, climb, valid) {
    const x = 584, t = ADI.t + 20, b = ADI.b - 20, cy = ADI.cy, ppm = 30, max = 4;
    ctx.fillStyle = C.tape;
    ctx.beginPath(); ctx.moveTo(x, t); ctx.lineTo(x + 26, t + 30); ctx.lineTo(x + 26, b - 30); ctx.lineTo(x, b); ctx.closePath(); ctx.fill();
    ctx.strokeStyle = C.white; ctx.lineWidth = 2;
    for (let v = -max; v <= max; v += 1) {
      const y = cy - v * ppm;
      ctx.beginPath(); ctx.moveTo(x, y); ctx.lineTo(x + (v % 2 === 0 ? 10 : 6), y); ctx.stroke();
      if (v !== 0 && v % 2 === 0) text(ctx, String(Math.abs(v)), x - 3, y, 13, C.white, 'right');
    }
    if (valid) {
      const c = Math.max(-max, Math.min(max, climb));
      ctx.lineWidth = 3;
      ctx.beginPath(); ctx.moveTo(x + 60, cy); ctx.lineTo(x + 2, cy - c * ppm); ctx.stroke();
      text(ctx, (climb >= 0 ? '+' : '') + climb.toFixed(1), x + 14, climb >= 0 ? t - 10 : b + 10, 14, C.white);
    }
  }

  function heading(ctx, hdg, valid) {
    const cx = ADI.cx, cyc = 600, R = 190, top = 408;
    ctx.save();
    ctx.beginPath(); ctx.rect(cx - 200, top, 400, H - top); ctx.clip();
    ctx.fillStyle = C.tape;
    ctx.beginPath(); ctx.arc(cx, cyc, R, 0, Math.PI * 2); ctx.fill();
    if (valid) {
      ctx.strokeStyle = C.white; ctx.lineWidth = 2;
      for (let d = 0; d < 360; d += 5) {
        const a = (d - hdg - 90) * D2R;
        const len = d % 10 === 0 ? 12 : 6;
        ctx.beginPath();
        ctx.moveTo(cx + Math.cos(a) * R, cyc + Math.sin(a) * R);
        ctx.lineTo(cx + Math.cos(a) * (R - len), cyc + Math.sin(a) * (R - len));
        ctx.stroke();
        if (d % 30 === 0) {
          const lab = { 0: 'N', 90: 'E', 180: 'S', 270: 'W' }[d] || String(d / 10);
          ctx.save();
          ctx.translate(cx + Math.cos(a) * (R - 26), cyc + Math.sin(a) * (R - 26));
          ctx.rotate(a + Math.PI / 2);
          text(ctx, lab, 0, 0, 16, C.white);
          ctx.restore();
        }
      }
    }
    ctx.restore();
    // 指示线和读数
    ctx.strokeStyle = C.white; ctx.lineWidth = 2;
    ctx.beginPath(); ctx.moveTo(cx, cyc - R); ctx.lineTo(cx, cyc - R + 16); ctx.stroke();
    ctx.fillStyle = C.black;
    ctx.fillRect(cx - 34, top - 24, 68, 24); ctx.strokeRect(cx - 34, top - 24, 68, 24);
    text(ctx, valid ? String(Math.round(((hdg % 360) + 360) % 360)).padStart(3, '0') + '°' : '---', cx, top - 12, 18, valid ? C.white : C.amber, 'center', 'middle', 'bold');
  }

  function fma(ctx, s) {
    const y = 6, h = 40;
    ctx.strokeStyle = C.grey; ctx.lineWidth = 1;
    const cells = [
      { x: 150, w: 160, t: s.mode || '--', c: C.green },
      { x: 310, w: 140, t: s.armed ? '已解锁 ARMED' : '未解锁', c: s.armed ? C.amber : C.white },
      { x: 450, w: 160, t: s.hbAge >= 0 && s.hbAge < 3 ? `sys ${s.sys}  ${s.rate} msg/s` : '无心跳', c: s.hbAge >= 0 && s.hbAge < 3 ? C.white : C.amber },
    ];
    ctx.fillStyle = C.black; ctx.fillRect(150, y, 460, h);
    for (const c of cells) {
      ctx.strokeRect(c.x, y, c.w, h);
      text(ctx, c.t, c.x + c.w / 2, y + h / 2, 18, c.c, 'center', 'middle', 'bold');
    }
    // 左上角电池
    if (s.batV > 0) {
      const cell = s.cells > 0 ? s.batV / s.cells : 0;
      const col = cell > 0 && cell < 3.5 ? C.amber : C.white;
      text(ctx, s.batV.toFixed(2) + ' V', 12, 18, 18, col, 'left', 'middle', 'bold');
      text(ctx, (cell > 0 ? cell.toFixed(2) + ' V/节  ' : '') + s.batA.toFixed(1) + ' A', 12, 40, 14, col, 'left');
    }
  }

  function draw(ctx, s) {
    ctx.fillStyle = C.black; ctx.fillRect(0, 0, W, H);
    if (!s) {
      text(ctx, '未连接飞机', W / 2, H / 2, 28, C.grey);
      return;
    }
    drawADI(ctx, s);
    const posOk = s.posAge >= 0 && s.posAge < 1.5;
    const gs = Math.hypot(s.vx || 0, s.vy || 0);
    tape(ctx, { x: 76, w: 70, value: posOk ? gs : s.gs, ppu: 40, step: 0.5, labelEvery: 1, side: 'left', valid: posOk || s.gs > 0,
      fmt: (v, big) => big ? v.toFixed(1) : String(Math.round(v)), title: '地速 m/s' });
    tape(ctx, { x: 494, w: 76, value: posOk ? -s.z : 0, ppu: 60, step: 0.25, labelEvery: 1, side: 'right', valid: posOk,
      fmt: (v, big) => big ? v.toFixed(2) : String(Math.round(v)), title: '高度 m(相对)' });
    vsi(ctx, posOk ? -s.vz : s.climb, posOk);
    heading(ctx, s.hdg, s.hbAge >= 0 && s.hbAge < 3);
    fma(ctx, s);
  }

  window.PFD = { setup, draw };
})();
