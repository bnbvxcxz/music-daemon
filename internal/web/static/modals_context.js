async function submitAlbumBatch(action, confirmAction) {
  const bar = document.getElementById("album-bulk-bar");
  const ids = (bar?.dataset.selectedIds || "").split(",").filter(Boolean);
  if (!ids.length) return;
  if (confirmAction) {
    const promptMsg = action === "organize"
      ? "Auto-organize (move/rename) writable files for " + ids.length + " selected album(s)?"
      : "Delete writable files for " + ids.length + " selected album(s)?";
    const ok = await window.mdConfirmDialog({ title: action === "organize" ? "Auto-Organize Albums" : "Delete Album Files", message: promptMsg, danger: action === "delete" });
    if (!ok) return;
  }
  const f = document.createElement("form");
  f.method = "post"; f.action = "/library/albums/batch";
  const act = document.createElement("input"); act.type = "hidden"; act.name = "action"; act.value = action; f.appendChild(act);
  const red = document.createElement("input"); red.type = "hidden"; red.name = "redirect"; red.value = window.location.pathname + window.location.search; f.appendChild(red);
  for (const id of ids) {
    const inp = document.createElement("input"); inp.type = "hidden"; inp.name = "album_ids"; inp.value = id; f.appendChild(inp);
  }
  window.mdSubmitBoostedForm(f);
}

function exportAlbumBatchM3U() {
  const ids = (document.getElementById("album-bulk-bar")?.dataset.selectedIds || "");
  if (ids) window.location.href = "/export/playlist.m3u?album_ids=" + encodeURIComponent(ids);
}

async function submitTrackBatch(action, confirmAction) {
  const bar = document.getElementById("track-bulk-bar");
  const ids = (bar?.dataset.selectedIds || "").split(",").filter(Boolean);
  if (!ids.length) return;
  if (confirmAction) {
    const promptMsg = action === "organize"
      ? "Auto-organize (move/rename) writable files for " + ids.length + " selected track(s)?"
      : "Delete writable files for " + ids.length + " selected track(s)?";
    const ok = await window.mdConfirmDialog({ title: action === "organize" ? "Auto-Organize Tracks" : "Delete Track Files", message: promptMsg, danger: action === "delete" });
    if (!ok) return;
  }
  const f = document.createElement("form");
  f.method = "post"; f.action = "/library/tracks/batch";
  const act = document.createElement("input"); act.type = "hidden"; act.name = "action"; act.value = action; f.appendChild(act);
  const red = document.createElement("input"); red.type = "hidden"; red.name = "redirect"; red.value = window.location.pathname + window.location.search; f.appendChild(red);
  for (const id of ids) {
    const inp = document.createElement("input"); inp.type = "hidden"; inp.name = "track_ids"; inp.value = id; f.appendChild(inp);
  }
  window.mdSubmitBoostedForm(f);
}

async function pushBatchToNavidrome(kind) {
  const bar = document.getElementById(kind === "album" ? "album-bulk-bar" : "track-bulk-bar");
  const ids = (bar?.dataset.selectedIds || "");
  if (!ids) return;
  const name = await window.mdConfirmDialog({
    title: "Push to Navidrome",
    message: "Navidrome playlist name:",
    defaultValue: "music-daemon " + new Date().toISOString().slice(0, 10),
    confirmLabel: "Push"
  });
  if (name === null) return;
  const f = document.createElement("form");
  f.method = "post"; f.action = "/library/push-playlist";
  const nm = document.createElement("input"); nm.type = "hidden"; nm.name = "name"; nm.value = name; f.appendChild(nm);
  const fld = document.createElement("input"); fld.type = "hidden"; fld.name = (kind === "album" ? "album_ids" : "track_ids"); fld.value = ids; f.appendChild(fld);
  const red = document.createElement("input"); red.type = "hidden"; red.name = "redirect"; red.value = window.location.pathname + window.location.search; f.appendChild(red);
  window.mdSubmitBoostedForm(f);
}

function exportTrackBatchM3U() {
  const ids = (document.getElementById("track-bulk-bar")?.dataset.selectedIds || "");
  if (ids) window.location.href = "/export/playlist.m3u?track_ids=" + encodeURIComponent(ids);
}

window.submitAlbumBatch = submitAlbumBatch;
window.exportAlbumBatchM3U = exportAlbumBatchM3U;
window.submitTrackBatch = submitTrackBatch;
window.pushBatchToNavidrome = pushBatchToNavidrome;
window.exportTrackBatchM3U = exportTrackBatchM3U;

document.addEventListener("DOMContentLoaded", () => {
  const ctxMenu = document.getElementById("album-ctx-menu");
  const positionCtxMenu = (x, y) => {
    if (!ctxMenu) return;
    ctxMenu.classList.remove("flip-left");
    ctxMenu.style.left = "0px";
    ctxMenu.style.top = "0px";
    ctxMenu.classList.add("open");
    const r = ctxMenu.getBoundingClientRect();
    const left = Math.max(8, Math.min(x, window.innerWidth - r.width - 8));
    const top = Math.max(8, Math.min(y, window.innerHeight - r.height - 8));
    ctxMenu.style.left = left + "px";
    ctxMenu.style.top = top + "px";
    const placed = ctxMenu.getBoundingClientRect();
    if (placed.right + 200 > window.innerWidth) {
      ctxMenu.classList.add("flip-left");
    }
  };
  const buildSubmenu = (parent, label) => {
    const wrap = document.createElement("div");
    wrap.className = "ctx-subwrap";
    const trigger = document.createElement("button");
    trigger.type = "button";
    trigger.style.display = "flex";
    trigger.style.justifyContent = "space-between";
    const lblSpan = document.createElement("span");
    lblSpan.textContent = label;
    const arrowSpan = document.createElement("span");
    arrowSpan.textContent = "▸";
    trigger.appendChild(lblSpan);
    trigger.appendChild(arrowSpan);
    trigger.addEventListener("click", (ev) => { ev.stopPropagation(); wrap.classList.toggle("open"); });
    const sub = document.createElement("div");
    sub.className = "ctx-submenu";
    wrap.appendChild(trigger);
    wrap.appendChild(sub);
    parent.appendChild(wrap);
    return sub;
  };
  const addCtxLink = (container, label, url) => {
    const a = document.createElement("a");
    a.href = url;
    a.textContent = label;
    if (/^https?:\/\//i.test(url)) {
      a.target = "_blank";
      a.rel = "noopener";
      a.addEventListener("click", () => closeCtx());
    } else if (url.startsWith("/") && !url.startsWith("/export/")) {
      a.addEventListener("click", (e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
        e.preventDefault();
        closeCtx();
        window.mdNavigate(url, false);
      });
    } else {
      a.addEventListener("click", () => closeCtx());
    }
    container.appendChild(a);
  };
  const addCtxBtn = (container, label, fn, danger) => {
    const btn = document.createElement("button");
    btn.type = "button";
    if (danger) btn.className = "danger";
    btn.textContent = label;
    btn.addEventListener("click", () => { closeCtx(); fn(); });
    container.appendChild(btn);
  };
  const addCtxPost = (container, label, action, danger, confirmMsg, hiddenFields) => {
    addCtxBtn(container, label, async () => {
      if (confirmMsg) {
        const ok = await window.mdConfirmDialog({ title: label, message: confirmMsg, danger: !!danger });
        if (!ok) return;
      }
      const f = document.createElement("form");
      f.method = "post";
      f.action = action;
      if (hiddenFields) {
        for (const [k, v] of Object.entries(hiddenFields)) {
          const inp = document.createElement("input");
          inp.type = "hidden"; inp.name = k; inp.value = v;
          f.appendChild(inp);
        }
      }
      window.mdSubmitBoostedForm(f);
    }, danger);
  };

  const isLocalPageView = (el) => {
    if (el && (el.dataset.localView === "1" || (el.closest && el.closest("[data-local-view='1']")))) return true;
    const p = window.location.pathname;
    if (p.startsWith("/library") || p.startsWith("/artists/local") || p.startsWith("/albums/local/")) return true;
    if (p === "/search") {
      const sp = new URLSearchParams(window.location.search).get("scope") || "local";
      return sp !== "remote" && sp !== "unified";
    }
    return false;
  };

  const openCtx = (card, x, y) => {
    if (!ctxMenu || !card) return;
    const localOnly = isLocalPageView(card);
    const href = card.dataset.href || "";
    const localHref = card.dataset.localHref || "";
    const title = card.dataset.title || "Album";
    const artist = card.dataset.artist || "";
    const artistMbid = card.dataset.artistMbid || "";
    const mbid = card.dataset.mbid || "";
    const rgMbid = card.dataset.ctxRgMbid || card.dataset.rgMbid || "";
    const trackId = card.dataset.trackId || "";
    const coverUrl = card.dataset.cover || "";
    const ro = card.dataset.ro === "true";
    const curLoc = window.location.pathname + window.location.search;

    ctxMenu.innerHTML = "";
    const hdr = document.createElement("div");
    hdr.className = "ctx-menu-title";
    hdr.textContent = title;
    ctxMenu.appendChild(hdr);

    if (trackId) {
      addCtxBtn(ctxMenu, "Play Preview", () => playAudioPreview("/stream/track/" + encodeURIComponent(trackId), title));
    }
    if (localOnly) {
      const localAlbumTarget = localHref || href || (trackId ? ("/albums/local/" + encodeURIComponent(trackId)) : "");
      if (localAlbumTarget) addCtxLink(ctxMenu, "Open Album", localAlbumTarget);
      if (artistMbid) {
        addCtxLink(ctxMenu, "Open Artist", "/artists/mbz/" + encodeURIComponent(artistMbid));
      } else if (artist) {
        const primaryArtist = artist.split(/\s*(?:,|;|\/|&|\bfeat\.?\b|\bft\.?\b|\bfeaturing\b)\s*/i)[0].trim() || artist;
        addCtxLink(ctxMenu, "Open Artist", "/artists/local?name=" + encodeURIComponent(primaryArtist));
      }
    } else {
      if (href) {
        addCtxLink(ctxMenu, rgMbid && !mbid ? "Open Release Group" : "Open Album", href);
      } else if (rgMbid) {
        addCtxLink(ctxMenu, "Open Release Group", "/release-groups/mbz/" + encodeURIComponent(rgMbid));
      }
      if (localHref && localHref !== href) {
        addCtxLink(ctxMenu, "Open Local Album", localHref);
      }
      if (artistMbid) {
        addCtxLink(ctxMenu, "Open Artist", "/artists/mbz/" + encodeURIComponent(artistMbid));
      } else if (artist) {
        addCtxLink(ctxMenu, "Open Artist", "/artists/local?name=" + encodeURIComponent(artist));
      }
    }
    if (trackId) {
      addCtxBtn(ctxMenu, "Play Album", () => {
        if (typeof playAudioQueue !== "function") return;
        const albumUrl = localOnly ? (localHref || href || ("/albums/local/" + encodeURIComponent(trackId))) : (href || "");
        const apiUrl = (!localOnly && mbid) ? ("/api/releases/mbz/" + encodeURIComponent(mbid) + "/tracks") : ("/api/albums/local/" + encodeURIComponent(trackId) + "/tracks");
        fetch(apiUrl, { credentials: "same-origin" })
          .then(r => r.ok ? r.json() : null)
          .then(data => {
            const list = (data && Array.isArray(data.tracks) && data.tracks.length)
              ? data.tracks.map(t => ({ trackId: String(t.id), url: "/stream/track/" + encodeURIComponent(t.id), title: t.title || title, artist: t.artist || artist, album: title, albumUrl: albumUrl, coverUrl: coverUrl }))
              : [{ trackId: trackId, url: "/stream/track/" + encodeURIComponent(trackId), title: title, artist: artist, album: title, albumUrl: albumUrl, coverUrl: coverUrl }];
            playAudioQueue(list, 0);
          })
          .catch(() => {
            playAudioQueue([{ trackId: trackId, url: "/stream/track/" + encodeURIComponent(trackId), title: title, artist: artist, album: title, albumUrl: albumUrl, coverUrl: coverUrl }], 0);
          });
      });
      addCtxBtn(ctxMenu, card.classList.contains("selected") ? "Deselect" : "Select", () => {
        card.classList.toggle("selected");
        window.syncAlbumSelection();
      });
    }
    const sub = buildSubmenu(ctxMenu, "Manage");
    const coverAction = (localOnly || !mbid) ? (trackId ? ("/albums/local/" + encodeURIComponent(trackId) + "/cover") : "") : ("/releases/mbz/" + encodeURIComponent(mbid) + "/cover");
    if (!ro && coverAction) {
      addCtxBtn(sub, "Change Artwork", () => openCoverModal(coverAction, coverUrl, localOnly ? "" : mbid, trackId, title));
    }
    if (!ro && (mbid || trackId)) {
      const tagAction = (localOnly || !mbid) ? ("/albums/local/" + encodeURIComponent(trackId) + "/tags") : ("/releases/mbz/" + encodeURIComponent(mbid) + "/tags");
      addCtxBtn(sub, "Edit Tags", () => openEditAlbumModal({ action: tagAction, mbid: localOnly ? "" : mbid, trackId: trackId, title: title, artist: artist }));
    }
    if (!ro && (mbid || trackId)) {
      addCtxBtn(sub, "Replace / Upgrade Album...", () => openReplaceAlbumModal(localOnly ? "" : mbid, trackId, title, artist));
    }
    if (!localOnly && mbid) {
      addCtxPost(sub, "Sync MusicBrainz", "/releases/mbz/" + encodeURIComponent(mbid) + "/refresh", false, "", { redirect: curLoc });
      addCtxPost(sub, "Grab Missing", "/wanted", false, "", { kind: "release", mbid: mbid, artist_name: artist, title: title, mode: "grab_now", redirect: curLoc });
      if (!ro) {
        addCtxPost(sub, "Backfill Lyrics", "/releases/mbz/" + encodeURIComponent(mbid) + "/lyrics", false, "", { redirect: curLoc });
      }
      addCtxLink(sub, "Export M3U", "/export/playlist.m3u?release_mbid=" + encodeURIComponent(mbid));
    } else if (rgMbid) {
      addCtxPost(sub, "Add to Library / Grab Release", "/wanted", false, "", { kind: "release_group", mbid: rgMbid, artist_name: artist, title: title, mode: "grab_now", redirect: curLoc });
      addCtxPost(sub, "Monitor Missing", "/wanted", false, "", { kind: "release_group", mbid: rgMbid, artist_name: artist, title: title, mode: "monitor_missing", redirect: curLoc });
    } else if (trackId) {
      addCtxLink(sub, "Export M3U", "/export/playlist.m3u?track_id=" + encodeURIComponent(trackId));
    }
    if (!localOnly && mbid && !ro) {
      const div = document.createElement("div"); div.className = "ctx-divider"; ctxMenu.appendChild(div);
      addCtxPost(ctxMenu, "Delete Album Files...", "/releases/mbz/" + encodeURIComponent(mbid) + "/delete", true, "Delete writable files for \"" + title + "\"?", { redirect: curLoc });
    } else if (trackId && !ro) {
      const div = document.createElement("div"); div.className = "ctx-divider"; ctxMenu.appendChild(div);
      const deleteRedirect = /^\/albums\/local\/\d+/.test(curLoc) ? "/library?tab=albums" : curLoc;
      addCtxPost(ctxMenu, "Delete Album Files...", "/library/albums/batch", true, "Delete writable files for \"" + title + "\"?", { action: "delete", album_ids: trackId, redirect: deleteRedirect });
    }
    positionCtxMenu(x, y);
  };

  const openTrackCtx = (row, x, y) => {
    if (!ctxMenu || !row) return;
    const tid = row.dataset.trackId || "";
    const title = row.dataset.title || "Track";
    const artist = row.dataset.artist || "";
    const artistMbid = row.dataset.artistMbid || "";
    const mbid = row.dataset.mbid || "";
    const recMbid = row.dataset.recMbid || "";
    const ro = row.dataset.ro === "true";
    const curLoc = window.location.pathname + window.location.search;
    ctxMenu.innerHTML = "";
    const hdr = document.createElement("div");
    hdr.className = "ctx-menu-title";
    hdr.textContent = title;
    ctxMenu.appendChild(hdr);

    if (tid) {
      addCtxBtn(ctxMenu, "Play Preview", () => playAudioPreview("/stream/track/" + encodeURIComponent(tid), title));
      addCtxLink(ctxMenu, "Download Track", "/export/track/" + encodeURIComponent(tid));
    } else if (recMbid) {
      addCtxPost(ctxMenu, "Grab Track", "/wanted", false, "", { kind: "recording", mbid: recMbid, artist_name: artist, title: title, redirect: curLoc });
    }
    const localOnly = isLocalPageView(row);
    const rgMbid = (row.dataset.ctxRgMbid || row.dataset.rgMbid || "").trim();
    const explicitAlbumUrl = (row.dataset.albumUrl || "").trim();
    if (localOnly && tid) {
      addCtxLink(ctxMenu, "Open Album", explicitAlbumUrl || ("/albums/local/" + encodeURIComponent(tid)));
      if (artistMbid) addCtxLink(ctxMenu, "Open Artist", "/artists/mbz/" + encodeURIComponent(artistMbid));
      else if (artist) addCtxLink(ctxMenu, "Open Artist", "/artists/local?name=" + encodeURIComponent(artist));
    } else {
      if (rgMbid && mbid) addCtxLink(ctxMenu, "Open Album", "/release-groups/mbz/" + encodeURIComponent(rgMbid) + "?release=" + encodeURIComponent(mbid));
      else if (rgMbid) addCtxLink(ctxMenu, "Open Album", "/release-groups/mbz/" + encodeURIComponent(rgMbid));
      else if (mbid) addCtxLink(ctxMenu, "Open Album", "/releases/mbz/" + encodeURIComponent(mbid));
      else if (tid) addCtxLink(ctxMenu, "Open Album", explicitAlbumUrl || ("/albums/local/" + encodeURIComponent(tid)));
      if (artistMbid) addCtxLink(ctxMenu, "Open Artist", "/artists/mbz/" + encodeURIComponent(artistMbid));
      else if (artist) addCtxLink(ctxMenu, "Open Artist", "/artists/local?name=" + encodeURIComponent(artist));
    }
    if (recMbid) addCtxLink(ctxMenu, "Open Recording on MusicBrainz ↗", "https://musicbrainz.org/recording/" + encodeURIComponent(recMbid));

    if (tid) {
      const sub = buildSubmenu(ctxMenu, "Manage");
      const coverAction = mbid ? ("/releases/mbz/" + encodeURIComponent(mbid) + "/cover") : ("/albums/local/" + encodeURIComponent(tid) + "/cover");
      const coverSrc = mbid ? ("/covers/" + encodeURIComponent(mbid)) : ("/covers/track/" + encodeURIComponent(tid));
      if (!ro) {
        addCtxBtn(sub, "Change Artwork", () => openCoverModal(coverAction, coverSrc, mbid, tid, title));
        addCtxBtn(sub, "Edit Tags / Match", () => openEditTrackModal(tid));
        addCtxBtn(sub, "Replace Track File...", () => openReplaceTrackModal(tid, title));
      }
      const cutoffLocked = row.dataset.ignoreCutoff === "1" || row.dataset.ignoreCutoff === "true";
      const mbIgnored = row.dataset.ignoreMb === "1" || row.dataset.ignoreMb === "true";
      addCtxPost(sub, cutoffLocked ? "Unlock Cutoff (Allow Upgrades)" : "Lock Cutoff (Keep As-Is)", "/tracks/" + encodeURIComponent(tid) + "/toggle-cutoff-lock", false, "", { redirect: curLoc });
      addCtxPost(sub, mbIgnored ? "Enable MB Matching" : "Ignore MB Matching", "/tracks/" + encodeURIComponent(tid) + "/toggle-ignore-mb", false, "", { redirect: curLoc });
      addCtxBtn(sub, "Inspect File Info", () => openInspectModal(tid));
      addCtxBtn(sub, "Check Transcode / Spectrogram", () => openTranscodeModal(tid, title));
      if (mbid && !ro) {
        addCtxPost(sub, "Backfill Lyrics", "/releases/mbz/" + encodeURIComponent(mbid) + "/lyrics", false, "", { redirect: curLoc });
      }
      addCtxLink(sub, "Export M3U", "/export/playlist.m3u?track_id=" + encodeURIComponent(tid));
      if (!ro) {
        const div = document.createElement("div"); div.className = "ctx-divider"; ctxMenu.appendChild(div);
        addCtxPost(ctxMenu, "Delete Track File...", "/tracks/" + encodeURIComponent(tid) + "/delete", true, "Delete track file \"" + title + "\"?", { redirect: curLoc });
      }
    }
    positionCtxMenu(x, y);
  };

  const openArtistCtx = (el, x, y) => {
    if (!ctxMenu || !el) return;
    const name = el.dataset.ctxArtist || el.dataset.artist || el.dataset.title || "Artist";
    const mbid = el.dataset.ctxArtistMbid || el.dataset.artistMbid || el.dataset.mbid || "";
    const href = el.dataset.href || (mbid ? ("/artists/mbz/" + encodeURIComponent(mbid)) : ("/artists/local?name=" + encodeURIComponent(name)));
    const curLoc = window.location.pathname + window.location.search;
    ctxMenu.innerHTML = "";
    const hdr = document.createElement("div");
    hdr.className = "ctx-menu-title";
    hdr.textContent = name;
    ctxMenu.appendChild(hdr);
    addCtxLink(ctxMenu, "Open Artist Profile", href);
    if (mbid) {
      addCtxLink(ctxMenu, "Open on MusicBrainz ↗", "https://musicbrainz.org/artist/" + encodeURIComponent(mbid));
      const sub = buildSubmenu(ctxMenu, "Manage");
      addCtxPost(sub, "Check / Refresh Releases", "/artists/mbz/" + encodeURIComponent(mbid) + "/refresh", false, "", { redirect: curLoc });
      addCtxPost(sub, "Toggle Monitoring", "/artists/mbz/" + encodeURIComponent(mbid) + "/toggle", false, "", { redirect: curLoc });
    }
    positionCtxMenu(x, y);
  };

  let lastAlbumIdx = -1;
  let lastTrackIdx = -1;
  let lastWantedTrackIdx = -1;
  let albumLongPressTimer = null;
  let albumLongPressStartX = 0;
  let albumLongPressStartY = 0;
  let albumSuppressUntil = 0;

  const cancelAlbumLongPress = () => {
    if (albumLongPressTimer) {
      clearTimeout(albumLongPressTimer);
      albumLongPressTimer = null;
    }
  };

  document.addEventListener("touchstart", (e) => {
    cancelAlbumLongPress();
    if (!e.touches || e.touches.length !== 1) return;
    if (e.target && e.target.closest && e.target.closest("button, input, select, form, details, .card-more, .select-pill")) return;
    const card = e.target && e.target.closest ? e.target.closest(".album-card[data-select-key], .album-card[data-track-id]") : null;
    if (!card || !card.dataset.trackId) return;
    albumLongPressStartX = e.touches[0].clientX;
    albumLongPressStartY = e.touches[0].clientY;
    albumLongPressTimer = setTimeout(() => {
      albumLongPressTimer = null;
      albumSuppressUntil = Date.now() + 700;
      const cards = Array.from(document.querySelectorAll(".album-card[data-select-key], .album-card[data-track-id]"));
      lastAlbumIdx = cards.indexOf(card);
      card.classList.add("selected");
      window.syncAlbumSelection();
    }, 480);
  }, { passive: true });

  document.addEventListener("touchmove", (e) => {
    if (!albumLongPressTimer || !e.touches || e.touches.length !== 1) return;
    const dx = e.touches[0].clientX - albumLongPressStartX;
    const dy = e.touches[0].clientY - albumLongPressStartY;
    if (Math.hypot(dx, dy) > 10) {
      cancelAlbumLongPress();
    }
  }, { passive: true });

  document.addEventListener("touchend", cancelAlbumLongPress, { passive: true });
  document.addEventListener("touchcancel", cancelAlbumLongPress, { passive: true });

  const albumSelectionStore = (window.__mdSelectedAlbums = window.__mdSelectedAlbums instanceof Set ? window.__mdSelectedAlbums : new Set());
  let lastAlbumSelPath = window.__mdSelectedAlbumsPath || window.location.pathname;
  window.__mdSelectedAlbumsPath = lastAlbumSelPath;

  function albumSelectKey(el) {
    if (!el) return "";
    const d = el.dataset || {};
    if (d.selectKey) return d.selectKey;
    if (d.rgMbid) return d.rgMbid;
    if (d.mbid) return d.mbid;
    const tid = el.classList && el.classList.contains("album-card") ? d.trackId : el.value;
    if (tid) return "track:" + tid;
    return d.href || "";
  }

  function selectableAlbumEls() {
    return Array.from(document.querySelectorAll(".album-card[data-select-key], .album-card[data-track-id], .album-select"));
  }

  function isAlbumElInViewport(el) {
    if (!el || typeof el.getBoundingClientRect !== "function") return false;
    const r = el.getBoundingClientRect();
    if (r.width === 0 && r.height === 0) return false;
    const vh = window.innerHeight || document.documentElement.clientHeight || 0;
    const vw = window.innerWidth || document.documentElement.clientWidth || 0;
    return r.bottom > 0 && r.right > 0 && r.top < vh && r.left < vw;
  }

  function applyStoredAlbumSelection() {
    if (window.location.pathname !== lastAlbumSelPath) {
      albumSelectionStore.clear();
      lastAlbumSelPath = window.location.pathname;
      window.__mdSelectedAlbumsPath = lastAlbumSelPath;
      return;
    }
    if (albumSelectionStore.size === 0) return;
    for (const el of selectableAlbumEls()) {
      const key = albumSelectKey(el);
      if (!key) continue;
      const isSelected = albumSelectionStore.has(key);
      if (el.classList && el.classList.contains("album-card")) {
        el.classList.toggle("selected", isSelected);
      } else if ("checked" in el) {
        el.checked = isSelected;
      }
    }
  }

  function buildAcquirePayload(el) {
    const d = el.dataset || {};
    const rgMbid = d.rgMbid || d.ctxRgMbid || "";
    const relMbid = d.mbid || "";
    const mbid = rgMbid || relMbid;
    const kind = rgMbid ? "release_group" : "release";
    const tid = Number(d.trackId || 0);
    return {
      kind: kind,
      mbid: mbid,
      artist_name: d.artist || "",
      title: d.title || "",
      track_id: Number.isFinite(tid) && tid > 0 ? tid : 0,
    };
  }

  window.syncAlbumSelection = () => {
    const albumBar = document.getElementById("album-bulk-bar");
    const els = selectableAlbumEls();
    const selectedIds = new Set();
    const selectedKeys = new Set();
    const missingItems = [];
    const ownedItems = [];
    const seenPayload = new Set();
    let firstMeta = null;

    for (const el of els) {
      const isCard = el.classList && el.classList.contains("album-card");
      const checked = isCard ? el.classList.contains("selected") : !!el.checked;
      const key = albumSelectKey(el);
      const id = isCard ? el.dataset.trackId : el.value;
      if (checked) {
        if (key) {
          selectedKeys.add(key);
          albumSelectionStore.add(key);
        }
        if (id && Number(id) > 0) selectedIds.add(String(id));
        if (!firstMeta) {
          firstMeta = { title: el.dataset.title || "", artist: el.dataset.artist || "", mbid: el.dataset.mbid || "" };
        }
        const payload = buildAcquirePayload(el);
        const pKey = payload.mbid || (payload.track_id ? "track:" + payload.track_id : (key || payload.title));
        if (!seenPayload.has(pKey)) {
          seenPayload.add(pKey);
          const isMissing = el.dataset.missing === "1" || (el.dataset.owned !== "1" && !(Number(el.dataset.trackId) > 0));
          const isOwned = el.dataset.owned === "1" || (Number(el.dataset.trackId) > 0 && el.dataset.missing !== "1");
          if (isMissing) missingItems.push(payload);
          else if (isOwned) ownedItems.push(payload);
        }
      } else if (key) {
        albumSelectionStore.delete(key);
      }
    }

    const totalSelected = selectedKeys.size > 0 ? selectedKeys.size : selectedIds.size;
    document.body.classList.toggle("selecting-albums", totalSelected > 0);
    if (albumBar) {
      albumBar.classList.toggle("open", totalSelected > 0);
      const cnt = document.getElementById("album-selected-count");
      if (cnt) cnt.textContent = totalSelected + " selected";
      albumBar.dataset.selectedIds = Array.from(selectedIds).join(",");
      if (firstMeta) {
        albumBar.dataset.firstTitle = firstMeta.title;
        albumBar.dataset.firstArtist = firstMeta.artist;
        albumBar.dataset.firstMbid = firstMeta.mbid;
      }
      const acqBtn = document.getElementById("album-bulk-acquire-btn");
      if (acqBtn) {
        const actionableMissing = missingItems.filter(it => !!it.mbid);
        const actionableOwned = ownedItems.filter(it => !!it.mbid);
        if (missingItems.length > 0) {
          const n = actionableMissing.length || missingItems.length;
          acqBtn.textContent = "Add to Library / Grab (" + n + ")";
          acqBtn.dataset.acquireMode = "grab_missing";
          acqBtn.dataset.acquireItems = JSON.stringify(actionableMissing);
          acqBtn.disabled = actionableMissing.length === 0;
          acqBtn.style.display = "";
        } else if (ownedItems.length > 0) {
          const n = actionableOwned.length || ownedItems.length;
          acqBtn.textContent = "Auto Reacquire (" + n + ")";
          acqBtn.dataset.acquireMode = "reacquire";
          acqBtn.dataset.acquireItems = JSON.stringify(actionableOwned);
          acqBtn.disabled = actionableOwned.length === 0;
          acqBtn.style.display = "";
        } else {
          acqBtn.style.display = "none";
          acqBtn.dataset.acquireItems = "[]";
        }
      }
    }
    if (typeof window.syncBulkBarBodyClass === "function") window.syncBulkBarBodyClass();
  };

  window.clearAlbumSelection = () => {
    lastAlbumIdx = -1;
    albumSelectionStore.clear();
    for (const c of document.querySelectorAll(".album-card.selected")) c.classList.remove("selected");
    for (const cb of document.querySelectorAll(".album-select")) cb.checked = false;
    window.syncAlbumSelection();
  };

  window.selectVisibleAlbums = () => {
    for (const el of selectableAlbumEls()) {
      if (!isAlbumElInViewport(el)) continue;
      if (el.classList && el.classList.contains("album-card")) el.classList.add("selected");
      else if ("checked" in el) el.checked = true;
    }
    window.syncAlbumSelection();
  };

  window.selectAllAlbums = () => {
    for (const el of selectableAlbumEls()) {
      if (el.classList && el.classList.contains("album-card")) el.classList.add("selected");
      else if ("checked" in el) el.checked = true;
    }
    window.syncAlbumSelection();
  };

  window.submitAlbumBulkAcquire = () => {
    const acqBtn = document.getElementById("album-bulk-acquire-btn");
    if (!acqBtn || acqBtn.disabled) return;
    const mode = acqBtn.dataset.acquireMode || "grab_missing";
    const items = acqBtn.dataset.acquireItems || "[]";
    const f = document.createElement("form");
    f.method = "post";
    f.action = "/wanted/albums/bulk";
    const mInp = document.createElement("input");
    mInp.type = "hidden"; mInp.name = "mode"; mInp.value = mode;
    f.appendChild(mInp);
    const iInp = document.createElement("input");
    iInp.type = "hidden"; iInp.name = "items"; iInp.value = items;
    f.appendChild(iInp);
    const rInp = document.createElement("input");
    rInp.type = "hidden"; rInp.name = "redirect"; rInp.value = window.location.pathname + window.location.search;
    f.appendChild(rInp);
    if (typeof window.mdSubmitBoostedForm === "function") window.mdSubmitBoostedForm(f);
    else { document.body.appendChild(f); f.submit(); }
  };

  document.addEventListener("htmx:afterSettle", () => {
    applyStoredAlbumSelection();
    window.syncAlbumSelection();
  });

  document.addEventListener("keydown", (e) => {
    if (e.defaultPrevented) return;
    if (!(e.ctrlKey || e.metaKey) || (e.key || "").toLowerCase() !== "a") return;
    const t = e.target;
    if (t && (t.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(t.tagName))) return;
    if (document.querySelector(".modal-backdrop.open")) return;
    const els = document.querySelectorAll(".album-card[data-select-key], .album-card[data-track-id]");
    if (els.length === 0) return;
    e.preventDefault();
    window.selectAllAlbums();
  });

  window.syncTrackSelection = () => {
    const trackBar = document.getElementById("track-bulk-bar");
    const checks = Array.from(document.querySelectorAll(".track-select"));
    const ids = [];
    for (const cb of checks) {
      const row = cb.closest("tr.track-row");
      if (row) row.classList.toggle("selected", cb.checked);
      if (cb.checked && cb.value) ids.push(cb.value);
    }
    if (trackBar) {
      trackBar.classList.toggle("open", ids.length > 0);
      const cnt = document.getElementById("track-selected-count");
      if (cnt) cnt.textContent = ids.length + " tracks selected";
      trackBar.dataset.selectedIds = ids.join(",");
    }
    const selAll = document.getElementById("select-all-tracks");
    if (selAll && checks.length > 0) selAll.checked = checks.every(c => c.checked);
    if (typeof window.syncBulkBarBodyClass === "function") window.syncBulkBarBodyClass();
  };

  window.clearTrackSelection = () => {
    lastTrackIdx = -1;
    for (const cb of document.querySelectorAll(".track-select")) cb.checked = false;
    window.syncTrackSelection();
  };

  window.syncWantedTrackSelection = () => {
    const bar = document.getElementById("wanted-tracks-bar");
    const checks = Array.from(document.querySelectorAll(".wanted-track-select"));
    const vals = [];
    for (const cb of checks) {
      const row = cb.closest("tr.track-row");
      if (row) row.classList.toggle("selected", cb.checked);
      if (cb.checked && cb.value) vals.push(cb.value);
    }
    if (bar) {
      bar.style.display = vals.length > 0 ? "flex" : "none";
      const cnt = document.getElementById("wanted-tracks-count");
      if (cnt) cnt.textContent = vals.length + " remote track(s) selected";
    }
  };

  window.clearWantedTrackSelection = () => {
    for (const cb of document.querySelectorAll(".wanted-track-select")) cb.checked = false;
    window.syncWantedTrackSelection();
  };

  window.submitWantedSelectedTracks = () => {
    const vals = Array.from(document.querySelectorAll(".wanted-track-select:checked")).map(cb => cb.value).filter(Boolean);
    if (!vals.length) return;
    const f = document.createElement("form");
    f.method = "post";
    f.action = "/wanted/tracks";
    const red = document.createElement("input");
    red.type = "hidden"; red.name = "redirect"; red.value = window.location.pathname + window.location.search;
    f.appendChild(red);
    for (const v of vals) {
      const inp = document.createElement("input");
      inp.type = "hidden"; inp.name = "tracks"; inp.value = v;
      f.appendChild(inp);
    }
    window.mdSubmitBoostedForm(f);
  };

  document.addEventListener("click", (e) => {
    const mergeRmBtn = e.target.closest("[data-merge-remove]");
    if (mergeRmBtn) { removeFromMerge(Number(mergeRmBtn.dataset.mergeRemove)); return; }
    const editTrkBtn = e.target.closest("[data-edit-track]");
    if (editTrkBtn) { openEditTrackModal(editTrkBtn.dataset.editTrack); return; }
    const inspectTrkBtn = e.target.closest("[data-inspect-track]");
    if (inspectTrkBtn) { openInspectModal(inspectTrkBtn.dataset.inspectTrack); return; }

    const playCardBtn = e.target.closest(".card-play-btn[data-play-track]");
    if (playCardBtn) {
      e.preventDefault();
      e.stopPropagation();
      const tid = playCardBtn.dataset.playTrack || "";
      const title = playCardBtn.dataset.title || "Track";
      if (tid) {
        if (typeof playAudioQueue === "function") {
          playAudioQueue([{
            trackId: tid,
            url: "/stream/track/" + encodeURIComponent(tid),
            title: title,
            artist: playCardBtn.dataset.artist || "",
            album: title,
            albumUrl: playCardBtn.dataset.albumUrl || "",
            coverUrl: playCardBtn.dataset.cover || ""
          }], 0);
        } else if (typeof playAudioPreview === "function") {
          playAudioPreview("/stream/track/" + encodeURIComponent(tid), title);
        }
      }
      return;
    }

    const moreBtn = e.target.closest(".card-more");
    if (moreBtn) {
      e.preventDefault();
      e.stopPropagation();
      const r = moreBtn.getBoundingClientRect();
      openCtx(moreBtn.closest(".album-card, .album-row"), r.left, r.bottom + 4);
      return;
    }
    const tMoreBtn = e.target.closest(".track-more");
    if (tMoreBtn) {
      e.preventDefault();
      e.stopPropagation();
      const r = tMoreBtn.getBoundingClientRect();
      openTrackCtx(tMoreBtn.closest("tr.track-row"), r.left, r.bottom + 4);
      return;
    }

    const pill = e.target.closest(".select-pill");
    if (pill) {
      e.preventDefault();
      e.stopPropagation();
      const card = pill.closest(".album-card");
      const cards = Array.from(document.querySelectorAll(".album-card[data-select-key], .album-card[data-track-id]"));
      const idx = cards.indexOf(card);
      const next = !card.classList.contains("selected");
      if (e.shiftKey && lastAlbumIdx !== -1 && idx !== -1) {
        const [lo, hi] = lastAlbumIdx < idx ? [lastAlbumIdx, idx] : [idx, lastAlbumIdx];
        for (let i = lo; i <= hi; i++) cards[i].classList.toggle("selected", next);
      } else {
        card.classList.toggle("selected", next);
      }
      lastAlbumIdx = idx;
      window.syncAlbumSelection();
      return;
    }

    if (e.target.classList && e.target.classList.contains("album-select")) {
      window.syncAlbumSelection();
      return;
    }
    if (e.target.id === "select-all-tracks") {
      for (const cb of document.querySelectorAll(".track-select")) cb.checked = e.target.checked;
      for (const cb of document.querySelectorAll(".wanted-track-select")) cb.checked = e.target.checked;
      window.syncTrackSelection();
      window.syncWantedTrackSelection();
      return;
    }
    if (e.target.classList && e.target.classList.contains("wanted-track-select")) {
      const checks = Array.from(document.querySelectorAll(".wanted-track-select"));
      const idx = checks.indexOf(e.target);
      if (e.shiftKey && lastWantedTrackIdx !== -1 && idx !== -1) {
        const [lo, hi] = lastWantedTrackIdx < idx ? [lastWantedTrackIdx, idx] : [idx, lastWantedTrackIdx];
        for (let i = lo; i <= hi; i++) checks[i].checked = e.target.checked;
      }
      lastWantedTrackIdx = idx;
      window.syncWantedTrackSelection();
      return;
    }
    if (e.target.classList && e.target.classList.contains("track-select")) {
      const checks = Array.from(document.querySelectorAll(".track-select"));
      const idx = checks.indexOf(e.target);
      if (e.shiftKey && lastTrackIdx !== -1 && idx !== -1) {
        const [lo, hi] = lastTrackIdx < idx ? [lastTrackIdx, idx] : [idx, lastTrackIdx];
        for (let i = lo; i <= hi; i++) checks[i].checked = e.target.checked;
      }
      lastTrackIdx = idx;
      window.syncTrackSelection();
      return;
    }

    const trow = e.target.closest("tr.track-row");
    if (trow && e.altKey && !e.target.closest("input, button, select, a")) {
      e.preventDefault();
      const cb = trow.querySelector(".track-select");
      if (cb) {
        const checks = Array.from(document.querySelectorAll(".track-select"));
        const idx = checks.indexOf(cb);
        const next = !cb.checked;
        if (e.shiftKey && lastTrackIdx !== -1 && idx !== -1) {
          const [lo, hi] = lastTrackIdx < idx ? [lastTrackIdx, idx] : [idx, lastTrackIdx];
          for (let i = lo; i <= hi; i++) checks[i].checked = next;
        } else {
          cb.checked = next;
        }
        lastTrackIdx = idx;
        window.syncTrackSelection();
      }
      return;
    }

    const card = e.target.closest(".album-card");
    if (card && !e.target.closest("button, input, select, form, details")) {
      if (Date.now() < albumSuppressUntil) {
        e.preventDefault();
        e.stopPropagation();
        return;
      }
      if (e.altKey || document.body.classList.contains("selecting-albums")) {
        e.preventDefault();
        const cards = Array.from(document.querySelectorAll(".album-card[data-select-key], .album-card[data-track-id]"));
        const idx = cards.indexOf(card);
        const next = !card.classList.contains("selected");
        if (e.shiftKey && lastAlbumIdx !== -1 && idx !== -1) {
          const [lo, hi] = lastAlbumIdx < idx ? [lastAlbumIdx, idx] : [idx, lastAlbumIdx];
          for (let i = lo; i <= hi; i++) cards[i].classList.toggle("selected", next);
        } else {
          card.classList.toggle("selected", next);
        }
        lastAlbumIdx = idx;
        window.syncAlbumSelection();
        return;
      }
      if (!e.target.closest("a")) {
        const href = card.dataset.href;
        if (href) window.mdNavigate(href, false);
      }
    }
  });

  document.addEventListener("contextmenu", (e) => {
    if (Date.now() < albumSuppressUntil && e.target.closest && e.target.closest(".album-card")) {
      e.preventDefault();
      e.stopPropagation();
      return;
    }
    const typed = e.target.closest("[data-ctx-type]");
    if (typed) {
      const kind = typed.dataset.ctxType;
      if (kind === "album") { e.preventDefault(); openCtx(typed, e.clientX, e.clientY); return; }
      if (kind === "track") { e.preventDefault(); openTrackCtx(typed, e.clientX, e.clientY); return; }
      if (kind === "artist") { e.preventDefault(); openArtistCtx(typed, e.clientX, e.clientY); return; }
    }
    const card = e.target.closest(".album-card");
    if (card) { e.preventDefault(); openCtx(card, e.clientX, e.clientY); return; }
    const trow = e.target.closest("tr.track-row");
    if (trow) { e.preventDefault(); openTrackCtx(trow, e.clientX, e.clientY); }
  });

  window.openAlbumTagsIfHash = function() {
    const h = window.__mdPendingHash || window.location.hash;
    if (h !== "#album-tags") return;
    window.__mdPendingHash = "";
    const modal = document.getElementById("edit-album-modal");
    if (modal) {
      if (window.OverlayManager) window.OverlayManager.openModal(modal);
      else modal.classList.add("open");
      return;
    }
    const d = document.querySelector("#album-tags details.drawer");
    if (d) d.setAttribute("open", "");
  };
  window.openAlbumTagsIfHash();

  document.addEventListener("keydown", (e) => {
    const openModals = document.querySelectorAll(".modal-backdrop.open");
    if (!openModals.length) return;
    if (e.key === "Enter" && e.target && e.target.tagName === "INPUT" && e.target.type !== "file" && e.target.type !== "button" && e.target.type !== "submit") {
      const form = e.target.closest("form");
      if (form) {
        e.preventDefault();
        form.requestSubmit();
      }
    }
  });
});
