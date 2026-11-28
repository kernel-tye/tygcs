// 声音提醒（仿 QGC 语音）：低电压、解锁/上锁、模式切换、飞控断开。
// 语音用浏览器自带的 speechSynthesis（Windows Edge 自带中文语音，不用联网）；没有中文语音就只响“滴”。
// 浏览器规定：页面被点过一次之后才允许出声，所以第一次要随便点一下页面。
// 阈值按单节电压、取 3 秒平均（电压在负载下会抖），存在浏览器 localStorage 里，头部可改。
(function () {
  const LS = window.localStorage;
  const cfg = {
    on: LS.getItem('snd_on') !== '0',
    warn: parseFloat(LS.getItem('snd_warn') || '3.3'),
    crit: parseFloat(LS.getItem('snd_crit') || '3.1'),
  };
  let ac = null, unlocked = false, zhVoice = null;
  function pickVoice() {
    const vs = window.speechSynthesis ? speechSynthesis.getVoices() : [];
    zhVoice = vs.find((v) => /zh[-_]CN/i.test(v.lang) && v.localService) || vs.find((v) => /^zh/i.test(v.lang)) || null;
  }
  if (window.speechSynthesis) { pickVoice(); speechSynthesis.onvoiceschanged = pickVoice; }
  document.addEventListener('pointerdown', () => {
    unlocked = true;
    if (!ac) { try { ac = new (window.AudioContext || window.webkitAudioContext)(); } catch (e) { /* 没有声卡 */ } }
    if (ac && ac.state === 'suspended') ac.resume();
  }, { capture: true });

  function beep(n, freq) {
    if (!cfg.on || !ac) return;
    for (let i = 0; i < n; i++) {
      const t = ac.currentTime + i * 0.22, o = ac.createOscillator(), g = ac.createGain();
      o.frequency.value = freq || 1800; o.type = 'square';
      g.gain.setValueAtTime(0.0001, t); g.gain.exponentialRampToValueAtTime(0.25, t + 0.01);
      g.gain.exponentialRampToValueAtTime(0.0001, t + 0.15);
      o.connect(g).connect(ac.destination); o.start(t); o.stop(t + 0.16);
    }
  }
  function say(text, beeps) {
    if (!cfg.on || !unlocked) return;
    if (beeps) beep(beeps);
    if (window.speechSynthesis && zhVoice) {
      const u = new SpeechSynthesisUtterance(text);
      u.voice = zhVoice; u.lang = zhVoice.lang; u.rate = 1.05;
      setTimeout(() => speechSynthesis.speak(u), beeps ? beeps * 220 : 0);
    } else if (!beeps) beep(1, 1200);
  }

  // ---- 监视 ----
  const volt = []; // [时间, 单节电压]
  let lvl = 0, lastSaid = 0, lastArmed = null, lastMode = null, lostSaid = false;
  function watch(v) {
    const now = Date.now();
    if (!v) return;
    if (v.hbAge > 3) { if (!lostSaid && lastArmed !== null) { say('飞控连接中断', 2); lostSaid = true; } return; }
    if (lostSaid) { say('飞控已重新连接'); lostSaid = false; }
    if (lastArmed !== null && v.armed !== lastArmed) say(v.armed ? '已解锁' : '已上锁');
    lastArmed = v.armed;
    const mode = (v.mode || '').split(' ')[0];
    if (lastMode !== null && mode !== lastMode) say(mode + '模式');
    lastMode = mode;
    // 电压：只在接了电池（> 5 V）且知道节数时判断
    const n = v.cells > 0 ? v.cells : 0;
    if (n && v.batV > 5) volt.push([now, v.batV / n]);
    while (volt.length && now - volt[0][0] > 3000) volt.shift();
    if (volt.length < 5 || now - volt[0][0] < 2500) return;
    const avg = volt.reduce((a, x) => a + x[1], 0) / volt.length;
    const nl = avg < cfg.crit ? 2 : avg < cfg.warn ? 1 : 0;
    const every = nl === 2 ? 10000 : 30000;
    if (nl > 0 && (nl > lvl || now - lastSaid > every)) {
      say(nl === 2 ? `电池电压严重过低，每节 ${avg.toFixed(1)} 伏，请降落` : `电池电压低，每节 ${avg.toFixed(1)} 伏`, nl === 2 ? 3 : 2);
      lastSaid = now;
    }
    lvl = nl;
  }

  function bindUI() {
    const b = document.getElementById('sndBtn'), w = document.getElementById('sndWarn'), c = document.getElementById('sndCrit');
    if (!b) return;
    const show = () => { b.textContent = cfg.on ? '🔊 声音' : '🔇 静音'; b.classList.toggle('primary', cfg.on); };
    show();
    b.onclick = () => { cfg.on = !cfg.on; LS.setItem('snd_on', cfg.on ? '1' : '0'); show(); if (cfg.on) { unlocked = true; say('声音提醒已打开', 1); } };
    w.value = cfg.warn; c.value = cfg.crit;
    w.onchange = () => { cfg.warn = parseFloat(w.value) || 3.3; LS.setItem('snd_warn', cfg.warn); };
    c.onchange = () => { cfg.crit = parseFloat(c.value) || 3.1; LS.setItem('snd_crit', cfg.crit); };
  }

  window.Sound = { watch, bindUI, say, cfg };
})();
