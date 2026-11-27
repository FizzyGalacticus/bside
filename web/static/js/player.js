// The unified player: one dock that plays Spotify, YouTube and Apple Music
// entries in sequence. Each service is a small adapter; add one to ADAPTERS
// to support a new provider (anything without an adapter falls back to a
// plain iframe of the submission's embedUrl).

import { h, icon, mount, fmtLength, providerTag, toast } from './ui.js';

const loaded = {};
function loadScript(src) {
  loaded[src] ??= new Promise((resolve, reject) => {
    const s = document.createElement('script');
    s.src = src;
    s.async = true;
    s.onerror = () => { delete loaded[src]; reject(new Error(`Couldn't load ${src}`)); };
    s.onload = resolve;
    document.head.append(s);
  });
  return loaded[src];
}

let spotifyApi;
function spotifyIframeApi() {
  spotifyApi ??= new Promise((resolve, reject) => {
    window.onSpotifyIframeApiReady = resolve;
    loadScript('https://open.spotify.com/embed/iframe-api/v1').catch(reject);
  });
  return spotifyApi;
}

let youtubeApi;
function youtubeIframeApi() {
  youtubeApi ??= new Promise((resolve, reject) => {
    if (window.YT?.Player) return resolve(window.YT);
    window.onYouTubeIframeAPIReady = () => resolve(window.YT);
    loadScript('https://www.youtube.com/iframe_api').catch(reject);
  });
  return youtubeApi;
}

/**
 * An adapter mounts a player into `frame` and calls `onEnded` when the track
 * finishes (if the service can tell us). It returns { destroy, detectsEnd }
 * plus pause() and resume() when the service lets us control playback.
 */
const ADAPTERS = {
  async spotify(frame, entry, { autoplay, onEnded, onPlaying }) {
    const IFrameAPI = await spotifyIframeApi();
    const target = h('div');
    frame.className = 'dock-frame';
    mount(frame, target);
    let controller;
    let started = false, ended = false, lastPos = 0;
    await new Promise((resolve) => {
      IFrameAPI.createController(target, { uri: `spotify:track:${entry.providerId}`, width: '100%', height: 152 }, (ctrl) => {
        controller = ctrl;
        ctrl.addListener('ready', () => { if (autoplay) ctrl.play(); resolve(); });
        ctrl.addListener('playback_update', (e) => {
          const { isPaused, position, duration } = e.data;
          onPlaying(!isPaused);
          if (!isPaused && position > 0) started = true;
          // Spotify reports the end either as position reaching duration, or
          // as a pause that snaps back to 0 right after being near the end.
          const atEnd = duration > 0 && position >= duration - 800;
          const snappedBack = isPaused && position === 0 && duration > 0 && lastPos >= duration - 2500;
          if (started && !ended && (atEnd || snappedBack)) {
            ended = true;
            onEnded();
          }
          lastPos = position;
        });
        setTimeout(resolve, 4000);
      });
    });
    return {
      destroy: () => controller?.destroy?.(),
      detectsEnd: true,
      pause: () => controller?.pause?.(),
      resume: () => controller?.resume?.(),
    };
  },

  async youtube(frame, entry, { autoplay, onEnded, onPlaying }) {
    const YT = await youtubeIframeApi();
    const target = h('div');
    frame.className = 'dock-frame video';
    mount(frame, target);
    const player = new YT.Player(target, {
      videoId: entry.providerId,
      width: '100%',
      height: '100%',
      playerVars: { autoplay: autoplay ? 1 : 0, playsinline: 1, rel: 0, modestbranding: 1 },
      events: {
        onReady: (e) => { if (autoplay) e.target.playVideo(); },
        onStateChange: (e) => {
          onPlaying(e.data === YT.PlayerState.PLAYING);
          if (e.data === YT.PlayerState.ENDED) onEnded();
        },
      },
    });
    return {
      destroy: () => player.destroy?.(),
      detectsEnd: true,
      pause: () => player.pauseVideo?.(),
      resume: () => player.playVideo?.(),
    };
  },

  // Apple's embed has no public playback events (that requires MusicKit JS
  // and a paid developer token), so we can't detect the end of a track.
  async applemusic(frame, entry) {
    frame.className = 'dock-frame';
    mount(frame, h('iframe', {
      src: entry.embedUrl,
      height: 175,
      allow: 'autoplay *; encrypted-media *; clipboard-write',
      sandbox: 'allow-forms allow-popups allow-same-origin allow-scripts allow-storage-access-by-user-activation allow-top-navigation-by-user-activation',
      title: `${entry.title} on Apple Music`,
      loading: 'lazy',
    }));
    return { destroy() {}, detectsEnd: false };
  },

  async generic(frame, entry) {
    frame.className = 'dock-frame';
    mount(frame, h('iframe', { src: entry.embedUrl, height: 200, allow: 'autoplay; encrypted-media', title: entry.title }));
    return { destroy() {}, detectsEnd: false };
  },
};

export class Player {
  constructor({ onChange } = {}) {
    this.queue = [];
    this.index = -1;
    this.autoNext = localStorage.getItem('bs:autoNext') !== '0';
    this.onChange = onChange;
    this.handle = null;
    this.timer = null;
    this.playing = false;
    this.listeners = new Set();
    this.el = this.render();
  }

  // subscribe calls fn whenever the current song or play state changes.
  subscribe(fn) {
    this.listeners.add(fn);
    fn(this);
    return () => this.listeners.delete(fn);
  }

  emit() {
    this.listeners.forEach((fn) => fn(this));
  }

  get canPause() { return !!this.handle?.pause; }

  // togglePause pauses or resumes the current song where the service allows
  // it; for players we can't control, it does nothing.
  togglePause() {
    if (!this.handle?.pause) return;
    if (this.playing) {
      this.handle.pause();
      this.setSpinning(false);
    } else {
      this.handle.resume();
      this.setSpinning(true);
    }
  }

  setQueue(entries) {
    const current = this.current;
    this.queue = entries;
    this.index = current ? entries.findIndex((e) => e.id === current.id) : -1;
    this.renderInfo();
  }

  get current() { return this.queue[this.index]; }

  async play(index, { autoplay = true } = {}) {
    if (index < 0 || index >= this.queue.length) return;
    this.stopTimer();
    this.handle?.destroy();
    this.handle = null;
    this.index = index;
    this.playing = false;
    this.renderInfo();
    this.onChange?.(this.current);
    const entry = this.current;
    const adapter = ADAPTERS[entry.provider] || ADAPTERS.generic;
    try {
      const handle = await adapter(this.frame, entry, {
        autoplay,
        onEnded: () => this.ended(entry),
        onPlaying: (p) => this.setSpinning(p),
      });
      if (this.current !== entry) return handle.destroy();
      this.handle = handle;
      this.renderHint(handle.detectsEnd);
      this.renderControls();
    } catch (e) {
      toast(`Couldn't load the ${entry.provider} player: ${e.message}`, 'error');
    }
  }

  ended(entry) {
    if (this.current !== entry) return;
    this.setSpinning(false);
    if (this.autoNext && this.index < this.queue.length - 1) this.play(this.index + 1);
  }

  next() { if (this.index < this.queue.length - 1) this.play(this.index + 1); }
  prev() { if (this.index > 0) this.play(this.index - 1); }

  stop() {
    this.stopTimer();
    this.handle?.destroy();
    this.handle = null;
    this.index = -1;
    this.setSpinning(false);
    mount(this.frame);
    this.renderInfo();
    this.onChange?.(null);
  }

  stopTimer() {
    clearInterval(this.timer);
    this.timer = null;
  }

  // For players that can't report the end of a track, count down the
  // track's length once the listener says it's playing.
  startCountdown() {
    const entry = this.current;
    if (!entry?.durationMs) return;
    this.stopTimer();
    let left = Math.ceil(entry.durationMs / 1000) + 2;
    this.setSpinning(true);
    const tick = () => {
      if (this.current !== entry) return this.stopTimer();
      left -= 1;
      this.countdownBtn.textContent = `Next in ${fmtLength(left * 1000)} (cancel)`;
      if (left <= 0) {
        this.stopTimer();
        this.ended(entry);
      }
    };
    tick();
    this.timer = setInterval(tick, 1000);
  }

  setSpinning(on) {
    this.playing = !!on;
    this.record.classList.toggle('spinning', this.playing);
    this.renderControls();
  }

  setCollapsed(on) {
    this.el.classList.toggle('collapsed', on);
    this.toggleBtn.textContent = on ? 'Show player' : 'Hide player';
    this.toggleBtn.setAttribute('aria-expanded', String(!on));
  }

  renderControls() {
    if (!this.pauseBtn) return;
    const e = this.current;
    // Spotify reports progress several times a second; only redraw on change.
    const key = `${e?.id}|${this.playing}|${this.canPause}`;
    if (key === this.lastControls) return;
    this.lastControls = key;
    this.pauseBtn.classList.toggle('hidden', !e || !this.canPause);
    mount(this.pauseBtn, icon(this.playing ? 'pause' : 'play'));
    const label = this.playing ? 'Pause' : 'Resume';
    this.pauseBtn.title = label;
    this.pauseBtn.setAttribute('aria-label', label);
    this.stopBtn.classList.toggle('hidden', !e);
    this.emit();
  }

  render() {
    this.record = h('div.record', h('div.label-art'));
    this.title = h('div.dock-title');
    this.meta = h('div.dock-artist');
    this.frame = h('div.dock-frame');
    this.hint = h('div.dock-hint.hidden');
    this.countdownBtn = h('button.btn.sm', {
      type: 'button',
      onclick: () => (this.timer ? (this.stopTimer(), this.renderHint(false)) : this.startCountdown()),
    });
    const autoNext = h('input', {
      type: 'checkbox', checked: this.autoNext,
      onchange: (e) => { this.autoNext = e.target.checked; localStorage.setItem('bs:autoNext', this.autoNext ? '1' : '0'); },
    });
    this.toggleBtn = h('button.btn.sm.ghost.collapse-btn', {
      type: 'button', 'aria-expanded': 'true',
      onclick: () => this.setCollapsed(!this.el.classList.contains('collapsed')),
    }, 'Hide player');
    this.pauseBtn = h('button.icon-btn.hidden', { type: 'button', onclick: () => this.togglePause() });
    this.stopBtn = h('button.icon-btn.hidden', { type: 'button', title: 'Stop', 'aria-label': 'Stop playing', onclick: () => this.stop() }, icon('stop'));
    this.controls = h('div.dock-controls',
      h('button.icon-btn', { type: 'button', title: 'Previous', 'aria-label': 'Previous song', onclick: () => this.prev() }, icon('prev')),
      this.pauseBtn,
      this.stopBtn,
      h('button.icon-btn', { type: 'button', title: 'Next', 'aria-label': 'Next song', onclick: () => this.next() }, icon('next')),
      h('label.check', { style: { margin: 0 } }, autoNext, h('span', 'Auto-play next')),
      h('span.spacer'),
    );
    this.empty = h('div.dock-empty', 'Press play on any song to start listening. The whole playlist plays here, whatever service it came from.');
    return h('aside.dock', { 'aria-label': 'Now playing' },
      h('div.dock-head', this.record, h('div', this.title, this.meta)),
      this.empty, this.frame, this.hint, this.controls);
  }

  renderInfo() {
    const e = this.current;
    this.empty.classList.toggle('hidden', !!e);
    this.controls.classList.toggle('hidden', !e && !this.queue.length);
    const art = this.record.querySelector('.label-art');
    mount(art, e?.artworkUrl ? h('img', { src: e.artworkUrl, alt: '' }) : null);
    this.title.textContent = e ? e.title : 'Nothing playing';
    mount(this.meta, e ? [e.artist || '', e.artist ? ' on ' : '', providerTag(e.provider)] : `${this.queue.length} songs in this round`);
    if (window.matchMedia('(max-width: 880px)').matches && !this.toggleBtn.isConnected) this.controls.append(this.toggleBtn);
    if (!e) this.hint.classList.add('hidden');
    this.renderControls();
  }

  renderHint(detectsEnd) {
    const e = this.current;
    if (detectsEnd || !e) {
      this.hint.classList.add('hidden');
      return;
    }
    this.hint.classList.remove('hidden');
    const parts = [`${e.provider === 'applemusic' ? 'Apple Music' : 'This player'} doesn't tell us when a song ends. `];
    if (e.durationMs) {
      this.countdownBtn.textContent = `I pressed play: go to the next song in ${fmtLength(e.durationMs)}`;
      mount(this.hint, parts, this.countdownBtn);
    } else {
      mount(this.hint, parts, 'Use Next when it finishes.');
    }
  }
}
