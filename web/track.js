// 水平轨迹俯视图：北朝上、东朝右，等比例。
// 红线 = EKF 估计位置（LOCAL_POSITION_NED x/y），绿线 = 只用光流积分出来的位置（后端 flowtrack.go）。
// 飞机 = 白点 + 机头短线。每次解锁或点「清空」，后端 trackEpoch 加 1，这里清掉旧轨迹。
(function () {
  const RED = '#ff5a4f', GREEN = '#3ee05a', GRID = '#262c34', AXIS = '#3a424d', TXT = '#8b95a1';
  const MAXPTS = 6000; // 10 Hz 时约 10 分钟
  const st = { sys: null, epoch: null, ekf: [], flow: [], lastT: 0 };

  function setup(canvas) {
    const ctx = canvas.getContext('2d');
    const box = { w: 300, h: 300 };
    function resize() {
      // 尺寸用 clientWidth（不受 CSS zoom 影响的布局尺寸），实际像素再乘缩放倍数，放大后不糊。
      const r = { width: canvas.parentElement.clientWidth, height: canvas.parentElement.clientHeight };
      const dpr = (window.devicePixelRatio || 1) * (parseFloat(document.documentElement.style.zoom) || 1);
      box.w = Math.max(100, r.width); box.h = Math.max(100, r.height);
      canvas.style.width = box.w + 'px'; canvas.style.height = box.h + 'px';
      canvas.width = Math.round(box.w * dpr); canvas.height = Math.round(box.h * dpr);
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    }
    new ResizeObserver(resize).observe(canvas.parentElement);
    window.addEventListener("resize", resize); // 界面缩放后要按新的像素比重画
    resize();
    return { ctx, box };
  }

  function clear() { st.ekf = []; st.flow = []; }

  // 每帧调用；按 10 Hz 记点
  function push(v) {
    if (!v) return;
    if (v.sys !== st.sys || v.trackEpoch !== st.epoch) { st.sys = v.sys; st.epoch = v.trackEpoch; clear(); }
    const now = performance.now();
    if (now - st.lastT < 100) return;
    st.lastT = now;
    if (v.posAge >= 0 && v.posAge < 1.5 && isFinite(v.x) && isFinite(v.y)) add(st.ekf, v.x, v.y);
    if (v.flowAge >= 0 && v.flowAge < 1.5 && isFinite(v.flowX) && isFinite(v.flowY)) add(st.flow, v.flowX, v.flowY);
  }
  function add(arr, n, e) {
    const l = arr[arr.length - 1];
    if (l && Math.abs(l[0] - n) < 0.005 && Math.abs(l[1] - e) < 0.005) return; // 不动就不加点
    arr.push([n, e]);
    if (arr.length > MAXPTS) arr.splice(0, arr.length - MAXPTS);
  }

  function niceStep(span) {
    const raw = span / 6, p = Math.pow(10, Math.floor(Math.log10(raw)));
    for (const k of [1, 2, 5, 10]) if (k * p >= raw) return k * p;
    return 10 * p;
  }

  // ov（可选，单机控制页用）：path 预演路线 [[n,e]...]、origin 起点 [n,e]、boxR 安全半径、target 当前目标 [n,e]
  function draw(o, v, ov) {
    ov = ov || {};
    const { ctx, box } = o, W = box.w, H = box.h;
    ctx.clearRect(0, 0, W, H);
    ctx.fillStyle = '#0a0c0f'; ctx.fillRect(0, 0, W, H);
    // 范围：所有点 + 当前位置，最少 2 m
    let minN = Infinity, maxN = -Infinity, minE = Infinity, maxE = -Infinity;
    const take = (n, e) => { if (n < minN) minN = n; if (n > maxN) maxN = n; if (e < minE) minE = e; if (e > maxE) maxE = e; };
    st.ekf.forEach((p) => take(p[0], p[1])); st.flow.forEach((p) => take(p[0], p[1]));
    if (v && isFinite(v.x)) take(v.x, v.y);
    if (ov.path) ov.path.forEach((p) => take(p[0], p[1]));
    if (ov.origin && ov.boxR) { take(ov.origin[0] - ov.boxR, ov.origin[1] - ov.boxR); take(ov.origin[0] + ov.boxR, ov.origin[1] + ov.boxR); }
    if (!isFinite(minN)) { minN = -1; maxN = 1; minE = -1; maxE = 1; }
    const pad = 36;
    const cN = (minN + maxN) / 2, cE = (minE + maxE) / 2;
    const span = Math.max(2, (maxN - minN) * 1.15, (maxE - minE) * 1.15 * (H - 2 * pad) / (W - 2 * pad));
    const k = (H - 2 * pad) / span; // 像素/米
    const X = (e) => W / 2 + (e - cE) * k, Y = (n) => H / 2 - (n - cN) * k;

    // 网格
    const step = niceStep(span);
    ctx.lineWidth = 1; ctx.font = '11px Consolas, monospace'; ctx.fillStyle = TXT;
    const e0 = Math.ceil((cE - W / 2 / k) / step) * step, n0 = Math.ceil((cN - H / 2 / k) / step) * step;
    ctx.textAlign = 'left'; ctx.textBaseline = 'top';
    for (let e = e0; X(e) < W; e += step) {
      ctx.strokeStyle = Math.abs(e) < step / 1e3 ? AXIS : GRID;
      ctx.beginPath(); ctx.moveTo(Math.round(X(e)) + 0.5, 0); ctx.lineTo(Math.round(X(e)) + 0.5, H); ctx.stroke();
      ctx.fillText(+e.toFixed(3) + '', X(e) + 3, H - 15);
    }
    ctx.textBaseline = 'bottom';
    for (let n = n0; Y(n) > 0; n += step) {
      ctx.strokeStyle = Math.abs(n) < step / 1e3 ? AXIS : GRID;
      ctx.beginPath(); ctx.moveTo(0, Math.round(Y(n)) + 0.5); ctx.lineTo(W, Math.round(Y(n)) + 0.5); ctx.stroke();
      ctx.fillText(+n.toFixed(3) + '', 3, Y(n) - 2);
    }
    // 指北
    ctx.fillStyle = TXT; ctx.textAlign = 'right'; ctx.textBaseline = 'top'; ctx.font = '12px sans-serif';
    ctx.fillText('N ↑  E →   网格 ' + step + ' m', W - 8, 8);

    const line = (arr, color) => {
      if (arr.length < 2) return;
      ctx.strokeStyle = color; ctx.lineWidth = 1.6; ctx.lineJoin = 'round';
      ctx.beginPath(); ctx.moveTo(X(arr[0][1]), Y(arr[0][0]));
      for (let i = 1; i < arr.length; i++) ctx.lineTo(X(arr[i][1]), Y(arr[i][0]));
      ctx.stroke();
    };
    if (ov.origin && ov.boxR) { // 安全半径
      ctx.strokeStyle = 'rgba(255,90,79,0.55)'; ctx.lineWidth = 1.2; ctx.setLineDash([3, 4]);
      ctx.beginPath(); ctx.arc(X(ov.origin[1]), Y(ov.origin[0]), ov.boxR * k, 0, 2 * Math.PI); ctx.stroke(); ctx.setLineDash([]);
    }
    if (ov.path && ov.path.length > 1) { // 预演路线
      ctx.strokeStyle = '#ffd23f'; ctx.lineWidth = 1.6; ctx.setLineDash([6, 4]);
      ctx.beginPath(); ctx.moveTo(X(ov.path[0][1]), Y(ov.path[0][0]));
      for (let i = 1; i < ov.path.length; i++) ctx.lineTo(X(ov.path[i][1]), Y(ov.path[i][0]));
      ctx.stroke(); ctx.setLineDash([]);
      ctx.fillStyle = '#ffd23f'; ov.path.forEach((p) => { ctx.beginPath(); ctx.arc(X(p[1]), Y(p[0]), 2.5, 0, 2 * Math.PI); ctx.fill(); });
    }
    if (!ov.path) line(st.flow, GREEN);
    line(st.ekf, RED);
    if (ov.target && isFinite(ov.target[0])) {
      ctx.strokeStyle = '#4fc3ff'; ctx.lineWidth = 2; const tx = X(ov.target[1]), ty = Y(ov.target[0]);
      ctx.beginPath(); ctx.moveTo(tx - 7, ty); ctx.lineTo(tx + 7, ty); ctx.moveTo(tx, ty - 7); ctx.lineTo(tx, ty + 7); ctx.stroke();
    }

    // 光流当前点
    if (v && isFinite(v.flowX)) {
      ctx.fillStyle = GREEN; ctx.beginPath(); ctx.arc(X(v.flowY), Y(v.flowX), 3, 0, 2 * Math.PI); ctx.fill();
    }
    // 飞机：白点 + 机头
    if (v && isFinite(v.x)) {
      const px = X(v.y), py = Y(v.x), yaw = v.yaw || 0;
      ctx.strokeStyle = '#fff'; ctx.lineWidth = 2;
      ctx.beginPath(); ctx.moveTo(px, py); ctx.lineTo(px + 16 * Math.sin(yaw), py - 16 * Math.cos(yaw)); ctx.stroke();
      ctx.fillStyle = '#fff'; ctx.beginPath(); ctx.arc(px, py, 5, 0, 2 * Math.PI); ctx.fill();
    }
    if (!v) { ctx.fillStyle = TXT; ctx.textAlign = 'center'; ctx.textBaseline = 'middle'; ctx.fillText('未连接', W / 2, H / 2); }
  }

  function info(v) {
    if (!v) return '';
    const d = isFinite(v.flowX) ? Math.hypot(v.x - v.flowX, v.y - v.flowY) : NaN;
    return { pts: st.ekf.length, gap: d };
  }

  window.Track = { setup, push, draw, info };
})();
