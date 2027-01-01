(p => {
  const denied = () => Promise.reject(new DOMException('Permission denied', 'NotAllowedError'));
  const legacy = (c, ok, bad) => { bad && bad(new DOMException('Permission denied', 'NotAllowedError')) };
  const media = window.MediaDevices && MediaDevices.prototype;
  window.open = () => null;
  for (const n of ['getUserMedia', 'webkitGetUserMedia']) if (n in Navigator.prototype) Navigator.prototype[n] = legacy;
  if (media) { media.getDisplayMedia = denied; media.getUserMedia = denied }
  const send = window.amSend;
  delete window.amSend;
  if (window.top !== window || !media || !send || window.__am) return;

  const worklets = `class Cap extends AudioWorkletProcessor{constructor(){super();this.b=new Int16Array(480);this.n=0;this.e=0;this.port.onmessage=m=>{if(m.data!==this.e){this.e=m.data;this.n=0}}}
process(i){if(!this.e)return true;const c=i[0],m=c&&c[0]?c[0].length:128;for(let k=0;k<m;k++){let v=0;if(c&&c.length){for(const x of c)v+=x[k];v/=c.length}
this.b[this.n++]=Math.max(-1,Math.min(1,v))*32767;if(this.n===480){this.port.postMessage({e:this.e,f:this.b.slice()});this.n=0}}return true}}
class Play extends AudioWorkletProcessor{constructor(){super();this.clear();this.port.onmessage=m=>{const f=m.data;if(!f){this.clear();return}
if(this.q.length>4&&f.every(x=>Math.abs(x)<60))return;this.q.push(f);if(this.q.length>15){this.q.shift();this.o=0}}}
clear(){this.q=[];this.o=0;this.go=false}
process(i,o){const d=o[0][0];if(!this.go){if(this.q.length<3)return true;this.go=true}
for(let k=0;k<d.length;k++){if(!this.q.length){this.go=false;break}d[k]=this.q[0][this.o++]/32768;if(this.o===480){this.o=0;this.q.shift()}}return true}}
registerProcessor('am-cap',Cap);registerProcessor('am-play',Play)`;

  let listen = 0, speak = 0, cap, play, dest, mix, asked = 0, last = performance.now(), expired = false;
  let alone = null, met = false;
  const mine = [], pcs = [], heard = new WeakSet(), keep = [];
  const ctx = new AudioContext({ sampleRate: 24000, latencyHint: 'interactive' });
  const ready = (async () => {
    await ctx.setSinkId({ type: 'none' });
    await ctx.audioWorklet.addModule(URL.createObjectURL(new Blob([worklets], { type: 'text/javascript' })));
    await ctx.resume();
    mix = ctx.createGain();
    cap = new AudioWorkletNode(ctx, 'am-cap', { numberOfOutputs: 1 });
    mix.connect(cap); cap.connect(ctx.destination);
    cap.port.onmessage = ({ data: { e, f } }) => {
      if (e !== listen) return;
      let s = '';
      for (const x of new Uint8Array(f.buffer)) s += String.fromCharCode(x);
      send(e + ':' + btoa(s));
    };
    play = new AudioWorkletNode(ctx, 'am-play', { numberOfInputs: 0, outputChannelCount: [1] });
    dest = ctx.createMediaStreamDestination(); dest.channelCount = 1; play.connect(dest);
  })();
  ready.catch(() => {});

  const hear = async t => {
    if (heard.has(t)) return;
    heard.add(t);
    await ready;
    const st = new MediaStream([t]), a = new Audio();
    a.muted = true; a.srcObject = st; a.play().catch(() => {});
    const src = ctx.createMediaStreamSource(st);
    src.connect(mix);
    keep.push(a);
    t.addEventListener('ended', () => { src.disconnect(); keep.splice(keep.indexOf(a), 1) });
  };
  const lost = pc => { if (pc.amUp) send('lost') };
  const PC = window.RTCPeerConnection;
  window.RTCPeerConnection = window.webkitRTCPeerConnection = class RTCPeerConnection extends PC {
    constructor(...a) {
      super(...a);
      pcs.push(this);
      this.addEventListener('track', e => { if (e.track.kind === 'audio') hear(e.track) });
      this.addEventListener('connectionstatechange', () => {
        if (this.connectionState === 'connected') this.amUp = true;
        else if (this.connectionState !== 'connecting') lost(this);
      });
    }
    close() { lost(this); this.amUp = false; super.close() }
  };

  media.getUserMedia = async c => {
    if (!c || !c.audio || c.video || expired) return denied();
    asked++;
    await ready;
    const t = dest.stream.getAudioTracks()[0].clone();
    mine.push(t);
    return new MediaStream([t]);
  };
  const devices = media.enumerateDevices;
  media.enumerateDevices = async function () {
    const mic = { deviceId: 'am-claude', groupId: 'am', kind: 'audioinput', label: 'Microphone', toJSON() { return this } };
    return [mic, ...(await devices.call(this)).filter(d => d.kind === 'audiooutput')];
  };
  const query = Permissions.prototype.query;
  Permissions.prototype.query = function (d) {
    if (d && d.name === 'microphone') return Promise.resolve(Object.assign(new EventTarget(), { name: d.name, state: 'granted', onchange: null }));
    return query.call(this, d);
  };

  const norm = s => (s || '').replace(/\s+/g, ' ').trim();
  const shown = e => !e.closest('[aria-hidden="true"]') && e.getClientRects().length > 0;
  const recording = new RegExp(p.recording, 'i'), count = new RegExp(p.count, 'g');
  const labels = e => [
    ...[...(e.labels || [])].map(l => l.textContent), e.getAttribute('aria-label'), e.getAttribute('placeholder'),
    ...(e.getAttribute('aria-labelledby') || '').split(/\s+/).filter(Boolean).map(i => document.getElementById(i)?.textContent)
  ].map(norm);
  const buttons = () => [...document.querySelectorAll('button,[role="button"]')].filter(shown);
  const button = text => buttons().filter(e =>
    (norm(e.textContent) === text || norm(e.getAttribute('aria-label')) === text) &&
    !recording.test([e.textContent, e.getAttribute('aria-label'), e.title].join(' ')));
  const only = l => l.length === 1 ? l[0] : null;
  const find = {
    name: () => only(fields(p.name)),
    password: () => only(fields(p.password)),
    consent: () => only([...document.querySelectorAll('input[type="checkbox"],[role="checkbox"]')]
      .filter(e => !e.closest('[aria-hidden="true"]') && labels(e).some(l => l.includes(p.consent)))),
    join: () => only(button(p.join)),
    leave: () => button(p.leave)[0]
  };
  const fields = text => [...document.querySelectorAll('input,textarea')].filter(e =>
    !['hidden', 'checkbox', 'radio', 'button', 'submit'].includes(e.type) && shown(e) && labels(e).some(l => l.includes(text)));
  const press = what => {
    const e = ['consent', 'join', 'leave'].includes(what) && find[what]();
    if (!e || e.disabled || e.getAttribute('aria-disabled') === 'true') return false;
    e.click();
    return true;
  };
  const ticked = () => { const e = find.consent(); return !!e && (e.checked === true || e.getAttribute('aria-checked') === 'true') };
  const people = () => {
    const n = new Set(buttons().flatMap(e => [e.getAttribute('aria-label') || '', e.textContent]).flatMap(s => [...s.matchAll(count)]).map(m => +m[1]));
    return n.size === 1 ? [...n][0] : -1;
  };
  const gates = (l, s) => {
    const ok = !l && !s || !expired;
    if (!ok) l = s = 0;
    if (l !== listen) { listen = l; cap && cap.port.postMessage(l) }
    if (s !== speak) { speak = s; play && play.port.postMessage(0) }
    return ok;
  };
  const linked = () => {
    const up = pcs.filter(c => c.amUp);
    return up.length > 0 && up.every(c => c.connectionState === 'connected');
  };
  const dropped = () => pcs.some(c => c.amUp && c.connectionState !== 'connected');
  const quit = () => { gates(0, 0); return press('leave') };
  let stopSlides = null;
  let stopCause = '';
  let dropCause = 'leave';
  const drop = () => { mine.forEach(t => t.stop()); pcs.forEach(c => c.close()); if (stopSlides) { stopCause = dropCause; stopSlides(); stopCause = '' } };

  const goodbye = () => { quit(); dropCause = 'expired'; expired = true; try { clearSpeakers() } catch {} setTimeout(drop, 500) };
  const spkOn = new Set(), spkPend = new Map(), spkAt = new Map();
  let spkSeen = false, spkNoneAt = 0, spkNoneSent = false, spkTick = 0, spkLater = 0;
  const spkDebounce = p.speakerDebounce > 0 ? p.speakerDebounce : 200;
  const spkGrace = p.speakerGrace > 0 ? p.speakerGrace : 2000;
  const spkKeep = 10000;
  const tileName = el => {
    const aria = norm(el.getAttribute('aria-label'));
    if (p.speakerSelf && aria.includes(p.speakerSelf)) return '';
    let name = '';
    if (p.speakerName) {
      const n = el.querySelector(p.speakerName);
      if (n) name = norm(n.textContent);
    }
    if (!name) name = aria;
    if (!name || (p.speakerSelf && name.includes(p.speakerSelf))) return '';
    return name.replace(/[\u0000-\u001f\u007f]/g, '').slice(0, 80).trim();
  };
  const clearSpeakers = () => {
    for (const tid of spkPend.values()) clearTimeout(tid);
    spkPend.clear();
    spkAt.clear();
    for (const nm of [...spkOn]) { spkOn.delete(nm); send('spk:-' + nm) }
  };
  const scanSpeakers = () => {
    if (!p.speakerTile || !p.speakerActive || expired) return;
    let tiles;
    try { tiles = [...document.querySelectorAll(p.speakerTile)] } catch { return }
    if (!tiles.length) {
      clearSpeakers();
      if (!spkSeen && !spkNoneSent && (people() >= 1 || linked())) {
        const now = performance.now();
        if (!spkNoneAt) spkNoneAt = now;
        else if (now - spkNoneAt >= spkGrace) { spkNoneSent = true; send('spk:none') }
      }
      return;
    }
    spkSeen = true;
    spkNoneAt = 0;
    const cur = new Set();
    for (const el of tiles) {
      if (!el.classList.contains(p.speakerActive)) continue;
      const nm = tileName(el);
      if (nm) cur.add(nm);
    }
    const now = performance.now();
    for (const nm of cur) {
      if (spkOn.has(nm)) {
        if (now - (spkAt.get(nm) || 0) >= spkKeep) {
          spkAt.set(nm, now);
          send('spk:+' + nm);
        }
      } else if (!spkPend.has(nm)) {
        spkPend.set(nm, setTimeout(() => {
          spkPend.delete(nm);
          if (!expired && !spkOn.has(nm)) { spkOn.add(nm); spkAt.set(nm, performance.now()); send('spk:+' + nm) }
        }, spkDebounce));
      }
    }
    for (const [nm, tid] of [...spkPend]) {
      if (!cur.has(nm)) { clearTimeout(tid); spkPend.delete(nm) }
    }
    for (const nm of [...spkOn]) {
      if (!cur.has(nm)) { spkOn.delete(nm); spkAt.delete(nm); send('spk:-' + nm) }
    }
  };
  const check = () => {
    const n = people(), now = performance.now();
    if (expired) return n;
    if (n >= 2) met = true;
    if (n === 1) {
      if (alone === null) alone = now + Math.max(0, (p.startAt || 0) - Date.now()) + (met ? p.alone : p.initialWait);
      if (now >= alone) { send('alone'); goodbye() }
    } else alone = null;
    return n;
  };

  setInterval(() => {
    if (!expired && performance.now() - last >= p.silence) goodbye();
    check();
    spkTick = (spkTick + 1) % 4;
    if (spkTick === 0 || (!spkSeen && !spkNoneSent)) scanSpeakers();
  }, 250);

  const frame = 1000 / 60;
  let looked = -frame, later = 0;
  const look = () => { later = 0; looked = performance.now(); check() };
  new MutationObserver(() => {
    const wait = looked + frame - performance.now();
    if (wait <= 0) { clearTimeout(later); look() } else if (!later) later = setTimeout(look, wait);
  }).observe(document, { subtree: true, childList: true, characterData: true, attributeFilter: ['aria-label'] });
  if (p.speakerTile && p.speakerActive) {
    send('spk:reset');
    new MutationObserver(() => {
      if (!spkLater) spkLater = setTimeout(() => { spkLater = 0; scanSpeakers() }, 50);
    }).observe(document, { subtree: true, childList: true, attributeFilter: ['class'] });
  }

  let slides = null;
  if (p.slides) {
    slides = (() => {
      'use strict';
      const N = {
        Generator: window.MediaStreamTrackGenerator,
        OffCanvas: window.OffscreenCanvas,
        VFrame: window.VideoFrame,
        Stream: window.MediaStream,
        Bitmap: window.createImageBitmap ? window.createImageBitmap.bind(window) : null,
        Blob: window.Blob,
        Atob: window.atob.bind(window),
        ParseJSON: JSON.parse.bind(JSON),
        Uint8ArrayFrom: Uint8Array.from.bind(Uint8Array),
        Event: window.Event,
        Set: window.Set,
        WeakSet: window.WeakSet,
        setInterval: window.setInterval.bind(window),
        clearInterval: window.clearInterval.bind(window),
        now: performance.now.bind(performance),
        Error: window.Error,
        setTimeout: window.setTimeout.bind(window),
        clearTimeout: window.clearTimeout.bind(window),
        MutationObserver: window.MutationObserver,
        Promise: window.Promise,
        SenderStats: window.RTCRtpSender && window.RTCRtpSender.prototype.getStats,
      };
      let slideCanvas = null, sg = null;
      let slideNo = 1, armedUntil = 0, slideStream = null, slideTrack = null, slideTimer = null;
      let slideWriter = null, slideTs = 0, blanking = false, pageSeq = 0, held = false, turnBase = -1, turnSent = false, running = null;
      let slideBitmap = null, slideLoadError = false, slideMark = null, slideDeck = 0;
      const slideTracks = new N.Set();
      const pumpBusy = new N.WeakSet();
      let grantedAt = 0, endedSinceGrant = false, lastEnd = null, wasAttached = false, seenAttached = false;
      let lastSentFrames = 0, lastSendAt = 0, lastSentBytes = 0;
      let lastPressAt = 0, grantedSincePress = false, lastAttachedAt = 0, lastRiseAt = 0;
      let writesOk = 0, writesFail = 0, lastWriteErr = '', lastConnState = '';
      let pendingEnd = null, pendingStopByPage = false, pendingStopAt = 0;
      const slideEvent = (code, extra) => { try { send('slides:' + JSON.stringify(Object.assign({ code }, extra || {}))) } catch {} };
      const markEnded = reason => { lastEnd = reason; endedSinceGrant = true; slideMark = null };
      const errName = err => String(err && err.name ? err.name : 'Error').slice(0, 40);
      const senderOf = () => {
        let best = null, bestScore = -1;
        for (const pc of pcs) {
          try {
            if (pc.signalingState === 'closed') continue;
            for (const s of pc.getSenders()) {
              if (!s.track || !slideTracks.has(s.track)) continue;
              const live = s.track.readyState !== 'ended';
              const connected = pc.connectionState === 'connected';
              const score = live ? (connected ? 3 : 2) : (connected ? 1 : 0);
              if (score > bestScore) { bestScore = score; best = { pc, sender: s } }
            }
          } catch {}
        }
        return best;
      };
      const attachedNow = () => { const a = senderOf(); return !!a && a.sender.track.readyState !== 'ended' };
      const anyVideoSender = () => pcs.some(pc => { try { return pc.signalingState !== 'closed' && pc.getSenders().some(x => x.track && x.track.kind === 'video') } catch { return false } });
      const connCount = () => pcs.filter(pc => { try { return pc.signalingState !== 'closed' && pc.getSenders().some(x => x.track && slideTracks.has(x.track)) } catch { return false } }).length;
      const resolvePendingStop = () => {
        if (!pendingStopByPage) return;
        if (N.now() - pendingStopAt < 200) return;
        pendingStopByPage = false;
        pendingStopAt = 0;
        const diag = pendingDiag;
        pendingDiag = null;
        if (stopCause) return;
        if (attachedNow()) { slideEvent('clone_stopped', { connections: connCount() }); return }
        sendStopDiag(diag);
        if (lastEnd !== 'stopped_by_page') { slideEvent('stopped_by_page', termExtra()); markEnded('stopped_by_page') }
      };
      const runningShare = () => {
        if (pendingStopByPage) return true;
        const nowMs = N.now();
        return attachedNow() || (grantedAt > 0 && !endedSinceGrant && (nowMs - grantedAt < 15000 || (lastAttachedAt >= grantedAt && nowMs - lastAttachedAt <= 10000)));
      };
      let diagAttachAt = 0, diagStopSent = false, diagProbe = null, shareNo = 0, pendingDiag = null;
      const diagMs = (from, to) => from > 0 && to >= from ? Math.round(to - from) : -1;
      const videoSenders = pc => pc.getSenders().filter(s => s.track && s.track.kind === 'video').length;
      const callerSpots = stack => {
        const frames = String(stack || '').split('\n').map(l => /^\s+at (?:.*\()?(.*?):(\d{1,9}):(\d{1,9})\)?$/.exec(l)).filter(Boolean);
        return frames.filter(f => f[1] !== frames[0][1]).slice(0, 4).map(f => f[2] + ':' + f[3]).join(',');
      };
      const liveRegions = () => [...document.querySelectorAll('[role="alert"],[role="status"]')];
      const watchGrant = () => {
        const share = shareNo;
        diagAttachAt = 0;
        diagStopSent = false;
        try {
          if (diagProbe) N.clearInterval(diagProbe);
          const until = N.now() + 2000;
          const probe = diagProbe = N.setInterval(() => {
            try { if (!diagAttachAt && attachedNow()) diagAttachAt = N.now() } catch {}
            if (diagAttachAt || N.now() >= until) N.clearInterval(probe);
          }, 20);
        } catch {}
        try {
          const before = new N.Set(liveRegions()), found = new N.Set();
          const scan = () => {
            try {
              const bar = toolbarEl();
              for (const e of liveRegions()) if (!before.has(e) && !(bar && bar.contains(e))) found.add(e);
            } catch {}
          };
          const watcher = new N.MutationObserver(scan);
          watcher.observe(document, { subtree: true, childList: true, attributeFilter: ['role'] });
          N.setTimeout(() => {
            try {
              scan();
              watcher.disconnect();
              for (const kind of ['alert', 'status']) {
                const count = [...found].filter(e => e.getAttribute('role') === kind).length;
                if (count) slideEvent('toast', { kind, count, share });
              }
            } catch {}
          }, 2000);
        } catch {}
      };
      const finalReading = (mine, share, at) => {
        let reading = null;
        const read = () => {
          if (reading || !mine) return;
          try { reading = N.Promise.resolve(mine.sender.getStats()).then(stats => ({ stats }), () => ({})) }
          catch { reading = N.Promise.resolve({}) }
        };
        const send = () => {
          let done = false, timer = 0;
          const gone = () => { try { return mine.pc.signalingState === 'closed' || !mine.pc.getSenders().includes(mine.sender) } catch { return true } };
          const report = (result, frames, bytes) => {
            if (done) return;
            done = true;
            N.clearTimeout(timer);
            let senders = -1;
            try { if (mine) senders = videoSenders(mine.pc) } catch {}
            slideEvent('stop_final', { result, frames, bytes, senders, share });
          };
          read();
          if (!mine) { N.Promise.resolve().then(() => report('gone', -1, -1)); return }
          timer = N.setTimeout(() => report('timeout', -1, -1), Math.max(0, 900 - (N.now() - at)));
          reading.then(({ stats }) => {
            let rtp = false, frames = 0, bytes = 0;
            try { stats.forEach(r => { if (r.type === 'outbound-rtp' && r.kind === 'video') { rtp = true; frames += r.framesSent || 0; bytes += r.bytesSent || 0 } }) }
            catch { report(gone() ? 'gone' : 'error', -1, -1); return }
            if (rtp) report('ok', frames, bytes);
            else report(gone() ? 'gone' : 'no_rtp', -1, -1);
          });
        };
        return { read, send };
      };
      const stopSample = t => {
        if (diagStopSent) return null;
        try {
          const at = N.now();
          let mine = null;
          try { mine = senderOf() } catch {}
          const read = (f, otherwise) => { try { return f() } catch { return otherwise } };
          const info = {
            stopAt: read(() => N.Error.prepareStackTrace === undefined ? callerSpots(new N.Error().stack) : '', ''),
            signaling: read(() => mine.pc.signalingState, 'other'),
            ice: read(() => mine.pc.iceConnectionState, 'other'),
            connection: read(() => mine.pc.connectionState, 'other'),
            senders: mine ? read(() => videoSenders(mine.pc), -1) : 0,
            grantAttachMs: diagMs(grantedAt, diagAttachAt),
            attachStopMs: diagMs(diagAttachAt, at),
            grantStopMs: diagMs(grantedAt, at),
            muted: read(() => t.muted === true, false),
            share: shareNo,
          };
          return { info, final: finalReading(mine, shareNo, at) };
        } catch { return null }
      };
      const sendStopDiag = diag => {
        if (!diag || (diagStopSent && diag.info.share === shareNo)) return;
        if (diag.info.share === shareNo) diagStopSent = true;
        try { slideEvent('stop_info', diag.info); diag.final.send() } catch {}
      };
      const registerTrack = t => {
        if (slideTracks.has(t)) return t;
        slideTracks.add(t);
        const origStop = t.stop.bind(t);
        t.stop = () => {
          if (!stopCause) {
            const diag = stopSample(t);
            const othersLive = [...slideTracks].some(x => x !== t && x.readyState !== 'ended');
            const mine = senderOf();
            const wasSending = !!mine && mine.sender.track === t;
            const othersSending = [...slideTracks].some(x => x !== t && x.readyState !== 'ended' && pcs.some(pc => { try { return pc.signalingState !== 'closed' && pc.getSenders().some(sd => sd.track === x) } catch { return false } }));
            if (!othersLive) { sendStopDiag(wasSending ? diag : pendingDiag || diag); pendingDiag = null; pendingStopByPage = false; if (lastEnd !== 'stopped_by_page') { slideEvent('stopped_by_page', termExtra()); markEnded('stopped_by_page') } }
            else if (wasSending && !othersSending) {
              if (!slideTimer) { sendStopDiag(diag); if (lastEnd !== 'stopped_by_page') { slideEvent('stopped_by_page', termExtra()); markEnded('stopped_by_page') } }
              else { pendingDiag = diag; if (diag) diag.final.read(); pendingStopByPage = true; pendingStopAt = N.now() }
            }
            else slideEvent('clone_stopped', { connections: connCount() });
          }
          t.__amStopLogged = true;
          origStop();
        };
        const origClone = t.clone.bind(t);
        t.clone = () => registerTrack(origClone());
        const origAC = t.applyConstraints.bind(t);
        t.applyConstraints = c => window.Promise.resolve(origAC(c)).catch(err => { slideEvent('constraints_failed', { name: errName(err) }); throw err });
        t.addEventListener('ended', () => {
          if (t.__amStopLogged || stopCause) return;
          if (wasAttached && lastEnd !== 'stopped_by_page' && lastEnd !== 'ended_other') {
            const othersLive = [...slideTracks].some(x => x !== t && x.readyState !== 'ended');
            if (othersLive && attachedNow()) slideEvent('clone_stopped', { connections: connCount() });
            else { slideEvent('ended_other', termExtra()); markEnded('ended_other') }
          }
        });
        t.addEventListener('mute', () => slideEvent('muted', {}));
        t.addEventListener('unmute', () => slideEvent('unmuted', {}));
        return t;
      };
      const collectStats = async () => {
        const a = senderOf();
        if (!a) return null;
        try {
          const stats = await N.SenderStats.call(a.sender);
          let frames = 0, bytes = 0, w = 0, h = 0;
          stats.forEach(r => { if (r.type === 'outbound-rtp' && r.kind === 'video') { frames += r.framesSent || 0; bytes += r.bytesSent || 0; w = Math.max(w, r.frameWidth || 0); h = Math.max(h, r.frameHeight || 0) } });
          return { frames, bytes, w, h };
        } catch { return null }
      };
      const ourFrames = async () => { const st = await collectStats(); return st ? st.frames : -1 };
      const within = (promise, end) => N.Promise.race([promise, new N.Promise(done => N.setTimeout(() => done(null), Math.max(0, end - N.now())))]);
      const writePage = async budget => {
        const gen = pageSeq, deadline = N.now() + Math.max(0, Math.min(budget, 1100));
        turnBase = -1;
        turnSent = false;
        const measured = await within(ourFrames(), Math.min(deadline, N.now() + 150));
        const base = measured === null ? -1 : measured;
        const writer = slideWriter;
        if (!writer) return { written: false, frames: -1 };
        while (pumpBusy.has(writer)) {
          if (N.now() >= deadline) return { written: false, frames: -1 };
          await within(running, deadline);
        }
        if (gen !== pageSeq || held || blanking || writer !== slideWriter) return { written: false, frames: -1 };
        if (await within(writeFrame(writer), deadline) !== true || gen !== pageSeq) return { written: false, frames: -1 };
        if (base < 0) return { written: true, frames: -1 };
        const look = N.now() + 250;
        while (N.now() < look) {
          await new N.Promise(done => N.setTimeout(done, 50));
          const now = await within(ourFrames(), look);
          if (now !== null && now > base) return { written: true, frames: now - base };
        }
        turnBase = base;
        return { written: true, frames: 0 };
      };
      const noteStats = (st, nowMs) => { if (st && st.frames > lastSentFrames) lastRiseAt = nowMs };
      const sendStats = async () => {
        const nowMs = N.now();
        if (nowMs - lastSendAt < 10000) return;
        lastSendAt = nowMs;
        const st = await collectStats();
        if (!st) return;
        noteStats(st, nowMs);
        const delta = Math.max(0, st.frames - lastSentFrames);
        const deltaBytes = Math.max(0, st.bytes - lastSentBytes);
        lastSentFrames = st.frames;
        lastSentBytes = st.bytes;
        slideEvent('sending', { frames: delta, bytes: deltaBytes, width: st.w, height: st.h, connections: connCount(), written: writesOk, writeFailures: writesFail, writeError: writesFail ? lastWriteErr : '', visible: document.visibilityState === 'visible' });
        writesOk = 0;
        writesFail = 0;
        lastWriteErr = '';
      };
      const confirmLost = () => {
        if (!pendingEnd || endedSinceGrant || attachedNow()) return;
        if (lastAttachedAt > 0 && N.now() - lastAttachedAt > 10000) { const reason = pendingEnd; pendingEnd = null; markEnded(reason); slideEvent('lost', Object.assign({ reason }, termExtra())) }
      };
      const computePhase = () => {
        if (pendingStopByPage) return 'unknown';
        confirmLost();
        const a = senderOf();
        const attached = !!a && a.sender.track.readyState !== 'ended';
        if (attached) { lastAttachedAt = N.now(); seenAttached = true }
        const connected = !!a && a.pc.connectionState === 'connected';
        const rising = lastRiseAt > 0 && N.now() - lastRiseAt <= 10000;
        if (attached && connected && rising) return 'sharing';
        if (slideTracks.size > 0 && [...slideTracks].every(t => t.readyState === 'ended')) return 'lost';
        if (!attached && (lastEnd === 'detached' || lastEnd === 'replaced' || lastEnd === 'stopped_by_page')) return 'lost';
        if (seenAttached && !attached && lastAttachedAt > 0 && N.now() - lastAttachedAt > 10000) return 'lost';
        if (endedSinceGrant) return 'idle';
        const startRef = grantedAt || lastPressAt;
        if (startRef && lastRiseAt === 0 && N.now() - startRef <= (grantedAt ? 30000 : 10000)) return 'starting';
        if (seenAttached || grantedAt) return 'unknown';
        return 'idle';
      };
      window.addEventListener('unhandledrejection', e => {
        if (grantedAt && !endedSinceGrant && N.now() - grantedAt < 15000) slideEvent('page_error', { name: errName(e.reason) });
      });
      const ensureCanvas = () => {
        if (!slideCanvas) {
          slideCanvas = new N.OffCanvas(1280, 720);
          sg = slideCanvas.getContext('2d');
        }
      };
      const drawSlide = () => {
        ensureCanvas();
        sg.fillStyle = '#ffffff';
        sg.fillRect(0, 0, 1280, 720);
        if (slideBitmap) {
          const scale = Math.min(1280 / slideBitmap.width, 720 / slideBitmap.height);
          const dw = Math.max(1, Math.round(slideBitmap.width * scale)), dh = Math.max(1, Math.round(slideBitmap.height * scale));
          sg.drawImage(slideBitmap, Math.round((1280 - dw) / 2), Math.round((720 - dh) / 2), dw, dh);
        }
        if (slideMark && slideMark.page !== slideNo) slideMark = null;
        if (slideMark) drawMark(slideMark);
      };
      const drawMark = m => {
        const left = Math.round(m.x * 1280), top = Math.round(m.y * 720);
        const width = Math.round((m.x + m.w) * 1280) - left, height = Math.round((m.y + m.h) * 720) - top;
        const stroke = Math.max(1, Math.min(6, Math.floor(Math.min(width, height) / 3)));
        sg.fillStyle = '#E5202B';
        sg.fillRect(left, top, width, stroke);
        sg.fillRect(left, top + height - stroke, width, stroke);
        sg.fillRect(left, top, stroke, height);
        sg.fillRect(left + width - stroke, top, stroke, height);
      };
      const writeFrame = writer => {
        pumpBusy.add(writer);
        return running = (async () => {
          let vf = null;
          try {
            vf = new N.VFrame(slideCanvas, { timestamp: slideTs, duration: 200000 });
            slideTs += 200000;
            await writer.write(vf);
            writesOk++;
            return true;
          } catch (err) { writesFail++; lastWriteErr = errName(err); return false } finally {
            if (vf) vf.close();
            pumpBusy.delete(writer);
          }
        })();
      };
      const pumpFrame = async () => {
        if (held || blanking || !slideWriter || pumpBusy.has(slideWriter) || !slideCanvas) return;
        await writeFrame(slideWriter);
      };
      const writeBlank = () => new N.Promise(done => {
        try {
          const writer = slideWriter;
          if (!writer || !sg) { done(); return }
          blanking = true;
          N.setTimeout(done, 300);
          sg.fillStyle = '#000000';
          sg.fillRect(0, 0, 1280, 720);
          const vf = new N.VFrame(slideCanvas, { timestamp: slideTs, duration: 200000 });
          slideTs += 200000;
          const close = () => { try { vf.close() } catch {} };
          writer.write(vf).then(() => { close(); N.setTimeout(done, 150) }, () => { close(); done() });
        } catch { done() }
      });
      const stopByUser = () => {
        stopCause = 'user';
        try { slideEvent('stopped_by_user', termExtra()); markEnded('stopped_by_user'); stopSlides() } finally { stopCause = ''; blanking = false }
        return true;
      };
      stopSlides = () => {
        if (slideTimer) { N.clearInterval(slideTimer); slideTimer = null }
        if (slideWriter) { const w = slideWriter; slideWriter = null; try { w.releaseLock() } catch {} }
        for (const t of [...slideTracks]) { try { t.stop() } catch {} try { t.dispatchEvent(new N.Event('ended')) } catch {} }
        slideTracks.clear();
        slideTrack = null;
        slideStream = null;
        slideTs = 0;
        held = false;
        turnBase = -1;
        turnSent = false;
        wasAttached = false;
        seenAttached = false;
        pendingEnd = null;
        pendingStopByPage = false;
        pendingStopAt = 0;
        pendingDiag = null;
        endedSinceGrant = true;
        lastSentFrames = 0;
        lastSentBytes = 0;
        lastRiseAt = 0;
        lastSendAt = 0;
        slideMark = null;
        if (sg) sg.clearRect(0, 0, 1280, 720);
      };
      const repaint = () => {
        if (blanking || !slideCanvas) return;
        drawSlide();
        void pumpFrame();
      };
      const registerOurClones = (before, c) => {
        const after = c.getTracks();
        before.forEach((t, i) => { if (slideTracks.has(t) && t.kind === 'video' && after[i] && after[i].kind === t.kind) registerTrack(after[i]) });
      };
      const wrapStreamClone = st => {
        if (!st || st.__amWrapped) return st;
        st.__amWrapped = true;
        const origClone = st.clone.bind(st);
        st.clone = () => { const before = st.getTracks(); const c = origClone(); wrapStreamClone(c); registerOurClones(before, c); return c };
        return st;
      };
      try {
        if (N.Stream && N.Stream.prototype && !N.Stream.prototype.__amCloneWrapped) {
          N.Stream.prototype.__amCloneWrapped = true;
          const origStreamClone = N.Stream.prototype.clone;
          N.Stream.prototype.clone = function () {
            const before = this.getTracks();
            const c = origStreamClone.call(this);
            if (before.some(t => slideTracks.has(t))) { wrapStreamClone(c); registerOurClones(before, c) }
            return c;
          };
        }
      } catch {}
      media.getDisplayMedia = async () => {
        if (expired) { slideEvent('asked', { result: 'refused', why: 'expired' }); return denied() }
        if (!armedUntil || N.now() > armedUntil) { slideEvent('asked', { result: 'refused', why: 'not_armed' }); return denied() }
        armedUntil = 0;
        if (typeof N.Generator === 'undefined') { slideEvent('asked', { result: 'refused', why: 'no_generator' }); return denied() }
        if (slideStream && [...slideTracks].every(t => t.readyState === 'ended')) { stopCause = 'cleanup'; stopSlides(); stopCause = '' }
        grantedAt = N.now();
        grantedSincePress = true;
        endedSinceGrant = false;
        seenAttached = false;
        lastEnd = null;
        slideMark = null;
        shareNo++;
        slideEvent('asked', { result: 'granted', share: shareNo });
        watchGrant();
        if (!slideStream) {
          slideTrack = registerTrack(new N.Generator({ kind: 'video' }));
          slideWriter = slideTrack.writable.getWriter();
          try { slideTrack.contentHint = 'detail' } catch {}
          slideStream = wrapStreamClone(new N.Stream([slideTrack]));
          drawSlide();
          void pumpFrame();
          slideTimer = N.setInterval(() => {
            resolvePendingStop();
            const cur = attachedNow();
            if (cur) { seenAttached = true; lastAttachedAt = N.now(); lastEnd = null; endedSinceGrant = false }
            const aNow = senderOf();
            if (aNow && aNow.pc.connectionState !== lastConnState) { lastConnState = aNow.pc.connectionState; slideEvent('conn', { state: lastConnState, connections: connCount() }) }
            if (!cur && (wasAttached || seenAttached) && grantedAt && !endedSinceGrant) {
              if (anyVideoSender()) { if (pendingEnd !== 'replaced') { slideEvent('replaced', termExtra()); pendingEnd = 'replaced' } }
              else if ([...slideTracks].some(t => t.readyState !== 'ended')) { if (pendingEnd !== 'detached') { slideEvent('detached', termExtra()); pendingEnd = 'detached' } }
            }
            if (!wasAttached && cur) { const reattached = pendingEnd !== null; pendingEnd = null; lastEnd = null; endedSinceGrant = false; slideEvent(reattached ? 'reattached' : 'attached', { connections: connCount() }) }
            confirmLost();
            wasAttached = cur;
            if (cur) void sendStats();
            if (slideStream && [...slideTracks].every(t => t.readyState === 'ended')) { stopCause = 'cleanup'; stopSlides(); stopCause = ''; return }
            if (!blanking) drawSlide();
            void pumpFrame();
          }, 200);
        }
        return slideStream;
      };
      const isRec = e => [e.getAttribute('aria-label'), e.textContent, e.title].some(v => recording.test(norm(v || '')));
      let pinnedControl = null, lastWasPageReset = false;
      const toolbarEl = () => [...document.querySelectorAll('[role="group"]')].find(g => g.getAttribute('aria-label') === p.controls) || null;
      const shareControls = () => {
        if (pinnedControl) {
          const e = pinnedControl;
          const lab = e.getAttribute('aria-label') || '';
          const group = toolbarEl();
          if (e.isConnected && shown(e) && group && group.contains(e) && !isRec(e) && (lab.trim() === p.share.trim() || (lab.trim().includes('分享') && lab.trim() !== p.leave.trim()))) return [e];
          pinnedControl = null;
        }
        const group = toolbarEl();
        if (!group) return [];
        return [...group.querySelectorAll('button')].filter(e => shown(e) && (e.getAttribute('aria-label') || '').trim() === p.share.trim() && !isRec(e));
      };
      const termExtra = () => {
        const c = shareControls();
        if (!c.length) return { connections: connCount(), controlExists: false, controlDisabled: false, controlPressed: false };
        const e = c[0];
        return { connections: connCount(), controlExists: true, controlDisabled: !!e.disabled || e.getAttribute('aria-disabled') === 'true', controlPressed: e.getAttribute('aria-pressed') === 'true' };
      };
      const sharePress = () => {
        if (runningShare()) return { ok: true, already: true, candidates: 0 };
        const controls = shareControls();
        if (!controls.length) return { ok: false, reason: 'not_found', buttons: [], candidates: 0 };
        if (controls.length > 1) return { ok: false, reason: 'not_unique', buttons: [], candidates: controls.length };
        const e = controls[0];
        if (e.disabled || e.getAttribute('aria-disabled') === 'true') return { ok: false, reason: 'disabled', buttons: [], candidates: 1 };
        const nowMs = N.now();
        if (!lastWasPageReset && lastPressAt && !grantedSincePress && nowMs - lastPressAt < 5000) return { ok: false, reason: 'wait', buttons: [], candidates: 1 };
        const pressedBefore = e.getAttribute('aria-pressed') === 'true';
        pinnedControl = e;
        armedUntil = nowMs + 10000;
        lastPressAt = nowMs;
        grantedSincePress = false;
        e.click();
        setTimeout(() => {
          if (expired) return;
          const c = shareControls()[0];
          slideEvent('after_press', {
            asked: grantedSincePress,
            controlExists: !!c,
            pressed: c ? c.getAttribute('aria-pressed') === 'true' : false,
            pressed_before: pressedBefore,
            toolbar_exists: !!toolbarEl(),
          });
        }, 1000);
        if (pressedBefore) { lastWasPageReset = true; lastPressAt = 0; armedUntil = 0; return { ok: false, reason: 'page_reset', buttons: [], candidates: 1 } }
        lastWasPageReset = false;
        return { ok: true, candidates: 1 };
      };
      return (cmd, token, label) => {
        if (token !== p.slidesToken || expired) return false;
        if (cmd === 'stop') { armedUntil = 0; return writeBlank().then(stopByUser) }
        if (cmd === 'written') return writePage(Number(label) || 0);
        if (cmd === 'invalidate') { pageSeq++; held = true; return true }
        if (cmd === 'share') return sharePress(label);
        if (cmd === 'mark') {
          let next = null;
          try { next = N.ParseJSON(label || ''); } catch { return false }
          if (!next) return false;
          if (!slideTimer || endedSinceGrant) return 'not_sharing';
          if (held || !slideBitmap || next.deck !== slideDeck || next.page !== slideNo) return 'page_changed';
          slideMark = next;
          repaint();
          return true;
        }
        if (cmd === 'clear_mark') { slideMark = null; repaint(); return true }
        if (cmd === 'buttons') return [];
        if (cmd === 'page') {
          let parsed = null;
          try { parsed = N.ParseJSON(label || ''); } catch { return false }
          if (!parsed || !N.Bitmap) return false;
          const bytes = N.Uint8ArrayFrom(N.Atob(parsed.b64 || ''), c => c.charCodeAt(0));
          const seq = ++pageSeq;
          return N.Bitmap(new N.Blob([bytes], { type: 'image/jpeg' })).then(bmp => {
            if (seq !== pageSeq) return false;
            slideBitmap = bmp;
            slideNo = parsed.n || slideNo;
            slideDeck = parsed.deck || 0;
            slideMark = parsed.mark || null;
            slideLoadError = false;
            held = false;
            drawSlide();
            return true;
          }).catch(() => { slideLoadError = true; return false });
        }
        if (cmd === 'state') return (async () => { const st = await collectStats(); noteStats(st, N.now()); if (turnBase >= 0 && st && st.frames > turnBase) turnSent = true; const phase = computePhase(); if (phase === 'idle' || phase === 'lost') slideMark = null; return { sharing: phase === 'sharing' || phase === 'unknown', phase, slide: slideNo, error: slideLoadError, ended: lastEnd, turn_sent: turnSent } })();
        return false;
      };
    })();
  }
  const api = {
    gates, press, ticked, quit, drop,
    push: (e, b) => {
      if (!speak || e !== speak || !play) return;
      const s = atob(b), u = new Uint8Array(s.length);
      for (let i = 0; i < s.length; i++) u[i] = s.charCodeAt(i);
      play.port.postMessage(new Int16Array(u.buffer));
    },
    focus: what => {
      const e = ['name', 'password'].includes(what) && find[what]();
      if (!e) return false;
      e.focus(); e.select();
      return document.activeElement === e;
    },
    length: what => { const e = find[what](); return e ? e.value.length : -1 },
    form: () => Object.fromEntries(['name', 'password', 'consent', 'join'].map(k => [k, !!find[k]()])),
    beat: () => {
      last = performance.now();
      const j = find.join(), n = check();
      return { people: n, met, alone: alone === null ? -1 : Math.max(0, Math.ceil(alone - performance.now())), linked: linked(), dropped: dropped(), asked, expired, form: !!find.password() && !!j && !j.disabled };
    }
  };
  if (slides) api.slides = slides;
  Object.defineProperty(window, '__am', { value: Object.freeze(api) });
})
