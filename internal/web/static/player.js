const PLAYER_STORAGE_KEY = "md_player_state";
const PLAYER_VOL_KEY = "md_player_volume_v1";
let playerState = { queue: [], index: 0, time: 0, playing: false, shuffle: false, repeat: "off" };
let playerVol = { level: 0.85, muted: false, replayGain: true };
try {
  const savedVol = JSON.parse(localStorage.getItem(PLAYER_VOL_KEY) || "{}");
  if (typeof savedVol.level === "number") playerVol.level = Math.max(0, Math.min(1, savedVol.level));
  if (typeof savedVol.muted === "boolean") playerVol.muted = savedVol.muted;
  if (typeof savedVol.replayGain === "boolean") playerVol.replayGain = savedVol.replayGain;
} catch (_) {}
let currentTrackGainDB = null;
let activeDeck = 0;
let preloadedIndex = -1;
let playerSeekOffsetSec = 0;

function savePlayerVol() {
  try { localStorage.setItem(PLAYER_VOL_KEY, JSON.stringify(playerVol)); } catch (_) {}
}

function parseReplayGainDB(raw) {
  if (!raw) return null;
  const m = String(raw).match(/[-+]?\d+(?:\.\d+)?/);
  if (!m) return null;
  const n = parseFloat(m[0]);
  return isFinite(n) ? n : null;
}

function applyPlayerVolume() {
  let vol = playerVol.muted ? 0 : playerVol.level;
  if (!playerVol.muted && playerVol.replayGain && currentTrackGainDB !== null) {
    const clampedDB = Math.max(-18, Math.min(6, currentTrackGainDB));
    vol = Math.max(0, Math.min(1, vol * Math.pow(10, clampedDB / 20)));
  }
  for (const id of ["audio-preview-a", "audio-preview-b"]) {
    const el = document.getElementById(id);
    if (el) el.volume = vol;
  }
  const slider = document.getElementById("player-volume");
  if (slider) slider.value = String(Math.round((playerVol.muted ? 0 : playerVol.level) * 100));
  const mBtn = document.getElementById("player-mute-btn");
  if (mBtn) mBtn.textContent = (playerVol.muted || playerVol.level === 0) ? "🔇" : (playerVol.level < 0.45 ? "🔉" : "🔊");
  const rgBtn = document.getElementById("player-rg-btn");
  if (rgBtn) {
    if (currentTrackGainDB !== null) {
      const sign = currentTrackGainDB > 0 ? "+" : "";
      rgBtn.style.display = "inline-block";
      rgBtn.textContent = (playerVol.replayGain ? "RG " : "RG Off ") + sign + currentTrackGainDB.toFixed(1) + " dB";
      rgBtn.className = playerVol.replayGain ? "badge badge-ok" : "badge";
    } else {
      rgBtn.style.display = "none";
    }
  }
}

function setPlayerVolume(pct) {
  const v = Math.max(0, Math.min(1, Number(pct) / 100));
  playerVol.level = v;
  if (v > 0 && playerVol.muted) playerVol.muted = false;
  applyPlayerVolume();
  savePlayerVol();
}

function togglePlayerMute() {
  playerVol.muted = !playerVol.muted;
  applyPlayerVolume();
  savePlayerVol();
}

function togglePlayerReplayGain() {
  playerVol.replayGain = !playerVol.replayGain;
  applyPlayerVolume();
  savePlayerVol();
}

function activeAudioEl() {
  return document.getElementById(activeDeck === 0 ? "audio-preview-a" : "audio-preview-b");
}

function standbyAudioEl() {
  return document.getElementById(activeDeck === 0 ? "audio-preview-b" : "audio-preview-a");
}

function fmtSec(sec) {
  if (!isFinite(sec) || sec < 0) return "0:00";
  const s = Math.floor(sec);
  return Math.floor(s / 60) + ":" + String(s % 60).padStart(2, "0");
}

function savePlayerState() {
  try {
    const el = activeAudioEl();
    if (el && playerState.queue.length) {
      playerState.time = el.currentTime || 0;
      playerState.playing = !el.paused;
    }
    localStorage.setItem(PLAYER_STORAGE_KEY, JSON.stringify(playerState));
  } catch (_) {}
}

function nextIndexForPlayback() {
  if (!playerState.queue.length) return -1;
  if (playerState.repeat === "one") return playerState.index;
  if (playerState.shuffle && playerState.queue.length > 1) {
    let pick = playerState.index;
    for (let i = 0; i < 6 && pick === playerState.index; i++) {
      pick = Math.floor(Math.random() * playerState.queue.length);
    }
    return pick;
  }
  if (playerState.index + 1 < playerState.queue.length) return playerState.index + 1;
  if (playerState.repeat === "all") return 0;
  return -1;
}

function preloadNextTrack() {
  const nextIdx = nextIndexForPlayback();
  if (nextIdx < 0 || nextIdx === preloadedIndex) return;
  const item = playerState.queue[nextIdx];
  const st = standbyAudioEl();
  if (!item || !st) return;
  preloadedIndex = nextIdx;
  if (item.coverUrl) {
    const img = new Image();
    img.decoding = "async";
    img.src = item.coverUrl;
  }
  if (st.getAttribute("src") !== item.url) {
    st.src = item.url;
    st.load();
  }
}

function highlightPlayingRow() {
  const cur = playerState.queue[playerState.index];
  for (const row of document.querySelectorAll("tr.track-row")) {
    const url = row.dataset.trackId ? ("/stream/track/" + encodeURIComponent(row.dataset.trackId)) : "";
    row.classList.toggle("is-playing", Boolean(cur && url && cur.url === url));
  }
}

function removeFromQueue(idx, ev) {
  if (ev) ev.stopPropagation();
  if (idx < 0 || idx >= playerState.queue.length) return;
  playerState.queue.splice(idx, 1);
  preloadedIndex = -1;
  if (!playerState.queue.length) {
    closeAudioPreview();
    return;
  }
  if (idx < playerState.index) {
    playerState.index--;
  } else if (idx === playerState.index) {
    if (playerState.index >= playerState.queue.length) playerState.index = 0;
    renderPlayerTrack(true, 0, false);
    return;
  }
  renderQueuePopover();
  savePlayerState();
}

function clearPlayerQueue() {
  closeAudioPreview();
}

function renderQueuePopover() {
  const pop = document.getElementById("player-queue-pop");
  if (!pop) return;
  if (!playerState.queue.length) { pop.innerHTML = "<div class='muted'>Queue is empty.</div>"; return; }
  let html = "<div style='display:flex;justify-content:space-between;align-items:center;margin-bottom:0.35rem;'><span class='muted' style='font-size:0.75rem;'>Up Next (" + playerState.queue.length + ")</span><button type='button' data-player-clear='1' style='min-height:0;padding:0.1rem 0.4rem;font-size:0.72rem;'>Clear</button></div>";
  playerState.queue.forEach((it, idx) => {
    const cls = idx === playerState.index ? "player-q-item active" : "player-q-item";
    html += "<div class='" + cls + "' data-player-jump='" + idx + "'><span style='min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;'>" + (idx + 1) + ". " + escHtml(it.title || "Track") + "</span><span style='display:inline-flex;align-items:center;gap:0.25rem;flex-shrink:0;'><span class='muted' style='max-width:90px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;'>" + escHtml(it.artist || "") + "</span>" +
      (idx > 0 ? "<button type='button' data-player-up='" + idx + "' title='Move up' style='min-height:0;padding:0 0.25rem;font-size:0.7rem;'>↑</button>" : "") +
      (idx + 1 < playerState.queue.length ? "<button type='button' data-player-down='" + idx + "' title='Move down' style='min-height:0;padding:0 0.25rem;font-size:0.7rem;'>↓</button>" : "") +
      "<button type='button' data-player-remove='" + idx + "' title='Remove' style='min-height:0;padding:0 0.3rem;font-size:0.7rem;'>✕</button></span></div>";
  });
  pop.innerHTML = html;
}

function updateModeButtons() {
  const sb = document.getElementById("player-shuffle-btn");
  const rb = document.getElementById("player-repeat-btn");
  if (sb) sb.classList.toggle("active", Boolean(playerState.shuffle));
  if (rb) {
    rb.classList.toggle("active", playerState.repeat !== "off");
    rb.textContent = playerState.repeat === "one" ? "🔂" : "🔁";
    rb.title = "Repeat: " + (playerState.repeat || "off");
  }
}

function syncPlayerMetaUI(item) {
  const cov = document.getElementById("player-cover-img");
  const ttl = document.getElementById("player-title-link");
  const art = document.getElementById("player-artist-link");
  const albSep = document.getElementById("player-album-sep");
  const alb = document.getElementById("player-album-link");
  const qEl = document.getElementById("audio-preview-queue");
  if (cov) {
    const wantSrc = item.coverUrl || FALLBACK_COVER;
    cov.onerror = () => { if (cov.src !== FALLBACK_COVER) cov.src = FALLBACK_COVER; };
    if (cov.getAttribute("src") !== wantSrc) cov.src = wantSrc;
  }
  if (ttl) {
    ttl.textContent = item.title || "Audio Preview";
    ttl.href = item.albumUrl || "#";
  }
  if (art) {
    const aName = (item.artist || "").trim();
    const aMbid = (item.artistMbid || "").trim();
    art.textContent = aName;
    art.dataset.artist = aName;
    art.dataset.mbid = aMbid;
    art.href = aMbid ? ("/artists/mbz/" + encodeURIComponent(aMbid)) : (aName ? ("/artists/local?name=" + encodeURIComponent(aName)) : "#");
    art.style.display = (aName || aMbid) ? "inline" : "none";
  }
  if (alb && albSep) {
    const albTitle = (item.album || "").trim();
    const showAlb = Boolean(albTitle || item.albumUrl);
    albSep.style.display = (item.artist && showAlb) ? "inline" : "none";
    alb.style.display = showAlb ? "inline" : "none";
    alb.textContent = albTitle || (item.albumUrl ? "Album" : "");
    alb.href = item.albumUrl || "#";
  }
  if (qEl) {
    qEl.textContent = playerState.queue.length > 1 ? (" · Track " + (playerState.index + 1) + " of " + playerState.queue.length) : "";
  }
  updateMediaSession(item);
}

function updatePlayerTitlePrefix(playing, item) {
  if (!window.__mdBaseTitle) window.__mdBaseTitle = document.title;
  if (playing && item) {
    const prefix = "▶ " + (item.title || "Track") + (item.artist ? (" — " + item.artist) : "") + " | ";
    window.__mdPlayingPrefix = prefix;
    document.title = prefix + window.__mdBaseTitle;
  } else {
    window.__mdPlayingPrefix = "";
    if (window.__mdBaseTitle) document.title = window.__mdBaseTitle;
  }
}

function updateMediaSession(item) {
  if (!("mediaSession" in navigator) || !item) return;
  try {
    navigator.mediaSession.metadata = new MediaMetadata({
      title: item.title || "Track",
      artist: item.artist || "",
      album: item.album || "",
      artwork: item.coverUrl ? [{ src: item.coverUrl, sizes: "512x512", type: "image/jpeg" }] : [],
    });
    navigator.mediaSession.setActionHandler("play", () => { if (typeof toggleAudioPlay === "function") toggleAudioPlay(); });
    navigator.mediaSession.setActionHandler("pause", () => { if (typeof toggleAudioPlay === "function") toggleAudioPlay(); });
    navigator.mediaSession.setActionHandler("previoustrack", () => prevAudioTrack());
    navigator.mediaSession.setActionHandler("nexttrack", () => nextAudioTrack(false));
    navigator.mediaSession.setActionHandler("seekto", (details) => {
      const el = activeAudioEl();
      if (el && details && typeof details.seekTime === "number") {
        el.currentTime = details.seekTime;
        updateMediaSessionPosition(el);
      }
    });
    updateMediaSessionPosition(activeAudioEl());
  } catch (_) {}
}

let lastMediaPosSync = 0;
function updateMediaSessionPosition(el) {
  if (!("mediaSession" in navigator) || typeof navigator.mediaSession.setPositionState !== "function") return;
  if (!el || !isFinite(el.duration) || el.duration <= 0) return;
  try {
    navigator.mediaSession.setPositionState({
      duration: el.duration,
      playbackRate: el.playbackRate || 1,
      position: Math.min(el.duration, Math.max(0, el.currentTime || 0)),
    });
  } catch (_) {}
}

function moveQueueItem(idx, delta, ev) {
  if (ev) ev.stopPropagation();
  const target = idx + delta;
  if (idx < 0 || target < 0 || idx >= playerState.queue.length || target >= playerState.queue.length) return;
  const tmp = playerState.queue[idx];
  playerState.queue[idx] = playerState.queue[target];
  playerState.queue[target] = tmp;
  if (playerState.index === idx) playerState.index = target;
  else if (playerState.index === target) playerState.index = idx;
  savePlayerState();
  renderQueuePopover();
  syncPlayerMetaUI(playerState.queue[playerState.index]);
}

function hydratePlayerTrackMeta(item) {
  let tid = item.trackId;
  if (!tid && item.url) {
    const m = String(item.url).match(/\/stream\/track\/(\d+)/);
    if (m) tid = m[1];
  }
  currentTrackGainDB = item.rgDb !== undefined ? parseReplayGainDB(item.rgDb) : null;
  applyPlayerVolume();
  if (!tid || item._rgLoaded) return;
  if (!window.__mdTrackInspectCache) window.__mdTrackInspectCache = {};
  if (window.__mdTrackInspectCache[tid]) {
    const info = window.__mdTrackInspectCache[tid];
    item._rgLoaded = true;
    item.rgDb = info.replaygain_db || "";
    if (!item.album && info.album) item.album = info.album;
    if (!item.albumUrl && info.album_url) item.albumUrl = info.album_url;
    if (!item.artist && info.artist) item.artist = info.artist;
    if (!item.coverUrl) item.coverUrl = info.release_mbid ? ("/covers/" + encodeURIComponent(info.release_mbid)) : ("/covers/track/" + encodeURIComponent(tid));
    const cur = playerState.queue[playerState.index];
    if (cur && cur.url === item.url) {
      currentTrackGainDB = parseReplayGainDB(item.rgDb);
      syncPlayerMetaUI(item);
      applyPlayerVolume();
    }
    return;
  }
  fetch("/tracks/" + encodeURIComponent(tid) + "/inspect")
    .then(async r => {
      if (!r.ok) {
        const msg = typeof mdExtractFetchError === "function" ? await mdExtractFetchError(r) : ("HTTP " + r.status);
        throw new Error(msg);
      }
      return r.json();
    })
    .then(info => {
      window.__mdTrackInspectCache[tid] = info;
      item._rgLoaded = true;
      item.rgDb = info.replaygain_db || "";
      if (!item.album && info.album) item.album = info.album;
      if (!item.albumUrl && info.album_url) item.albumUrl = info.album_url;
      if (!item.artist && info.artist) item.artist = info.artist;
      if (!item.coverUrl) item.coverUrl = info.release_mbid ? ("/covers/" + encodeURIComponent(info.release_mbid)) : ("/covers/track/" + encodeURIComponent(tid));
      const cur = playerState.queue[playerState.index];
      if (cur && cur.url === item.url) {
        currentTrackGainDB = parseReplayGainDB(item.rgDb);
        syncPlayerMetaUI(item);
        applyPlayerVolume();
      }
    }).catch(() => {});
}

function renderPlayerTrack(autoplay, startTime, usePreloaded) {
  const bar = document.getElementById("audio-preview-bar");
  const pBtn = document.getElementById("player-play-btn");
  if (!bar || !playerState.queue.length) return;
  if (playerState.index < 0) playerState.index = 0;
  if (playerState.index >= playerState.queue.length) playerState.index = playerState.queue.length - 1;
  const item = playerState.queue[playerState.index];

  if (usePreloaded && preloadedIndex === playerState.index) {
    const prev = activeAudioEl();
    if (prev) prev.pause();
    activeDeck = 1 - activeDeck;
  }
  preloadedIndex = -1;
  playerSeekOffsetSec = 0;
  const el = activeAudioEl();
  const st = standbyAudioEl();
  if (st) {
    st.pause();
    if (!usePreloaded) {
      st.removeAttribute("src");
      st.load();
    }
  }
  if (!el) return;

  syncPlayerMetaUI(item);
  hydratePlayerTrackMeta(item);
  if (el.getAttribute("src") !== item.url) {
    el.src = item.url;
  } else if (!startTime) {
    try { el.currentTime = 0; } catch (_) {}
  }
  document.body.classList.add("has-audio-preview");
  if (startTime && startTime > 0) {
    el.addEventListener("loadedmetadata", function onMeta() {
      el.removeEventListener("loadedmetadata", onMeta);
      try { el.currentTime = startTime; } catch (_) {}
    });
  }
  if (autoplay) {
    el.play().catch(() => {});
    if (pBtn) pBtn.textContent = "⏸";
  } else if (pBtn) {
    pBtn.textContent = el.paused ? "▶" : "⏸";
  }
  updateModeButtons();
  renderQueuePopover();
  highlightPlayingRow();
  applyAlbumTint();
  savePlayerState();
}

function toggleAudioPlay() {
  const el = activeAudioEl();
  const pBtn = document.getElementById("player-play-btn");
  if (!el) return;
  if (el.paused) { el.play().catch(() => {}); if (pBtn) pBtn.textContent = "⏸"; }
  else { el.pause(); if (pBtn) pBtn.textContent = "▶"; }
  savePlayerState();
}

function seekAudioToTime(targetSec) {
  const el = activeAudioEl();
  const item = playerState.queue[playerState.index];
  if (!el || !item) return;
  const dur = (isFinite(el.duration) && el.duration > 0) ? el.duration : (Number(item.durationSec) || 0);
  const clamped = Math.max(0, dur > 0 ? Math.min(dur, targetSec) : targetSec);
  const isSeekable = el.seekable && el.seekable.length > 0 && isFinite(el.duration) && el.seekable.end(el.seekable.length - 1) > 0;
  if (isSeekable) {
    el.currentTime = clamped;
    savePlayerState();
    return;
  }
  if (!item.url) return;
  const wasPaused = el.paused;
  playerSeekOffsetSec = clamped;
  el.src = item.url + (item.url.includes("?") ? "&" : "?") + "ss=" + clamped.toFixed(2);
  if (!wasPaused) el.play().catch(() => {});
  savePlayerState();
}

function seekAudioTo(pct) {
  const el = activeAudioEl();
  const item = playerState.queue[playerState.index];
  if (!el) return;
  const dur = (isFinite(el.duration) && el.duration > 0) ? el.duration : (item && Number(item.durationSec)) || 0;
  if (dur <= 0) return;
  seekAudioToTime((Number(pct) / 100) * dur);
}

function resetStandbyDeck() {
  preloadedIndex = -1;
  const st = standbyAudioEl();
  if (st) { st.pause(); st.removeAttribute("src"); st.load(); }
}

function toggleShuffle() {
  playerState.shuffle = !playerState.shuffle;
  resetStandbyDeck();
  updateModeButtons();
  savePlayerState();
}

function cycleRepeat() {
  const order = ["off", "all", "one"];
  const idx = order.indexOf(playerState.repeat || "off");
  playerState.repeat = order[(idx + 1) % order.length];
  resetStandbyDeck();
  updateModeButtons();
  savePlayerState();
}

function togglePlayerQueuePop() {
  const pop = document.getElementById("player-queue-pop");
  if (pop) { renderQueuePopover(); pop.classList.toggle("open"); }
}

function jumpToQueueIndex(idx) {
  if (idx < 0 || idx >= playerState.queue.length) return;
  playerState.index = idx;
  playerState.time = 0;
  renderPlayerTrack(true, 0, false);
}

function playAudioPreview(url, title, artist) {
  playerState = Object.assign({}, playerState, { queue: [{ url: url, title: title || "Audio Preview", artist: artist || "" }], index: 0, time: 0, playing: true });
  renderPlayerTrack(true, 0, false);
}

function playAudioQueue(items, startIdx) {
  if (!items || !items.length) return;
  const idx = (typeof startIdx === "number" && startIdx >= 0 && startIdx < items.length) ? startIdx : 0;
  playerState = Object.assign({}, playerState, { queue: items, index: idx, time: 0, playing: true });
  renderPlayerTrack(true, 0, false);
}

function collectScreenQueueForRow(targetRow) {
  const rows = Array.from(document.querySelectorAll("tr.track-row[data-track-id]")).filter(r => r.dataset.trackId && r.dataset.trackId !== "0" && (r.querySelector(".track-select") || r.querySelector("button[title='Play preview']")));
  const items = [];
  let startIdx = 0;
  const isLocalView = window.location.pathname.startsWith("/library") || window.location.pathname.startsWith("/artists/local") || window.location.pathname.startsWith("/albums/local/");
  rows.forEach((r) => {
    if (r === targetRow) startIdx = items.length;
    const tid = r.dataset.trackId;
    const mbid = (r.dataset.mbid || "").trim();
    const rgMbid = (r.dataset.rgMbid || r.dataset.ctxRgMbid || "").trim();
    const rowLocal = isLocalView || r.dataset.localView === "1";
    const fallbackAlb = rowLocal ? ("/albums/local/" + encodeURIComponent(tid)) : (rgMbid ? ("/release-groups/mbz/" + encodeURIComponent(rgMbid) + (mbid ? ("?release=" + encodeURIComponent(mbid)) : "")) : (mbid ? ("/releases/mbz/" + encodeURIComponent(mbid)) : ("/albums/local/" + encodeURIComponent(tid))));
    const albUrl = r.dataset.albumUrl || fallbackAlb;
    const covUrl = mbid ? ("/covers/" + encodeURIComponent(mbid)) : (tid ? ("/covers/track/" + encodeURIComponent(tid)) : "");
    items.push({
      trackId: tid,
      url: "/stream/track/" + encodeURIComponent(tid),
      title: r.dataset.title || ("Track #" + tid),
      artist: r.dataset.artist || "",
      album: r.dataset.album || "",
      albumUrl: albUrl,
      coverUrl: covUrl
    });
  });
  if (!items.length && targetRow?.dataset.trackId) {
    const tid = targetRow.dataset.trackId;
    const mbid = (targetRow.dataset.mbid || "").trim();
    const rgMbid = (targetRow.dataset.rgMbid || targetRow.dataset.ctxRgMbid || "").trim();
    const rowLocal = isLocalView || targetRow.dataset.localView === "1";
    const fallbackAlb = rowLocal ? ("/albums/local/" + encodeURIComponent(tid)) : (rgMbid ? ("/release-groups/mbz/" + encodeURIComponent(rgMbid) + (mbid ? ("?release=" + encodeURIComponent(mbid)) : "")) : (mbid ? ("/releases/mbz/" + encodeURIComponent(mbid)) : ("/albums/local/" + encodeURIComponent(tid))));
    const albUrl = targetRow.dataset.albumUrl || fallbackAlb;
    const covUrl = mbid ? ("/covers/" + encodeURIComponent(mbid)) : ("/covers/track/" + encodeURIComponent(tid));
    items.push({ trackId: tid, url: "/stream/track/" + encodeURIComponent(tid), title: targetRow.dataset.title || "Track", artist: targetRow.dataset.artist || "", album: targetRow.dataset.album || "", albumUrl: albUrl, coverUrl: covUrl });
  }
  return { items, startIdx };
}

function applyAlbumTint() {
  const img = document.getElementById("release-cover-img");
  const card = document.getElementById("release-hero-card");
  if (!img || !card) return;
  const run = () => {
    try {
      const c = document.createElement("canvas");
      c.width = 16; c.height = 16;
      const ctx = c.getContext("2d");
      ctx.drawImage(img, 0, 0, 16, 16);
      const data = ctx.getImageData(0, 0, 16, 16).data;
      let r = 0, g = 0, b = 0, cnt = 0;
      for (let i = 0; i < data.length; i += 4) {
        if (data[i + 3] < 128) continue;
        r += data[i]; g += data[i + 1]; b += data[i + 2]; cnt++;
      }
      if (cnt > 0) {
        r = Math.round(r / cnt); g = Math.round(g / cnt); b = Math.round(b / cnt);
        card.style.setProperty("--album-tint", `rgba(${r}, ${g}, ${b}, 0.16)`);
      }
    } catch (_) {}
  };
  if (img.complete && img.naturalWidth > 0) run();
  else img.addEventListener("load", run, { once: true });
}

function playFromRowButton(btn) {
  const row = btn.closest("tr.track-row");
  if (!row) return;
  const { items, startIdx } = collectScreenQueueForRow(row);
  if (items.length) playAudioQueue(items, startIdx);
}

function prevAudioTrack() {
  const el = activeAudioEl();
  if (el && el.currentTime > 3) { el.currentTime = 0; return; }
  if (playerState.index > 0) {
    playerState.index--;
    playerState.time = 0;
    renderPlayerTrack(true, 0, false);
  } else if (playerState.repeat === "all" && playerState.queue.length > 1) {
    playerState.index = playerState.queue.length - 1;
    playerState.time = 0;
    renderPlayerTrack(true, 0, false);
  }
}

function nextAudioTrack(autoAdvance) {
  const nextIdx = autoAdvance ? nextIndexForPlayback() : (playerState.index + 1 < playerState.queue.length ? playerState.index + 1 : (playerState.repeat === "all" ? 0 : -1));
  if (nextIdx >= 0 && nextIdx < playerState.queue.length) {
    const canGapless = autoAdvance && preloadedIndex === nextIdx;
    playerState.index = nextIdx;
    playerState.time = 0;
    renderPlayerTrack(true, 0, canGapless);
  }
}

function closeAudioPreview() {
  for (const id of ["audio-preview-a", "audio-preview-b"]) {
    const el = document.getElementById(id);
    if (el) { el.pause(); el.removeAttribute("src"); }
  }
  document.body.classList.remove("has-audio-preview");
  playerState = { queue: [], index: 0, time: 0, playing: false, shuffle: false, repeat: "off" };
  preloadedIndex = -1;
  highlightPlayingRow();
  try { localStorage.removeItem(PLAYER_STORAGE_KEY); } catch (_) {}
}

function playSelectedTracks() {
  const items = [];
  for (const cb of document.querySelectorAll(".track-select:checked")) {
    const row = cb.closest(".track-row");
    const id = cb.value;
    items.push({ url: "/stream/track/" + encodeURIComponent(id), title: row?.dataset.title || ("Track #" + id), artist: row?.dataset.artist || "" });
  }
  if (items.length) playAudioQueue(items, 0);
}

if (!window.__mdPlayerPagehideWired) {
  window.__mdPlayerPagehideWired = true;
  window.addEventListener("pagehide", () => { savePlayerState(); });
}

window.setPlayerVolume = setPlayerVolume;
window.togglePlayerMute = togglePlayerMute;
window.togglePlayerReplayGain = togglePlayerReplayGain;
window.toggleAudioPlay = toggleAudioPlay;
window.seekAudioTo = seekAudioTo;
window.toggleShuffle = toggleShuffle;
window.cycleRepeat = cycleRepeat;
window.togglePlayerQueuePop = togglePlayerQueuePop;
window.jumpToQueueIndex = jumpToQueueIndex;
window.playAudioPreview = playAudioPreview;
window.playAudioQueue = playAudioQueue;
window.playFromRowButton = playFromRowButton;
window.prevAudioTrack = prevAudioTrack;
window.nextAudioTrack = nextAudioTrack;
window.closeAudioPreview = closeAudioPreview;
window.playSelectedTracks = playSelectedTracks;

document.addEventListener("DOMContentLoaded", () => {
  const bindDeck = (deckIdx, id) => {
    const el = document.getElementById(id);
    if (!el) return;
    el.addEventListener("ended", () => { if (activeDeck === deckIdx) nextAudioTrack(true); });
    el.addEventListener("play", () => {
      if (activeDeck !== deckIdx) return;
      const b = document.getElementById("player-play-btn");
      if (b) b.textContent = "⏸";
      updatePlayerTitlePrefix(true, playerState.queue[playerState.index]);
      savePlayerState();
    });
    el.addEventListener("pause", () => {
      if (activeDeck !== deckIdx) return;
      const b = document.getElementById("player-play-btn");
      if (b) b.textContent = "▶";
      updatePlayerTitlePrefix(false, null);
      savePlayerState();
    });
    el.addEventListener("waiting", () => {
      if (activeDeck !== deckIdx) return;
      const b = document.getElementById("player-play-btn");
      if (b) b.textContent = "⏳";
    });
    el.addEventListener("loadstart", () => {
      if (activeDeck !== deckIdx) return;
      const b = document.getElementById("player-play-btn");
      if (b && !el.paused) b.textContent = "⏳";
    });
    el.addEventListener("playing", () => {
      if (activeDeck !== deckIdx) return;
      const b = document.getElementById("player-play-btn");
      if (b) b.textContent = "⏸";
    });
    el.addEventListener("stalled", () => {
      if (activeDeck !== deckIdx) return;
      const b = document.getElementById("player-play-btn");
      if (b) b.textContent = "⏳";
    });
    el.addEventListener("canplay", () => {
      if (activeDeck !== deckIdx) return;
      const b = document.getElementById("player-play-btn");
      if (b) b.textContent = el.paused ? "▶" : "⏸";
    });
    el.addEventListener("error", () => {
      if (activeDeck !== deckIdx) return;
      const b = document.getElementById("player-play-btn");
      if (b) {
        b.textContent = "⚠";
        b.title = "Audio playback failed (unsupported format or missing file)";
      }
      updatePlayerTitlePrefix(false, null);
      if (typeof showFlashToast === "function") showFlashToast("Audio preview failed to load.", true);
    });
    el.addEventListener("timeupdate", () => {
      if (activeDeck !== deckIdx) return;
      const item = playerState.queue[playerState.index];
      const curTime = playerSeekOffsetSec + (el.currentTime || 0);
      const dur = (isFinite(el.duration) && el.duration > 0) ? el.duration : (item && Number(item.durationSec)) || 0;
      const curEl = document.getElementById("player-cur-time");
      const durEl = document.getElementById("player-dur-time");
      const seekEl = document.getElementById("player-seek");
      if (curEl) curEl.textContent = fmtSec(curTime);
      if (durEl && dur > 0) durEl.textContent = fmtSec(dur);
      if (seekEl && dur > 0) {
        seekEl.value = String(Math.min(100, (curTime / dur) * 100));
        if (curTime / dur >= 0.75 || dur - curTime <= 15) preloadNextTrack();
        const now = Date.now();
        if (now - lastMediaPosSync >= 1000) {
          lastMediaPosSync = now;
          updateMediaSessionPosition(el);
        }
      }
    });
  };
  bindDeck(0, "audio-preview-a");
  bindDeck(1, "audio-preview-b");
  applyPlayerVolume();

  document.addEventListener("click", (e) => {
    const playerNavLink = e.target.closest("#player-title-link, #player-artist-link, #player-album-link");
    if (playerNavLink) {
      if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      e.preventDefault();
      const href = playerNavLink.getAttribute("href") || "";
      if (!href || href === "#") return;
      if (typeof window.mdNavigate === "function") {
        window.mdNavigate(href, false);
      } else {
        window.location.href = href;
      }
      return;
    }
    const upBtn = e.target.closest("[data-player-up]");
    if (upBtn) {
      moveQueueItem(Number(upBtn.dataset.playerUp), -1, e);
      return;
    }
    const downBtn = e.target.closest("[data-player-down]");
    if (downBtn) {
      moveQueueItem(Number(downBtn.dataset.playerDown), 1, e);
      return;
    }
    const rmQueueBtn = e.target.closest("[data-player-remove]");
    if (rmQueueBtn) {
      removeFromQueue(Number(rmQueueBtn.dataset.playerRemove), e);
      return;
    }
    const jumpEl = e.target.closest("[data-player-jump]");
    if (jumpEl) {
      jumpToQueueIndex(Number(jumpEl.dataset.playerJump));
      return;
    }
    if (e.target.closest("[data-player-clear]")) {
      clearPlayerQueue();
      return;
    }
    const playPreviewBtn = e.target.closest(".play-preview-btn[data-src]");
    if (playPreviewBtn) {
      playAudioQueue([{ url: playPreviewBtn.dataset.src, title: playPreviewBtn.dataset.title || "Track", artist: playPreviewBtn.dataset.artist || "" }], 0);
      return;
    }
    const row = e.target.closest("tr.track-row[data-track-id]");
    if (!row) return;
    if (e.altKey || e.metaKey || e.ctrlKey || e.shiftKey) return;
    if (e.target.closest("button, a, input, select, label, summary, .track-more, .col-check, form")) return;
    if (!row.querySelector(".track-select") && !row.querySelector("button[title='Play preview']")) return;
    const { items, startIdx } = collectScreenQueueForRow(row);
    if (items.length) playAudioQueue(items, startIdx);
  });

  document.addEventListener("keydown", (e) => {
    if (!document.body.classList.contains("has-audio-preview")) return;
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    if (document.querySelector(".modal-backdrop.open, [role='menu'].open, details.menu[open]")) return;
    const ae = document.activeElement;
    if (ae && (ae.tagName === "INPUT" || ae.tagName === "TEXTAREA" || ae.tagName === "SELECT" || ae.isContentEditable)) return;
    if (e.code === "Space") {
      const tag = ae ? ae.tagName : "";
      if (ae?.id !== "player-play-btn" && (tag === "BUTTON" || tag === "A" || tag === "SUMMARY")) return;
      e.preventDefault();
      toggleAudioPlay();
    } else if (e.key === "ArrowLeft") {
      e.preventDefault();
      const el = activeAudioEl();
      if (el) seekAudioToTime(playerSeekOffsetSec + (el.currentTime || 0) - 5);
    } else if (e.key === "ArrowRight") {
      e.preventDefault();
      const el = activeAudioEl();
      if (el) seekAudioToTime(playerSeekOffsetSec + (el.currentTime || 0) + 5);
    } else if (e.key === "n" || e.key === "N") {
      e.preventDefault();
      nextAudioTrack(false);
    } else if (e.key === "p" || e.key === "P") {
      e.preventDefault();
      prevAudioTrack();
    } else if (e.key === "m" || e.key === "M") {
      e.preventDefault();
      togglePlayerMute();
    }
  });

  setInterval(() => {
    if (document.visibilityState !== "visible") return;
    const el = activeAudioEl();
    if (el && !el.paused) savePlayerState();
  }, 2000);

  try {
    const raw = localStorage.getItem(PLAYER_STORAGE_KEY);
    if (raw) {
      const saved = JSON.parse(raw);
      const validQueue = saved && Array.isArray(saved.queue) ? saved.queue.filter(it => it && typeof it.url === "string" && it.url.trim() !== "") : [];
      const idx = Math.max(0, Math.min(Number(saved && saved.index) || 0, validQueue.length - 1));
      const curItem = validQueue[idx];
      if (curItem && (saved.playing || (Number(saved.time) || 0) > 0)) {
        playerState = Object.assign({}, saved, { queue: validQueue, index: idx });
        renderPlayerTrack(false, Number(saved.time) || 0, false);
      } else {
        localStorage.removeItem(PLAYER_STORAGE_KEY);
        document.body.classList.remove("has-audio-preview");
      }
    }
  } catch (_) {}
});
