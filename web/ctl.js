// 单机控制页：积木编程（Blockly）+ 预演 + 起飞前检查 + 执行状态。
// 程序在后端执行（ctl.go），这里只把积木翻译成步骤、显示状态、发按钮请求。
// 积木上的文字用英文（用户要求），界面其他部分是中文。
(function () {
  const $ = (s) => document.querySelector(s);
  const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
  const nf = (x, d) => (x == null || !isFinite(x)) ? '--' : (+x).toFixed(d);

  // 每个网页窗口一个 id，用来区分控制权
  let clientId = sessionStorage.getItem('ctl_client');
  if (!clientId) { clientId = Math.random().toString(36).slice(2) + Date.now().toString(36); sessionStorage.setItem('ctl_client', clientId); }

  async function api(method, url, body) {
    const r = await fetch(url, { method, headers: { 'Content-Type': 'application/json', 'X-Client': clientId }, body: body ? JSON.stringify(body) : undefined });
    const j = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(j.error || r.statusText);
    return j;
  }

  // ---------------- 积木定义 ----------------
  const C_FLY = 210, C_CTL = 120, C_START = 45;
  function defineBlocks() {
    Blockly.common.defineBlocksWithJsonArray([
      { type: 'prog_start', message0: 'start', nextStatement: null, colour: C_START,
        tooltip: 'Program starts here. Only blocks below this one run.', hat: 'cap' },
      { type: 'fly_takeoff', message0: 'take off', previousStatement: null, nextStatement: null, colour: 0,
        tooltip: 'First block only. Arm with the RC first, then run. Climbs to the take-off height in Settings. Skipped if already flying.' },
      { type: 'fly_land', message0: 'land', previousStatement: null, colour: 0,
        tooltip: 'Last block only. Descends at 0.4 m/s; when the rangefinder has come down smoothly below 0.10 m, keeps the vehicle level and cuts throttle to near idle in 0.4 s, then disarms.' },
      { type: 'fly_move', message0: 'move %1 %2 m at %3 m/s',
        args0: [
          { type: 'field_dropdown', name: 'DIR', options: [['forward', 'fwd'], ['back', 'back'], ['left', 'left'], ['right', 'right'], ['up', 'up'], ['down', 'down']] },
          { type: 'field_number', name: 'DIST', value: 1, min: 0, max: 20, precision: 0.1 },
          { type: 'field_number', name: 'SPEED', value: 0.5, min: 0.1, max: 3, precision: 0.1 }],
        previousStatement: null, nextStatement: null, colour: C_FLY,
        tooltip: 'Fly a distance relative to the current program heading, then wait until arrived.' },
      { type: 'fly_vel', message0: 'fly %1 at %2 m/s for %3 s',
        args0: [
          { type: 'field_dropdown', name: 'DIR', options: [['forward', 'fwd'], ['back', 'back'], ['left', 'left'], ['right', 'right']] },
          { type: 'field_number', name: 'SPEED', value: 0.5, min: 0, max: 3, precision: 0.1 },
          { type: 'field_number', name: 'DUR', value: 3, min: 0.1, max: 10, precision: 0.1 }],
        previousStatement: null, nextStatement: null, colour: C_FLY,
        tooltip: 'Velocity step (open loop, no position correction). Use for response-time (tau) tests.' },
      { type: 'fly_hover', message0: 'hover %1 s',
        args0: [{ type: 'field_number', name: 'DUR', value: 2, min: 0, max: 600, precision: 0.1 }],
        previousStatement: null, nextStatement: null, colour: C_FLY, tooltip: 'Hold position.' },
      { type: 'fly_turn', message0: 'turn %1 %2 °',
        args0: [
          { type: 'field_dropdown', name: 'DIR', options: [['right', 'right'], ['left', 'left']] },
          { type: 'field_number', name: 'DEG', value: 90, min: 0, max: 360, precision: 1 }],
        previousStatement: null, nextStatement: null, colour: C_FLY,
        tooltip: 'Turn the nose. "forward" in later blocks follows the new heading.' },
      { type: 'ctl_repeat', message0: 'repeat %1 times', message1: '%1',
        args0: [{ type: 'field_number', name: 'N', value: 4, min: 0, max: 100, precision: 1 }],
        args1: [{ type: 'input_statement', name: 'DO' }],
        previousStatement: null, nextStatement: null, colour: C_CTL },
      { type: 'ctl_mark', message0: 'mark %1',
        args0: [{ type: 'field_input', name: 'TEXT', text: 'step' }],
        previousStatement: null, nextStatement: null, colour: C_CTL,
        tooltip: 'Write a marker into the run record (for finding this moment in the data later).' },
    ]);
  }

  // 积木 → 步骤（后端 Step）
  function compile(ws) {
    const starts = ws.getTopBlocks(true).filter((b) => b.type === 'prog_start');
    if (starts.length === 0) return { err: '没有 start 积木' };
    if (starts.length > 1) return { err: '只能有一个 start 积木' };
    const walk = (b) => {
      const out = [];
      for (; b; b = b.getNextBlock()) {
        if (!b.isEnabled()) continue;
        const f = (n) => b.getFieldValue(n);
        const id = b.id;
        switch (b.type) {
          case 'fly_move': {
            const d = +f('DIST'), dir = f('DIR');
            out.push({ id, op: 'move', fwd: dir === 'fwd' ? d : dir === 'back' ? -d : 0, right: dir === 'right' ? d : dir === 'left' ? -d : 0,
              up: dir === 'up' ? d : dir === 'down' ? -d : 0, speed: +f('SPEED') });
            break;
          }
          case 'fly_vel': {
            const s = +f('SPEED'), dir = f('DIR');
            out.push({ id, op: 'vel', fwd: dir === 'fwd' ? s : dir === 'back' ? -s : 0, right: dir === 'right' ? s : dir === 'left' ? -s : 0, dur: +f('DUR') });
            break;
          }
          case 'fly_hover': out.push({ id, op: 'hover', dur: +f('DUR') }); break;
          case 'fly_takeoff': out.push({ id, op: 'takeoff' }); break;
          case 'fly_land': out.push({ id, op: 'land' }); break;
          case 'fly_turn': out.push({ id, op: 'turn', deg: (f('DIR') === 'left' ? -1 : 1) * +f('DEG') }); break;
          case 'ctl_repeat': out.push({ id, op: 'repeat', n: +f('N'), body: walk(b.getInputTargetBlock('DO')) }); break;
          case 'ctl_mark': out.push({ id, op: 'mark', text: f('TEXT') }); break;
        }
      }
      return out;
    };
    return { steps: walk(starts[0].getNextBlock()) };
  }

  // 示例程序：[type, fields, body?] 列表 → Blockly 序列化 JSON
  function chain(list) {
    let next = null;
    for (let i = list.length - 1; i >= 0; i--) {
      const [type, fields, body] = list[i];
      const b = { type, fields: fields || {} };
      if (body) b.inputs = { DO: { block: chain(body) } };
      if (next) b.next = { block: next };
      next = b;
    }
    return next;
  }
  const prog = (list) => ({ blocks: { languageVersion: 0, blocks: [Object.assign({ type: 'prog_start', x: 30, y: 30 }, list.length ? { next: { block: chain(list) } } : {})] } });
  const EXAMPLES = {
    '方框 2 m': prog([['ctl_repeat', { N: 4 }, [['fly_move', { DIR: 'fwd', DIST: 2, SPEED: 0.5 }], ['fly_hover', { DUR: 2 }], ['fly_turn', { DIR: 'right', DEG: 90 }]]]]),
    'τ 阶跃测试 0.5 m/s': prog([['fly_hover', { DUR: 3 }],
      ['ctl_mark', { TEXT: 'fwd+' }], ['fly_vel', { DIR: 'fwd', SPEED: 0.5, DUR: 3 }], ['fly_hover', { DUR: 4 }],
      ['ctl_mark', { TEXT: 'back+' }], ['fly_vel', { DIR: 'back', SPEED: 0.5, DUR: 3 }], ['fly_hover', { DUR: 4 }],
      ['ctl_mark', { TEXT: 'right+' }], ['fly_vel', { DIR: 'right', SPEED: 0.5, DUR: 3 }], ['fly_hover', { DUR: 4 }],
      ['ctl_mark', { TEXT: 'left+' }], ['fly_vel', { DIR: 'left', SPEED: 0.5, DUR: 3 }], ['fly_hover', { DUR: 4 }]]),
    '悬停 30 秒': prog([['fly_hover', { DUR: 30 }]]),
    '起飞 → 悬停 5 秒 → 降落': prog([['fly_takeoff'], ['fly_hover', { DUR: 5 }], ['fly_land']]),
    '上下 0.4 m': prog([['fly_move', { DIR: 'up', DIST: 0.4, SPEED: 0.3 }], ['fly_hover', { DUR: 3 }], ['fly_move', { DIR: 'down', DIST: 0.4, SPEED: 0.3 }], ['fly_hover', { DUR: 3 }]]),
  };

  // ---------------- 工作区 ----------------
  let ws = null, planTimer = null, lastPlan = null, lastSteps = null, compileErr = '';
  function inject() {
    defineBlocks();
    const theme = Blockly.Theme.defineTheme('tydark', {
      name: 'tydark', base: Blockly.Themes.Classic,
      componentStyles: { workspaceBackgroundColour: '#0f1216', toolboxBackgroundColour: '#181c22', toolboxForegroundColour: '#e6e9ee',
        flyoutBackgroundColour: '#1b2027', flyoutForegroundColour: '#ccc', flyoutOpacity: 1, scrollbarColour: '#4a5360', scrollbarOpacity: 0.7,
        insertionMarkerColour: '#ffffff', insertionMarkerOpacity: 0.3, cursorColour: '#d0d0d0' },
    });
    ws = Blockly.inject($('#blocklyDiv'), {
      toolbox: { kind: 'flyoutToolbox', contents: [
        { kind: 'block', type: 'prog_start' }, { kind: 'block', type: 'fly_takeoff' }, { kind: 'block', type: 'fly_land' },
        { kind: 'block', type: 'fly_move' }, { kind: 'block', type: 'fly_vel' }, { kind: 'block', type: 'fly_hover' }, { kind: 'block', type: 'fly_turn' },
        { kind: 'block', type: 'ctl_repeat' }, { kind: 'block', type: 'ctl_mark' }] },
      renderer: 'zelos', theme, media: 'vendor/blockly/media/', sounds: false, trashcan: true,
      zoom: { controls: true, wheel: false, startScale: 0.75, maxScale: 2, minScale: 0.4 },
      move: { scrollbars: true, drag: true, wheel: true },
    });
    ws.addChangeListener(Blockly.Events.disableOrphans);
    const saved = localStorage.getItem('ctl_ws');
    try { Blockly.serialization.workspaces.load(saved ? JSON.parse(saved) : EXAMPLES['方框 2 m'], ws); }
    catch (e) { Blockly.serialization.workspaces.load(EXAMPLES['方框 2 m'], ws); }
    $('#progName').value = localStorage.getItem('ctl_name') || '方框 2 m';
    ws.addChangeListener((e) => {
      if (e.isUiEvent) return;
      localStorage.setItem('ctl_ws', JSON.stringify(Blockly.serialization.workspaces.save(ws)));
      schedulePlan();
    });
    new ResizeObserver(() => Blockly.svgResize(ws)).observe($('#blocklyDiv'));
    window.addEventListener('resize', fixZoom);
    fixZoom();
    schedulePlan();
  }

  // 界面缩放（app.js 给整个页面设 CSS zoom）会让 Blockly 拖动的距离按缩放倍数放大（125% 时鼠标移 100 像素、积木移 125）。
  // 所以积木区反向缩放回 1，改用 Blockly 自己的缩放来跟随界面大小；用户在积木区里自己调的缩放比例保留。
  let uiZoom = 1;
  function fixZoom() {
    if (!ws) return;
    const z = parseFloat(document.documentElement.style.zoom) || 1;
    $('#blocklyDiv').style.zoom = String(1 / z);
    if (Math.abs(z - uiZoom) > 1e-6) {
      ws.setScale(ws.scale * z / uiZoom);
      uiZoom = z;
    }
    Blockly.svgResize(ws);
  }

  function schedulePlan() { clearTimeout(planTimer); planTimer = setTimeout(doPlan, 300); }
  async function doPlan() {
    if (!ws) return;
    const c = compile(ws);
    compileErr = c.err || '';
    lastSteps = c.steps || null;
    if (c.err) { lastPlan = null; renderPlan(); return; }
    try {
      lastPlan = await api('POST', '/api/ctl/plan', { sys: App.sel() ?? 0, steps: c.steps });
    } catch (e) { lastPlan = null; compileErr = '预演失败：' + e.message; }
    renderPlan();
  }
  let warned = [];
  function renderPlan() {
    warned.forEach((b) => { try { b.setWarningText(null); } catch (e) { } });
    warned = [];
    const box = $('#planErr');
    if (compileErr) { box.innerHTML = `<div class="bad">${esc(compileErr)}</div>`; $('#planInfo').textContent = ''; return; }
    if (!lastPlan) { box.innerHTML = ''; return; }
    const p = lastPlan.plan;
    $('#planInfo').textContent = `展开后 ${p.steps} 步，约 ${nf(p.duration, 0)} s` + (lastPlan.relative ? '（没有飞机位置，按原点朝北预演）' : '（从飞机当前位置、机头方向预演）');
    box.innerHTML = (p.errors || []).map((e) => `<div class="bad">✘ ${esc(e.msg)}</div>`).join('') || '<div class="ok">✔ 预演通过：路线在安全半径和高度范围内</div>';
    for (const e of p.errors || []) {
      const b = e.id && ws.getBlockById(e.id);
      if (b) { try { b.setWarningText(e.msg); warned.push(b); } catch (x) { } }
    }
  }

  // ---------------- 程序文件 ----------------
  async function refreshProgList() {
    const list = await api('GET', '/api/ctl/programs').catch(() => []);
    $('#progOpen').innerHTML = '<option value="">打开…</option>' + list.map((p) => `<option value="${esc(p.name)}">${esc(p.name)}（${esc(p.t)}）</option>`).join('');
  }
  function bindFiles() {
    $('#progEx').innerHTML = '<option value="">示例…</option>' + Object.keys(EXAMPLES).map((k) => `<option>${esc(k)}</option>`).join('');
    $('#progEx').onchange = () => {
      const k = $('#progEx').value; $('#progEx').value = '';
      if (!k || !ws) return;
      ws.clear(); Blockly.serialization.workspaces.load(EXAMPLES[k], ws); $('#progName').value = k; localStorage.setItem('ctl_name', k);
    };
    $('#progNew').onclick = () => { if (!ws) return; ws.clear(); Blockly.serialization.workspaces.load(prog([]), ws); $('#progName').value = '未命名'; };
    $('#progSave').onclick = async () => {
      try {
        const r = await api('POST', '/api/ctl/programs', { name: $('#progName').value, workspace: Blockly.serialization.workspaces.save(ws) });
        $('#progName').value = r.name; localStorage.setItem('ctl_name', r.name); flash('已保存：' + r.name); refreshProgList();
      } catch (e) { flash('保存失败：' + e.message, true); }
    };
    $('#progOpen').onchange = async () => {
      const n = $('#progOpen').value; $('#progOpen').value = '';
      if (!n) return;
      try {
        const r = await api('GET', '/api/ctl/programs/' + encodeURIComponent(n));
        ws.clear(); Blockly.serialization.workspaces.load(r.workspace, ws); $('#progName').value = r.name; localStorage.setItem('ctl_name', r.name);
      } catch (e) { flash('打开失败：' + e.message, true); }
    };
    $('#progName').onchange = () => localStorage.setItem('ctl_name', $('#progName').value);
  }

  let flashT;
  function flash(s, bad) {
    const el = $('#ctlFlash');
    el.textContent = s; el.className = bad ? 'bad' : 'ok';
    clearTimeout(flashT); flashT = setTimeout(() => { el.textContent = ''; }, 6000);
  }

  // ---------------- 按钮 ----------------
  let forceArm = 0;
  function bindButtons() {
    $('#ctlLock').onclick = async () => {
      const ctl = App.snap().ctl || {};
      const mine = ctl.owner === clientId;
      try {
        if (mine) { await api('POST', '/api/ctl/unlock'); return; }
        if (ctl.owner && Date.now() - forceArm > 3000) { forceArm = Date.now(); flash('控制权在另一个窗口，3 秒内再点一次强行取得', true); return; }
        await api('POST', '/api/ctl/lock', { force: !!ctl.owner });
      } catch (e) { flash(e.message, true); }
    };
    const act = (url, body, okMsg) => async () => {
      try { await api('POST', url, body ? body() : undefined); if (okMsg) flash(okMsg); } catch (e) { flash(e.message, true); }
    };
    $('#ctlTakeoff').onclick = act('/api/ctl/takeoff', () => ({ sys: App.sel() }), '开始起飞');
    $('#ctlRun').onclick = async () => {
      const c = compile(ws);
      if (c.err) { flash(c.err, true); return; }
      try {
        await api('POST', '/api/ctl/run', { sys: App.sel(), steps: c.steps, name: $('#progName').value, workspace: Blockly.serialization.workspaces.save(ws) });
        flash('开始运行');
      } catch (e) { flash(e.message, true); }
    };
    $('#ctlPause').onclick = async () => {
      const run = (App.snap().ctl || {}).run;
      try { await api('POST', '/api/ctl/pause', { pause: !(run && run.phase === 'paused') }); } catch (e) { flash(e.message, true); }
    };
    $('#ctlStop').onclick = act('/api/ctl/stop', null, '已停止，切位置模式');
    $('#ctlLand').onclick = act('/api/ctl/land', () => ({ sys: App.sel() }), '已发送降落');
    $('#ctlSim').onchange = async () => {
      try { await api('POST', '/api/ctl/sim', { on: $('#ctlSim').checked }); } catch (e) { flash(e.message, true); $('#ctlSim').checked = !$('#ctlSim').checked; }
    };
    $('#simArm').onclick = act('/api/ctl/arm', () => ({ sys: App.sel(), arm: true }), '已发送仿真解锁');
    $('#simDisarm').onclick = act('/api/ctl/arm', () => ({ sys: App.sel(), arm: false }), '已发送仿真上锁');
    $('#cfgSave').onclick = async () => {
      const g = (id) => +$('#' + id).value;
      try {
        await api('POST', '/api/ctl/config', { boxR: g('cfBoxR'), maxAlt: g('cfMaxAlt'), minAlt: g('cfMinAlt'), vMax: g('cfVMax'),
          takeoffAlt: g('cfTkoAlt'), cellAbort: g('cfCellAbort'), cellStart: g('cfCellStart') });
        flash('设置已保存'); cfgShown = ''; schedulePlan();
      } catch (e) { flash('设置没保存：' + e.message, true); }
    };
  }

  // ---------------- 状态显示 ----------------
  const PHASE = { prestream: '准备进入 Offboard', takeoff: '起飞中', run: '运行中', paused: '已暂停（原地悬停）', landing: '降落中' };
  const EVC = { abort: 'bad', takeover: 'warn', lost: 'bad', warn: 'warn', done: 'ok', start: 'ok', mark: 'muted' };
  let cfgShown = '', lastEvKey = null, lastHL = null, prepT = 0;

  function slow(v, snap) {
    if (!ws) return;
    const ctl = snap.ctl || {};
    const run = ctl.run;
    const mine = ctl.owner === clientId;
    const chk = v && ctl.checks ? ctl.checks[String(v.sys)] : null;
    const items = chk ? chk.items : [];
    const allOK = !!chk && items.every((it) => !it.need || it.ok);

    // 数据频率不够就请求提速（每 5 秒最多一次）
    if (v && items.some((it) => it.name === '数据频率' && !it.ok) && Date.now() - prepT > 5000) {
      prepT = Date.now(); api('POST', '/api/ctl/prepare', { sys: v.sys }).catch(() => { });
    }

    $('#ctlChecks').innerHTML = !v ? '<div class="muted">没有飞机</div>' : items.map((it) =>
      `<div class="chk-row"><span class="lamp ${it.ok ? 'g' : it.need ? 'r' : 'a'}">${esc(it.name)}</span><span class="muted">${esc(it.detail)}</span></div>`).join('') +
      (chk ? `<div class="chk-row"><span class="lamp ${v.armed ? 'a' : ''}">${v.armed ? '已解锁' : '未解锁'}</span><span class="muted">高度 ${nf(chk.alt, 2)} m（地面按${esc(chk.groundSrc)}），${v.landed === 1 ? '在地面' : v.landed === 2 ? '在空中' : v.landed === 3 ? '起飞中' : v.landed === 4 ? '降落中' : '着陆状态未知'}，${esc(v.mode)}</span></div>` : '');

    // 状态
    let h = '';
    if (run) {
      h += `<div class="kv"><span>状态</span><span><b class="${run.ending ? 'warn' : 'ok'}">${run.ending ? '结束中：' + esc(run.endReason) : PHASE[run.phase] || run.phase}</b></span>
        <span>程序</span><span>${esc(run.name || (run.kind === 'takeoff' ? '一键起飞' : ''))}</span>
        <span>步骤</span><span>${run.n ? Math.min(run.i + 1, run.n) + ' / ' + run.n + '　' + esc(run.stepText || '') : '--'}</span>
        <span>用时</span><span>${nf(run.elapsed, 1)} s</span></div>`;
    } else if (ctl.last && ctl.last.reason) {
      h += `<div class="kv"><span>上次</span><span class="${ctl.last.kind === 'done' ? 'ok' : ctl.last.kind === 'takeover' ? 'warn' : 'bad'}">${esc(ctl.last.t)} ${esc(ctl.last.reason)}（${nf(ctl.last.dur, 1)} s）</span>
        <span>记录</span><span class="muted" style="word-break:break-all">${esc(ctl.last.dir || '')}</span></div>`;
    } else h += '<div class="muted">空闲</div>';
    $('#ctlStatus').innerHTML = h;
    const ev = (ctl.events || []).slice().reverse();
    $('#ctlEvents').innerHTML = ev.map((e) => `<div class="${EVC[e.kind] || ''}">${esc(e.t)} ${esc(e.text)}</div>`).join('');
    // 语音：中止、被接管、完成
    const key = ev.length ? ev[0].t + ev[0].text : '';
    if (lastEvKey !== null && key !== lastEvKey) {
      for (const e of ev) {
        if (e.t + e.text === lastEvKey) break;
        if (e.kind === 'abort' || e.kind === 'lost') Sound.say('中止。' + e.text, 2);
        else if (e.kind === 'takeover') Sound.say('已被接管', 1);
        else if (e.kind === 'done') Sound.say(e.text.split('，')[0]);
      }
    }
    lastEvKey = key;

    // 高亮当前积木
    const hl = run && run.stepId ? run.stepId : null;
    if (hl !== lastHL) { try { ws.highlightBlock(hl); } catch (e) { } lastHL = hl; }

    // 控制权、按钮
    $('#ctlOwner').innerHTML = mine ? '<span class="ok">本窗口有控制权</span>' : ctl.owner ? `<span class="warn">控制权在 ${esc(ctl.ownerAddr)}</span>` : '<span class="muted">没人有控制权</span>';
    $('#ctlLock').textContent = mine ? '释放控制权' : '取得控制权';
    const simOn = !!ctl.sim;
    $('#ctlSim').checked = simOn;
    const simLink = !!(chk && chk.sim);
    $('#simArm').style.display = $('#simDisarm').style.display = simOn ? '' : 'none';
    $('#simArm').disabled = !mine || !simLink || !v || v.armed || !!run;
    $('#simDisarm').disabled = !mine || !simLink || !v || !v.armed || !!run;
    $('#ctlSim').disabled = !mine || !!run;
    const onGround = v && (v.landed === 1 || (v.landed === 0 && chk && chk.alt < 0.15));
    const planOK = lastPlan && !(lastPlan.plan.errors || []).length && !compileErr;
    $('#ctlTakeoff').disabled = !(mine && !run && allOK && v && v.armed && onGround);
    $('#ctlTakeoff').textContent = `起飞 ${nf(ctl.cfg ? ctl.cfg.takeoffAlt : 0.6, 1)} m`;
    $('#ctlRun').disabled = !(mine && !run && allOK && v && v.armed && planOK);
    $('#ctlRun').title = onGround ? '在地面：先起飞到起飞高度，再运行程序' : '在空中：从现在的位置和机头方向开始运行';
    $('#ctlPause').disabled = !(mine && run && !run.ending && (run.phase === 'run' || run.phase === 'paused'));
    $('#ctlPause').textContent = run && run.phase === 'paused' ? '继续' : '暂停';
    $('#ctlStop').disabled = !(run && !run.ending);
    $('#ctlLand').disabled = !(v && v.armed);
    const why = !v ? '没有飞机' : !mine ? '先取得控制权' : run ? '' : !allOK ? '起飞前检查没通过' : !v.armed ? (simOn ? '先点“仿真解锁”' : '先用遥控器解锁') : !planOK ? '预演没通过' : '';
    $('#ctlWhy').textContent = why;

    // 设置表单（没在编辑时才刷新）
    if (ctl.cfg) {
      const k = JSON.stringify(ctl.cfg);
      if (k !== cfgShown && !$('#ctlCfg').contains(document.activeElement)) {
        cfgShown = k;
        const c = ctl.cfg;
        $('#cfBoxR').value = c.boxR; $('#cfMaxAlt').value = c.maxAlt; $('#cfMinAlt').value = c.minAlt; $('#cfVMax').value = c.vMax;
        $('#cfTkoAlt').value = c.takeoffAlt; $('#cfCellAbort').value = c.cellAbort; $('#cfCellStart').value = c.cellStart;
      }
    }
    $('#ctlCfg').querySelectorAll('input,button').forEach((el) => el.disabled = !mine || !!run);

    // 飞机位置变了要重新预演（没在跑的时候，每 2 秒）
    if (!run && Date.now() - lastPlanT > 2000) { lastPlanT = Date.now(); schedulePlan(); }
    $('#ctlTrackInfo').textContent = lastPlan ? `虚线：预演路线　圆：安全半径 ${nf(lastPlan.boxR, 1)} m` : '';
  }
  let lastPlanT = 0;

  let trk = null, pfd = null;
  function draw(v) {
    if (!trk) return;
    PFD.draw(pfd.ctx, v);
    const ctl = App.snap().ctl || {};
    const ov = {};
    if (lastPlan) {
      ov.path = lastPlan.plan.points.map((p) => [p.n, p.e]);
      ov.origin = lastPlan.origin; ov.boxR = lastPlan.boxR;
    }
    if (ctl.run) { ov.target = [ctl.run.cmdN, ctl.run.cmdE]; ov.origin = [ctl.run.origN, ctl.run.origE]; }
    Track.draw(trk, v, ov);
  }

  let shown = false;
  function onShow() {
    if (!shown) {
      shown = true;
      inject(); bindFiles(); bindButtons(); refreshProgList();
      trk = Track.setup($('#ctlTrackCv'));
      pfd = PFD.setup($('#ctlPfd'));
    }
    setTimeout(() => ws && Blockly.svgResize(ws), 0);
    const s = App.sel();
    if (s != null) api('POST', '/api/ctl/prepare', { sys: s }).catch(() => { });
    schedulePlan();
  }

  window.Ctl = { onShow, slow, draw, compile: () => ws && compile(ws), examples: EXAMPLES, ws: () => ws, clientId: () => clientId };
})();
