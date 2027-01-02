let activeCoverCtx = { currentSrc: "", mbid: "", trackId: "" };
let coverPreviewObjURL = null;
let activeEditTrackId = null;
let activeEditTrackMeta = { album: "", durationMs: 0 };
let coverModalSeq = 0;
let remoteCoverSeq = 0;
let inspectModalSeq = 0;
let editTrackSeq = 0;
let transcodeModalSeq = 0;

function revokeCoverPreviewObjURL() {
  if (coverPreviewObjURL) {
    URL.revokeObjectURL(coverPreviewObjURL);
    coverPreviewObjURL = null;
  }
}

function openCoverModalFromBtn(btn) {
  if (!btn) return;
  openCoverModal(btn.dataset.action || "", btn.dataset.cover || "", btn.dataset.mbid || "", btn.dataset.trackId || "", btn.dataset.title || "");
}

function openTranscodeModalFromBtn(btn) {
  if (!btn) return;
  openTranscodeModal(btn.dataset.trackId || "", btn.dataset.title || "");
}

function resetCoverSources(keepSource) {
  const m = document.getElementById("cover-picker-modal");
  const localInp = document.getElementById("cover-local-file-input");
  const urlInp = document.getElementById("cover-url-input");
  const fileInp = document.getElementById("cover-file-input");
  const fileLbl = document.getElementById("cover-file-label");
  if (keepSource !== "local") {
    if (localInp) localInp.value = "";
    const lg = document.getElementById("cover-local-grid");
    if (lg) for (const el of lg.querySelectorAll(".cover-option")) el.classList.remove("selected");
  }
  if (keepSource !== "url") {
    if (urlInp) urlInp.value = "";
    const pg = document.getElementById("cover-proposals-grid");
    if (pg) for (const el of pg.querySelectorAll(".cover-option")) el.classList.remove("selected");
  }
  if (keepSource !== "file") {
    if (fileInp) fileInp.value = "";
    if (fileLbl) fileLbl.textContent = "or click to choose a file";
    revokeCoverPreviewObjURL();
  }
  if (!keepSource && m) {
    for (const el of m.querySelectorAll(".cover-option")) el.classList.remove("selected");
  }
}

function openCoverModal(actionUrl, currentSrc, mbid, trackId, title) {
  const m = document.getElementById("cover-picker-modal");
  if (!m) return;
  resetCoverSources("");
  const seq = ++coverModalSeq;
  remoteCoverSeq++;
  activeCoverCtx = { currentSrc: currentSrc || "", mbid: mbid || "", trackId: trackId || "" };
  document.getElementById("cover-modal-form").action = actionUrl;
  const covRed = document.getElementById("cover-modal-redirect");
  if (covRed) covRed.value = window.location.pathname + window.location.search;
  const localInp = document.getElementById("cover-local-file-input");
  document.getElementById("cover-modal-current").src = currentSrc || FALLBACK_COVER;
  document.getElementById("cover-modal-title").textContent = "Change Artwork — " + (title || "Album");
  const localGrid = document.getElementById("cover-local-grid");
  const grid = document.getElementById("cover-proposals-grid");
  const pstat = document.getElementById("cover-picard-status");
  if (pstat) pstat.innerHTML = "";
  if (localGrid) localGrid.innerHTML = '<span class="muted">Checking folder images...</span>';
  if (grid) grid.innerHTML = '<span class="muted">Click "Search Remote Covers" to query remote providers.</span>';
  if (window.OverlayManager) window.OverlayManager.openModal(m);
  else m.classList.add("open");

  fetch("/covers/local-files?mbid=" + encodeURIComponent(mbid || "") + "&track_id=" + encodeURIComponent(trackId || ""))
    .then(async r => {
      if (!r.ok) {
        const msg = typeof mdExtractFetchError === "function" ? await mdExtractFetchError(r) : ("HTTP " + r.status);
        throw new Error(msg);
      }
      return r.json();
    })
    .then(res => {
      if (seq !== coverModalSeq || !localGrid) return;
      localGrid.innerHTML = "";
      const files = Array.isArray(res && res.files) ? res.files : [];
      if (!files.length) {
        localGrid.innerHTML = '<span class="muted">No image files found in folder.</span>';
        return;
      }
      for (const fname of files) {
        const thumbUrl = "/covers/local-file?mbid=" + encodeURIComponent(mbid || "") + "&track_id=" + encodeURIComponent(trackId || "") + "&name=" + encodeURIComponent(fname);
        const d = document.createElement("div");
        d.className = "cover-option";
        d.title = fname;
        d.innerHTML = '<img src="' + escHtml(thumbUrl) + '" loading="lazy"><div style="font-size:0.72rem;margin-top:0.2rem;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">' + escHtml(fname) + "</div>";
        d.addEventListener("click", () => {
          resetCoverSources("local");
          d.classList.add("selected");
          if (localInp) localInp.value = fname;
          document.getElementById("cover-modal-current").src = thumbUrl;
        });
        localGrid.appendChild(d);
      }
    }).catch((err) => {
      if (seq !== coverModalSeq) return;
      if (localGrid) localGrid.innerHTML = '<span class="muted">' + escHtml(err && err.message ? err.message : "Unable to list local folder images.") + "</span>";
    });
}

function loadRemoteCoverProposals() {
  const m = document.getElementById("cover-picker-modal");
  const grid = document.getElementById("cover-proposals-grid");
  const pstat = document.getElementById("cover-picard-status");
  const localInp = document.getElementById("cover-local-file-input");
  if (!grid) return;
  const seq = ++remoteCoverSeq;
  const { currentSrc, mbid, trackId } = activeCoverCtx;
  grid.innerHTML = '<span class="muted"><span class="md-spinner"></span>Searching remote cover providers...</span>';
  fetch("/covers/candidates?mbid=" + encodeURIComponent(mbid || "") + "&track_id=" + encodeURIComponent(trackId || ""))
    .then(async r => {
      if (!r.ok) {
        const msg = typeof mdExtractFetchError === "function" ? await mdExtractFetchError(r) : ("HTTP " + r.status);
        throw new Error(msg);
      }
      return r.json();
    })
    .then(list => {
      if (seq !== remoteCoverSeq) return;
      grid.innerHTML = "";
      const hasCAA = Array.isArray(list) && list.some(c => (c.source || "").toLowerCase().includes("cover art archive") || (c.url || "").includes("coverartarchive.org"));
      if (pstat && mbid) {
        const hasLocal = currentSrc && !currentSrc.startsWith("data:") && !currentSrc.includes("coverartarchive.org");
        if (hasLocal && !hasCAA) {
          pstat.innerHTML = '<span class="badge badge-ok">Local Cover ✓</span> <span class="badge badge-warn">Missing on Cover Art Archive</span> · <a href="https://musicbrainz.org/release/' + encodeURIComponent(mbid) + '/add-cover-art" target="_blank" rel="noopener noreferrer">Upload to MusicBrainz CAA ↗</a>';
        } else if (hasCAA) {
          pstat.innerHTML = '<span class="badge badge-ok">Cover Art Archive ✓</span>';
        }
      }
      if (!list || !list.length) {
        grid.innerHTML = '<span class="muted">No remote cover proposals found.</span>';
        return;
      }
      for (const c of list) {
        const d = document.createElement("div");
        d.className = "cover-option";
        d.title = (c.source || "") + " — " + (c.label || "");
        const dims = (c.width && c.height) ? (c.width + "×" + c.height) : "";
        const prov = c.source || c.provider || "Remote";
        const rawThumb = String(c.thumb || c.url || "");
        const safeThumb = (/^(https?:\/\/|\/)/i.test(rawThumb)) ? rawThumb : "";
        d.innerHTML = '<img src="' + escHtml(safeThumb) + '" loading="lazy"><div style="font-size:0.7rem;margin-top:0.2rem;display:flex;justify-content:space-between;gap:0.25rem;align-items:center;"><span class="badge">' + escHtml(prov) + '</span><span class="muted">' + escHtml(dims || c.label || "Cover") + "</span></div>";
        d.addEventListener("click", () => {
          resetCoverSources("url");
          d.classList.add("selected");
          const rawFull = String(c.url || "");
          const safeFull = (/^(https?:\/\/|\/)/i.test(rawFull)) ? rawFull : "";
          document.getElementById("cover-url-input").value = safeFull;
          document.getElementById("cover-modal-current").src = safeThumb || FALLBACK_COVER;
        });
        grid.appendChild(d);
      }
    }).catch((err) => {
      if (seq !== remoteCoverSeq) return;
      grid.innerHTML = '<span class="muted">' + escHtml(err && err.message ? err.message : "Unable to load remote proposals.") + "</span>";
    });
}

function closeCoverModal() {
  revokeCoverPreviewObjURL();
  const m = document.getElementById("cover-picker-modal");
  if (!m) return;
  m.classList.remove("open");
  if (window.OverlayManager) window.OverlayManager.remove(m);
}

function openCoverLightbox(src, title) {
  const m = document.getElementById("cover-lightbox-modal");
  const img = document.getElementById("cover-lightbox-img");
  const ttl = document.getElementById("cover-lightbox-title");
  const meta = document.getElementById("cover-lightbox-meta");
  if (!m || !img) return;
  if (ttl) ttl.textContent = title || "Cover Art";
  if (meta) { meta.textContent = "Loading dimensions..."; meta.className = "badge"; }
  img.onload = () => {
    if (!meta) return;
    const w = img.naturalWidth || 0;
    const h = img.naturalHeight || 0;
    const label = (w >= 800 && h >= 800) ? "HQ" : (w > 0 && w < 400 ? "LQ" : "Standard");
    meta.textContent = w && h ? (w + "×" + h + " px · " + label) : "Unknown size";
    meta.className = label === "HQ" ? "badge badge-ok" : (label === "LQ" ? "badge badge-warn" : "badge");
  };
  img.src = src || FALLBACK_COVER;
  if (window.OverlayManager) window.OverlayManager.openModal(m);
  else m.classList.add("open");
}

function closeCoverLightbox() {
  const m = document.getElementById("cover-lightbox-modal");
  if (!m) return;
  m.classList.remove("open");
  if (window.OverlayManager) window.OverlayManager.remove(m);
}

function setCoverPreviewFile(file) {
  resetCoverSources("file");
  coverPreviewObjURL = URL.createObjectURL(file);
  document.getElementById("cover-modal-current").src = coverPreviewObjURL;
}

function openInspectModal(trackId) {
  const m = document.getElementById("inspect-modal");
  const body = document.getElementById("inspect-modal-body");
  const titleEl = document.getElementById("inspect-modal-title");
  if (!m || !body || !titleEl) return;
  const seq = ++inspectModalSeq;
  titleEl.textContent = "Inspect File #" + trackId;
  body.innerHTML = '<span class="muted">Loading file details...</span>';
  if (window.OverlayManager) window.OverlayManager.openModal(m);
  else m.classList.add("open");
  fetch("/tracks/" + encodeURIComponent(trackId) + "/inspect")
    .then(async r => {
      if (!r.ok) {
        const msg = typeof mdExtractFetchError === "function" ? await mdExtractFetchError(r) : ("HTTP " + r.status);
        throw new Error(msg);
      }
      return r.json();
    })
    .then(info => {
      if (seq !== inspectModalSeq) return;
      const mb = info.file_size_bytes ? (info.file_size_bytes / (1024 * 1024)).toFixed(2) + " MB" : "-";
      const dur = typeof mdFormatDurationMs === "function" ? mdFormatDurationMs(info.duration_ms) : "-";
      const discTrk = (info.disc_number > 0 || info.track_number > 0) ? ((info.disc_number > 0 ? ("Disc " + info.disc_number + " · ") : "") + "Track " + (info.track_number || "-")) : "";
      const html = '<div class="table-wrap"><table><tbody>'
        + "<tr><th>Title</th><td>" + escHtml(info.title) + "</td></tr>"
        + "<tr><th>Artist / Album Artist</th><td>" + escHtml(info.artist) + " / " + escHtml(info.album_artist) + "</td></tr>"
        + "<tr><th>Album</th><td>" + escHtml(info.album) + (info.year ? " (" + escHtml(String(info.year)) + ")" : "") + "</td></tr>"
        + (discTrk ? "<tr><th>Disc / Track</th><td>" + escHtml(discTrk) + "</td></tr>" : "")
        + (info.genre ? "<tr><th>Genre</th><td>" + escHtml(info.genre) + "</td></tr>" : "")
        + (info.isrc ? "<tr><th>ISRC</th><td><code>" + escHtml(info.isrc) + "</code></td></tr>" : "")
        + '<tr><th>Audio</th><td><span class="badge">' + escHtml(info.quality_label || info.codec) + "</span> " + escHtml(info.codec) + " · " + escHtml(info.bit_depth || "-") + "bit / " + escHtml(info.sample_rate || "-") + "Hz · " + escHtml(info.bitrate_kbps || "-") + " kbps · " + escHtml(dur) + "</td></tr>"
        + (info.replaygain_db ? "<tr><th>ReplayGain</th><td><code>" + escHtml(info.replaygain_db) + "</code></td></tr>" : "")
        + "<tr><th>File Size / Status</th><td>" + escHtml(mb) + " " + (info.read_only ? '<span class="badge">Read-Only</span>' : '<span class="badge badge-ok">Writable</span>') + "</td></tr>"
        + "<tr><th>Cover Art</th><td>" + escHtml(info.cover_info || "None") + "</td></tr>"
        + "<tr><th>Path</th><td><code>" + escHtml(info.path) + "</code></td></tr>"
        + (info.release_mbid ? '<tr><th>Release MBID</th><td><code>' + escHtml(info.release_mbid) + '</code> <a href="https://musicbrainz.org/release/' + encodeURIComponent(info.release_mbid) + '" target="_blank" rel="noopener noreferrer">MusicBrainz ↗</a></td></tr>' : "")
        + (info.recording_mbid ? '<tr><th>Recording MBID</th><td><code>' + escHtml(info.recording_mbid) + '</code> <a href="https://musicbrainz.org/recording/' + encodeURIComponent(info.recording_mbid) + '" target="_blank" rel="noopener noreferrer">MusicBrainz ↗</a></td></tr>' : "")
        + (info.lyrics ? "<tr><th>Lyrics" + (info.lyrics_source ? " (" + escHtml(info.lyrics_source) + ")" : "") + '</th><td><pre id="inspect-lyrics-pre" style="white-space:pre-wrap;max-height:140px;overflow:auto;margin:0;font-size:0.8rem;">' + escHtml(info.lyrics_plain || info.lyrics) + "</pre>" + ((info.lyrics_plain && info.lyrics_plain !== info.lyrics) ? '<button type="button" id="inspect-lyrics-toggle-btn" class="badge" style="margin-top:0.35rem;cursor:pointer;">Show Raw eLRC</button>' : "") + "</td></tr>" : "")
        + "</tbody></table></div>";
      body.innerHTML = html;
      const lyrToggleBtn = document.getElementById("inspect-lyrics-toggle-btn");
      const lyrPre = document.getElementById("inspect-lyrics-pre");
      if (lyrToggleBtn && lyrPre) {
        let showingRaw = false;
        lyrToggleBtn.addEventListener("click", () => {
          showingRaw = !showingRaw;
          lyrPre.textContent = showingRaw ? info.lyrics : (info.lyrics_plain || info.lyrics);
          lyrToggleBtn.textContent = showingRaw ? "Show Plain Text" : "Show Raw eLRC";
        });
      }
      const actRow = document.createElement("div");
      actRow.className = "actions";
      actRow.style.marginTop = "0.75rem";
      actRow.style.justifyContent = "space-between";
      const leftBtns = document.createElement("div");
      leftBtns.className = "actions";
      const playBtn = document.createElement("button");
      playBtn.type = "button";
      playBtn.textContent = "▶ Play Preview";
      playBtn.addEventListener("click", () => playAudioPreview("/stream/track/" + info.track_id, info.title || "Track"));
      const specBtn = document.createElement("button");
      specBtn.type = "button";
      specBtn.textContent = "Spectrogram";
      specBtn.addEventListener("click", () => {
        if (window.OverlayManager) window.OverlayManager.closeElement(m);
        else m.classList.remove("open");
        openTranscodeModal(info.track_id, info.title || "Track");
      });
      const editBtn = document.createElement("button");
      editBtn.type = "button";
      editBtn.textContent = "Edit Tags / Lyrics";
      editBtn.addEventListener("click", () => {
        if (window.OverlayManager) window.OverlayManager.closeElement(m);
        else m.classList.remove("open");
        openEditTrackModal(info.track_id);
      });
      leftBtns.appendChild(playBtn);
      leftBtns.appendChild(specBtn);
      leftBtns.appendChild(editBtn);
      actRow.appendChild(leftBtns);
      if (!info.read_only) {
        const delForm = document.createElement("form");
        delForm.method = "post";
        delForm.action = "/tracks/" + info.track_id + "/delete";
        delForm.className = "inline";
        delForm.setAttribute("hx-boost", "true");
        delForm.setAttribute("hx-target", "#main-content");
        delForm.setAttribute("hx-select", "#main-content");
        delForm.setAttribute("hx-swap", "outerHTML");
        delForm.addEventListener("submit", async (ev) => {
          if (delForm.dataset.confirmed === "1") { delForm.dataset.confirmed = ""; return; }
          ev.preventDefault();
          const ok = await window.mdConfirmDialog({ title: "Delete File", message: "Delete this file from disk?", danger: true });
          if (ok) {
            delForm.dataset.confirmed = "1";
            delForm.requestSubmit();
          }
        });
        const red = document.createElement("input");
        red.type = "hidden"; red.name = "redirect"; red.value = window.location.pathname + window.location.search;
        const delBtn = document.createElement("button");
        delBtn.type = "submit"; delBtn.className = "danger"; delBtn.textContent = "Delete File";
        delForm.appendChild(red);
        delForm.appendChild(delBtn);
        actRow.appendChild(delForm);
        if (window.htmx) window.htmx.process(delForm);
      }
      body.appendChild(actRow);
    })
    .catch((err) => {
      if (seq !== inspectModalSeq) return;
      body.innerHTML = '<span class="badge badge-err">' + escHtml(err && err.message ? err.message : "Failed to inspect track.") + "</span>";
    });
}

function openInspectInline(btn) {
  if (!btn || !btn.dataset) return;
  const d = btn.dataset;
  const m = document.getElementById("inspect-modal");
  const body = document.getElementById("inspect-modal-body");
  const titleEl = document.getElementById("inspect-modal-title");
  if (!m || !body || !titleEl) return;
  titleEl.textContent = "Inspect File — " + (d.title || "Track");
  const dur = typeof mdFormatDurationMs === "function" ? mdFormatDurationMs(parseInt(d.duration || "0", 10)) : "-";
  const szNum = parseInt(d.size || "0", 10);
  const szStr = szNum > 0 ? (szNum / (1024 * 1024)).toFixed(2) + " MB" : "";
  body.innerHTML = '<div class="table-wrap"><table><tbody>'
    + "<tr><th>Title</th><td>" + escHtml(d.title) + "</td></tr>"
    + "<tr><th>Artist</th><td>" + escHtml(d.artist) + "</td></tr>"
    + "<tr><th>Album</th><td>" + escHtml(d.album) + "</td></tr>"
    + '<tr><th>Audio</th><td><span class="badge">' + escHtml(d.tier || d.codec) + "</span> " + (d.codec ? escHtml(d.codec) + " · " : "") + escHtml(d.bitDepth || "-") + "bit / " + escHtml(d.sampleRate || "-") + "Hz · " + escHtml(d.bitrate || "-") + " kbps · " + escHtml(dur) + "</td></tr>"
    + (szStr ? "<tr><th>File Size</th><td>" + escHtml(szStr) + "</td></tr>" : "")
    + "<tr><th>Status</th><td>" + (d.ro === "true" ? '<span class="badge">Read-Only</span>' : '<span class="badge badge-ok">Writable</span>') + "</td></tr>"
    + "<tr><th>Path</th><td><code>" + escHtml(d.path) + "</code></td></tr>"
    + (d.mbid ? "<tr><th>Release MBID</th><td><code>" + escHtml(d.mbid) + "</code></td></tr>" : "")
    + "</tbody></table></div>";
  if (window.OverlayManager) window.OverlayManager.openModal(m);
  else m.classList.add("open");
}

function mdSetFieldSourceBadge(badgeId, label) {
  const b = document.getElementById(badgeId);
  if (!b) return;
  if (label) {
    b.textContent = label;
    b.style.display = "inline-block";
  } else {
    b.textContent = "";
    b.style.display = "none";
  }
}

function mdUpdateEditTrackRevertBtn() {
  const rev = document.getElementById("et-revert-btn");
  const form = document.getElementById("edit-track-form");
  if (!rev || !form) return;
  const changed = Array.from(form.querySelectorAll("input, textarea")).some(el => {
    if (!el.id || el.type === "hidden" || el.type === "checkbox") return false;
    return (el.dataset.dirty === "1") || (typeof el.dataset.initialVal === "string" && el.value !== el.dataset.initialVal);
  });
  rev.style.display = changed ? "inline-block" : "none";
}

function mdWireDirtyForm(formId, onInputExtra) {
  const form = document.getElementById(formId);
  if (!form || form.dataset.dirtyWired === "1") return;
  form.dataset.dirtyWired = "1";
  const handler = (ev) => {
    const el = ev.target;
    if (!el || !el.matches("input, textarea, select") || el.type === "hidden") return;
    el.dataset.dirty = "1";
    if (typeof onInputExtra === "function") onInputExtra(el);
  };
  form.addEventListener("input", handler);
  form.addEventListener("change", handler);
}

function mdResetFormDirty(formId) {
  const form = document.getElementById(formId);
  if (!form) return;
  for (const el of form.querySelectorAll("input, textarea, select")) {
    delete el.dataset.dirty;
    delete el.dataset.initialVal;
    delete el.dataset.pickSource;
  }
}

function mdSetCleanField(id, val, badgeId, srcLabel) {
  const el = document.getElementById(id);
  if (!el) return;
  const str = val == null ? "" : String(val);
  if (el.dataset.initialVal === undefined) {
    el.dataset.initialVal = str;
  }
  if (el.dataset.dirty === "1") return;
  el.value = str;
  el.dataset.initialVal = str;
  if (badgeId) {
    mdSetFieldSourceBadge(badgeId, str ? (srcLabel || "") : "");
  }
}

function setEditTrackTab(tabName) {
  const tabs = document.getElementById("et-tabs");
  const form = document.getElementById("edit-track-form");
  if (!tabs || !form) return;
  const target = tabName || "tags";
  for (const btn of tabs.querySelectorAll("[data-et-tab]")) {
    btn.classList.toggle("active", btn.dataset.etTab === target);
  }
  for (const panel of form.querySelectorAll("[data-et-panel]")) {
    panel.style.display = (panel.dataset.etPanel === target) ? "" : "none";
  }
}

function openEditTrackModal(trackId) {
  const seq = ++editTrackSeq;
  activeEditTrackId = trackId;
  activeEditTrackMeta = { album: "", durationMs: 0 };
  const m = document.getElementById("edit-track-modal");
  const form = document.getElementById("edit-track-form");
  const etTabs = document.getElementById("et-tabs");
  if (etTabs && etTabs.dataset.wired !== "1") {
    etTabs.dataset.wired = "1";
    etTabs.addEventListener("click", (ev) => {
      const btn = ev.target.closest("[data-et-tab]");
      if (btn) setEditTrackTab(btn.dataset.etTab);
    });
  }
  setEditTrackTab("tags");
  mdWireDirtyForm("edit-track-form", (el) => {
    if (el.id === "et-title") mdSetFieldSourceBadge("et-title-src", el.value.trim() ? "Edited" : "");
    if (el.id === "et-rec-mbid") { el.dataset.pickSource = "edited"; mdSetFieldSourceBadge("et-rec-src", el.value.trim() ? "Edited" : ""); }
    if (el.id === "et-rel-mbid") { el.dataset.pickSource = "edited"; mdSetFieldSourceBadge("et-rel-src", el.value.trim() ? "Edited" : ""); }
    mdUpdateEditTrackRevertBtn();
  });
  const revBtn = document.getElementById("et-revert-btn");
  if (revBtn && revBtn.dataset.wired !== "1") {
    revBtn.dataset.wired = "1";
    revBtn.addEventListener("click", () => {
      for (const el of form.querySelectorAll("input, textarea")) {
        if (!el.id || el.type === "hidden" || el.type === "checkbox") continue;
        if (typeof el.dataset.initialVal === "string") el.value = el.dataset.initialVal;
        delete el.dataset.dirty;
        delete el.dataset.pickSource;
      }
      mdSetFieldSourceBadge("et-title-src", document.getElementById("et-title")?.value.trim() ? "Tags" : "");
      mdSetFieldSourceBadge("et-rec-src", document.getElementById("et-rec-mbid")?.value.trim() ? "Tags" : "");
      mdSetFieldSourceBadge("et-rel-src", document.getElementById("et-rel-mbid")?.value.trim() ? "Tags" : "");
      mdUpdateEditTrackRevertBtn();
    });
  }
  mdResetFormDirty("edit-track-form");
  mdSetFieldSourceBadge("et-title-src", "");
  mdSetFieldSourceBadge("et-rec-src", "");
  mdSetFieldSourceBadge("et-rel-src", "");
  mdUpdateEditTrackRevertBtn();
  form.setAttribute("action", "/tracks/" + encodeURIComponent(trackId) + "/tags");
  if (window.htmx && typeof window.htmx.process === "function") {
    window.htmx.process(form);
  }
  document.getElementById("et-redirect").value = window.location.pathname + window.location.search;
  document.getElementById("edit-track-modal-title").textContent = "Edit Track #" + trackId;
  document.getElementById("et-disc").value = "";
  document.getElementById("et-track").value = "";
  document.getElementById("et-title").value = "";
  document.getElementById("et-artist").value = "";
  document.getElementById("et-isrc").value = "";
  document.getElementById("et-rec-mbid").value = "";
  const relInp = document.getElementById("et-rel-mbid");
  if (relInp) relInp.value = "";
  document.getElementById("et-lyrics").value = "";
  const lyrMode = document.getElementById("et-lyrics-mode");
  if (lyrMode) lyrMode.selectedIndex = 0;
  const mbRes = document.getElementById("et-mb-results");
  if (mbRes) {
    if (typeof mdClearPendingMBSearch === "function") mdClearPendingMBSearch(mbRes);
    mbRes.dataset.mdMatchLock = "";
    mbRes.innerHTML = "";
  }
  const srcBadge = document.getElementById("et-lyrics-src");
  if (srcBadge) { srcBadge.style.display = "none"; srcBadge.textContent = ""; }
  const errBox = document.getElementById("et-load-error");
  if (errBox) { errBox.style.display = "none"; errBox.textContent = ""; }
  if (form) {
    for (const cb of form.querySelectorAll('input[type="checkbox"][name^="clear_"]')) cb.checked = false;
  }
  const subBtn = form ? form.querySelector('button[type="submit"]') : null;
  const lyrBtn = form ? form.querySelector('[data-ui-action="save-track-lyrics"]') : null;
  if (subBtn) subBtn.disabled = false;
  if (lyrBtn) lyrBtn.disabled = false;
  if (window.OverlayManager) window.OverlayManager.openModal(m);
  else m.classList.add("open");
  fetch("/tracks/" + encodeURIComponent(trackId) + "/inspect")
    .then(async r => {
      if (!r.ok) {
        const msg = typeof mdExtractFetchError === "function" ? await mdExtractFetchError(r) : ("HTTP " + r.status);
        throw new Error(msg);
      }
      return r.json();
    })
    .then(info => {
      if (seq !== editTrackSeq) return;
      document.getElementById("edit-track-modal-title").textContent = "Edit Track — " + (info.title || ("#" + trackId));
      mdSetCleanField("et-disc", info.disc_number > 0 ? info.disc_number : "");
      mdSetCleanField("et-track", info.track_number > 0 ? info.track_number : "");
      activeEditTrackMeta = { album: info.album || "", durationMs: Number(info.duration_ms || 0) };
      mdSetCleanField("et-title", info.title || "", "et-title-src", "Tags");
      mdSetCleanField("et-artist", info.artist || "");
      mdSetCleanField("et-isrc", info.isrc || "");
      mdSetCleanField("et-rec-mbid", info.recording_mbid || "", "et-rec-src", "Tags");
      if (relInp) mdSetCleanField("et-rel-mbid", info.release_mbid || "", "et-rel-src", "Tags");
      mdSetCleanField("et-lyrics", info.lyrics || "");
      mdUpdateEditTrackRevertBtn();
      if (srcBadge && info.lyrics_source) {
        srcBadge.textContent = info.lyrics_source;
        srcBadge.style.display = "inline-block";
      }
      if (info.read_only) {
        if (errBox) {
          errBox.style.display = "block";
          errBox.textContent = "This track is on a read-only mount — file tags and lyrics cannot be modified.";
        }
        if (subBtn) subBtn.disabled = true;
        if (lyrBtn) lyrBtn.disabled = true;
      }
    }).catch((err) => {
      if (seq !== editTrackSeq) return;
      if (errBox) {
        errBox.style.display = "block";
        errBox.textContent = "Failed to load track metadata: " + ((err && err.message) ? err.message : "unknown error");
      }
      if (subBtn) subBtn.disabled = true;
    });
}

function fingerprintEditTrack() {
  if (!activeEditTrackId) return;
  const box = document.getElementById("et-mb-results");
  if (!box) return;
  const lockSeq = typeof mdLockMatchSource === "function" ? mdLockMatchSource(box, "acoustid") : 0;
  const targetId = activeEditTrackId;
  const seq = editTrackSeq;
  box.innerHTML = '<span class="muted"><span class="md-spinner"></span>Computing AcoustID fingerprint...</span>';
  fetch("/tracks/" + encodeURIComponent(targetId) + "/fingerprint", {
    method: "POST",
    headers: { "Accept": "application/json" }
  }).then(async r => {
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(data.error || ("HTTP " + r.status));
    if (seq !== editTrackSeq || targetId !== activeEditTrackId) return;
    if (box.dataset.mdMatchLock === "mbz" && (parseInt(box.dataset.mdMatchLockSeq || "0", 10) || 0) > lockSeq) {
      return;
    }
    const matches = Array.isArray(data.matches) ? data.matches : [];
    if (!matches.length) {
      box.innerHTML = '<span class="muted">' + escHtml(data.error || "No AcoustID match found (verify AcoustID API key in Settings).") + "</span>";
      return;
    }
    let html = '<ul class="match-list" style="list-style:none;padding:0;margin:0;display:flex;flex-direction:column;gap:0.35rem;max-height:220px;overflow:auto;">';
    for (let i = 0; i < matches.length; i++) {
      const m = matches[i];
      const pct = Math.round((Number(m.score) || 0) * 100);
      const meta = [m.artist, m.album || m.release_title].filter(Boolean).join(" · ");
      html += `<li style="display:flex;justify-content:space-between;align-items:center;gap:0.5rem;padding:0.35rem 0.5rem;border:1px solid var(--border);border-radius:var(--radius-sm);">`
        + `<div style="min-width:0;"><strong>${escHtml(m.title || "Recording")}</strong> <span class="badge badge-ok">${pct}%</span>`
        + `<div class="muted" style="font-size:0.75rem;">${escHtml(meta)}</div>`
        + `<code>${escHtml(m.recording_mbid)}</code></div>`
        + `<div class="actions" style="flex-wrap:nowrap;">`
        + `<button type="button" class="et-aid-use" data-idx="${i}">Use MBID</button>`
        + `<button type="button" class="et-aid-apply" data-idx="${i}">Apply All</button>`
        + `</div></li>`;
    }
    html += "</ul>";
    box.innerHTML = html;
    for (const btn of box.querySelectorAll(".et-aid-use")) {
      btn.addEventListener("click", () => {
        const m = matches[parseInt(btn.dataset.idx || "0", 10)];
        if (!m) return;
        mdConfirmTrackPickOverwrite(box, { recMBID: m.recording_mbid, relMBID: m.release_mbid || "", source: "AcoustID" }, () => {
          const inp = document.getElementById("et-rec-mbid");
          if (inp) { inp.value = m.recording_mbid; inp.dataset.dirty = "1"; inp.dataset.pickSource = "acoustid"; }
          mdSetFieldSourceBadge("et-rec-src", "AcoustID");
          const rInp = document.getElementById("et-rel-mbid");
          if (rInp && m.release_mbid) { rInp.value = m.release_mbid; rInp.dataset.dirty = "1"; rInp.dataset.pickSource = "acoustid"; mdSetFieldSourceBadge("et-rel-src", "AcoustID"); }
          mdUpdateEditTrackRevertBtn();
          box.innerHTML = '<span class="badge badge-ok">Selected ' + escHtml(m.recording_mbid) + "</span>";
        });
      });
    }
    for (const btn of box.querySelectorAll(".et-aid-apply")) {
      btn.addEventListener("click", () => {
        const m = matches[parseInt(btn.dataset.idx || "0", 10)];
        if (!m) return;
        mdConfirmTrackPickOverwrite(box, { recMBID: m.recording_mbid, relMBID: m.release_mbid || "", title: m.title || "", artist: m.artist || "", source: "AcoustID" }, () => {
          const inp = document.getElementById("et-rec-mbid");
          if (inp) { inp.value = m.recording_mbid; inp.dataset.dirty = "1"; inp.dataset.pickSource = "acoustid"; }
          mdSetFieldSourceBadge("et-rec-src", "AcoustID");
          const rInp = document.getElementById("et-rel-mbid");
          if (rInp && m.release_mbid) { rInp.value = m.release_mbid; rInp.dataset.dirty = "1"; rInp.dataset.pickSource = "acoustid"; mdSetFieldSourceBadge("et-rel-src", "AcoustID"); }
          const tInp = document.getElementById("et-title");
          if (tInp && m.title) { tInp.value = m.title; tInp.dataset.dirty = "1"; mdSetFieldSourceBadge("et-title-src", "AcoustID"); }
          const aInp = document.getElementById("et-artist");
          if (aInp && m.artist) { aInp.value = m.artist; aInp.dataset.dirty = "1"; }
          mdUpdateEditTrackRevertBtn();
          box.innerHTML = '<span class="badge badge-ok">Applied AcoustID match ' + escHtml(m.recording_mbid) + "</span>";
        });
      });
    }
  }).catch(err => {
    if (seq !== editTrackSeq || targetId !== activeEditTrackId) return;
    if (box.dataset.mdMatchLock === "mbz" && (parseInt(box.dataset.mdMatchLockSeq || "0", 10) || 0) > lockSeq) return;
    box.innerHTML = '<span class="badge badge-err">AcoustID failed: ' + escHtml(err.message || "lookup error") + "</span>";
  });
}

function mdConfirmTrackPickOverwrite(box, next, applyFn) {
  const recInp = document.getElementById("et-rec-mbid");
  const curRec = (recInp?.value || "").trim();
  const curPick = recInp?.dataset.pickSource || "";
  const needsConfirm = (curPick === "acoustid" || curPick === "mb" || curPick === "edited") && curRec && next.recMBID && curRec !== next.recMBID;
  if (!needsConfirm || !box) {
    applyFn();
    return;
  }
  const prevWarn = box.querySelector(".et-overwrite-warn");
  if (prevWarn) prevWarn.remove();
  const warn = document.createElement("div");
  warn.className = "et-overwrite-warn banner-warn";
  warn.style.cssText = "display:flex;justify-content:space-between;align-items:center;gap:0.5rem;padding:0.45rem 0.6rem;border:1px solid var(--warn);border-radius:var(--radius-sm);margin-bottom:0.45rem;flex-wrap:wrap;";
  warn.innerHTML = `<span style="font-size:0.8rem;">Replace existing pick <code>${escHtml(curRec)}</code> with ${escHtml(next.source || "new")} <code>${escHtml(next.recMBID)}</code>?</span>`
    + `<span class="actions" style="gap:0.35rem;"><button type="button" class="et-ow-keep">Keep Current</button><button type="button" class="btn-primary et-ow-replace">Replace</button></span>`;
  warn.querySelector(".et-ow-keep").addEventListener("click", () => warn.remove());
  warn.querySelector(".et-ow-replace").addEventListener("click", () => { warn.remove(); applyFn(); });
  box.prepend(warn);
}

function searchEditTrackMB() {
  const title = (document.getElementById("et-title")?.value || "").trim();
  const artist = (document.getElementById("et-artist")?.value || "").trim();
  const box = document.getElementById("et-mb-results");
  const q = [title, artist].filter(Boolean).join(" ");
  window.mdSearchMusicBrainz({
    kind: "recording",
    title: title,
    artist: artist,
    album: activeEditTrackMeta.album,
    durationMs: activeEditTrackMeta.durationMs,
    query: q,
    resultsEl: box,
    serverUrl: "/match/search?kind=recording&q=" + encodeURIComponent(q),
    onSelect: (mbid, picked) => {
      mdConfirmTrackPickOverwrite(box, { recMBID: mbid, relMBID: (picked && picked.releaseId) || "", source: "MB" }, () => {
        const inp = document.getElementById("et-rec-mbid");
        if (inp) { inp.value = mbid; inp.dataset.dirty = "1"; inp.dataset.pickSource = "mb"; }
        mdSetFieldSourceBadge("et-rec-src", "MB");
        const rInp = document.getElementById("et-rel-mbid");
        if (rInp && picked && picked.releaseId) { rInp.value = picked.releaseId; rInp.dataset.dirty = "1"; rInp.dataset.pickSource = "mb"; mdSetFieldSourceBadge("et-rel-src", "MB"); }
        mdUpdateEditTrackRevertBtn();
      });
    }
  });
}

function saveTrackLyricsOnly() {
  if (!activeEditTrackId) return;
  const savingId = activeEditTrackId;
  const btn = document.getElementById("et-save-lyrics-btn");
  if (btn) btn.disabled = true;
  const modeVal = document.getElementById("et-lyrics-mode")?.value || "";
  const body = new URLSearchParams();
  body.set("lyrics", document.getElementById("et-lyrics").value || "");
  body.set("lyrics_mode", modeVal);
  body.set("redirect", window.location.pathname + window.location.search);
  fetch("/tracks/" + encodeURIComponent(savingId) + "/lyrics", {
    method: "POST",
    headers: { "Accept": "application/json", "Content-Type": "application/x-www-form-urlencoded" },
    body: body.toString()
  }).then(async r => {
    if (!r.ok) throw new Error(await r.text().catch(() => "") || "Failed");
    return r.json().catch(() => ({}));
  }).then(res => {
    if (activeEditTrackId === savingId) {
      const em = document.getElementById("edit-track-modal");
      if (window.OverlayManager) window.OverlayManager.closeElement(em);
      else if (em) em.classList.remove("open");
    }
    const m = (res && res.mode) || modeVal;
    const label = m === "both" ? "Lyrics saved (sidecar + embedded)" : m === "sidecar" ? "Lyrics saved (sidecar .lrc)" : m === "embed" ? "Lyrics saved (embedded)" : "Lyrics saved";
    if (typeof showFlashToast === "function") showFlashToast(label, false);
  }).catch(err => {
    if (typeof showFlashToast === "function") showFlashToast("Could not save lyrics: " + err.message, true);
  }).finally(() => {
    if (btn) btn.disabled = false;
  });
}

function openBatchTrackModal() {
  const bar = document.getElementById("track-bulk-bar");
  const ids = (bar?.dataset.selectedIds || "").split(",").filter(Boolean);
  if (!ids.length) return;
  const box = document.getElementById("batch-track-ids");
  box.innerHTML = "";
  let writable = 0, readOnly = 0;
  for (const id of ids) {
    const inp = document.createElement("input");
    inp.type = "hidden"; inp.name = "track_ids"; inp.value = id;
    box.appendChild(inp);
    const cb = document.querySelector('.track-select[value="' + CSS.escape(String(id)) + '"]');
    const row = cb ? cb.closest("tr") : null;
    if (row && row.dataset.ro === "true") readOnly++;
    else writable++;
  }
  const sumEl = document.getElementById("batch-track-summary");
  if (sumEl) {
    sumEl.innerHTML = `<span class="badge">${ids.length} selected</span> <span class="badge badge-ok">${writable} writable</span>`
      + (readOnly > 0 ? ` <span class="badge badge-warn">${readOnly} read-only</span>` : "");
  }
  document.getElementById("batch-track-redirect").value = window.location.pathname + window.location.search;
  const bm = document.getElementById("batch-track-modal");
  if (window.OverlayManager) window.OverlayManager.openModal(bm);
  else if (bm) bm.classList.add("open");
}

function openTranscodeModal(trackId, title) {
  const m = document.getElementById("transcode-modal");
  const body = document.getElementById("transcode-modal-body");
  const titleEl = document.getElementById("transcode-modal-title");
  if (!m || !body || !titleEl) return;
  const seq = ++transcodeModalSeq;
  titleEl.textContent = "Transcode Check — " + (title || "Track");
  body.innerHTML = "<span class='muted'>Analyzing spectrogram...</span>";
  if (window.OverlayManager) window.OverlayManager.openModal(m);
  else m.classList.add("open");
  fetch("/tracks/" + encodeURIComponent(trackId) + "/transcode-check")
    .then(async r => {
      if (!r.ok) {
        const msg = typeof mdExtractFetchError === "function" ? await mdExtractFetchError(r) : ("HTTP " + r.status);
        throw new Error(msg);
      }
      return r.text();
    })
    .then(html => { if (seq === transcodeModalSeq) body.innerHTML = html; })
    .catch((err) => { if (seq === transcodeModalSeq) body.innerHTML = "<span class='badge badge-err'>" + escHtml(err && err.message ? err.message : "Failed to run transcode check.") + "</span>"; });
}

function closeTopModal() {
  if (window.OverlayManager && typeof window.OverlayManager.closeTop === "function") {
    window.OverlayManager.closeTop();
    return;
  }
  const open = document.querySelectorAll(".modal-backdrop.open");
  if (open.length) open[open.length - 1].classList.remove("open");
}

let editAlbumSeq = 0;

function openEditAlbumModal(opts) {
  const modal = document.getElementById("edit-album-modal");
  const form = document.getElementById("edit-album-form");
  if (!modal || !form) return;
  const seq = ++editAlbumSeq;
  mdWireDirtyForm("edit-album-form");
  mdResetFormDirty("edit-album-form");
  form.action = opts.action || "";
  for (const cb of form.querySelectorAll('input[type="checkbox"][name^="clear_"]')) cb.checked = false;
  const setVal = window.mdSetVal;
  setVal("edit-album-redirect", window.location.pathname + window.location.search);
  setVal("edit-album-title", opts.title);
  setVal("edit-album-artist", opts.artist);
  setVal("edit-album-date", opts.date);
  setVal("edit-album-orig-date", opts.origDate);
  setVal("edit-album-label", opts.label);
  setVal("edit-album-catno", opts.catno);
  setVal("edit-album-barcode", opts.barcode);
  setVal("edit-album-type", opts.type);
  setVal("edit-album-discs", opts.discs);
  if (window.OverlayManager) window.OverlayManager.openModal(modal);
  else modal.classList.add("open");
  if (!opts.hasFullMeta && (opts.mbid || opts.trackId)) {
    fetch("/albums/meta?mbid=" + encodeURIComponent(opts.mbid || "") + "&track_id=" + encodeURIComponent(opts.trackId || ""))
      .then(r => r.ok ? r.json() : null)
      .then(meta => {
        if (!meta || seq !== editAlbumSeq) return;
        const setClean = (id, v) => {
          const el = document.getElementById(id);
          if (el && el.dataset.dirty === "1") return;
          setVal(id, v);
        };
        if (meta.title) setClean("edit-album-title", meta.title);
        if (meta.album_artist) setClean("edit-album-artist", meta.album_artist);
        if (meta.date) setClean("edit-album-date", meta.date);
        if (meta.original_date) setClean("edit-album-orig-date", meta.original_date);
        if (meta.label) setClean("edit-album-label", meta.label);
        if (meta.catalog_number) setClean("edit-album-catno", meta.catalog_number);
        if (meta.barcode) setClean("edit-album-barcode", meta.barcode);
        if (meta.release_type) setClean("edit-album-type", meta.release_type);
        if (meta.total_discs > 0) setClean("edit-album-discs", String(meta.total_discs));
      }).catch(() => {});
  }
}

function openEditAlbumModalFromBtn(btn) {
  if (!btn) return;
  openEditAlbumModal({
    hasFullMeta: true,
    action: btn.dataset.action || "",
    title: btn.dataset.title || "",
    artist: btn.dataset.artist || "",
    date: btn.dataset.date || "",
    origDate: btn.dataset.origDate || "",
    label: btn.dataset.label || "",
    catno: btn.dataset.catno || "",
    barcode: btn.dataset.barcode || "",
    type: btn.dataset.type || "",
    discs: btn.dataset.discs || "",
  });
}

window.closeTopModal = closeTopModal;
window.openEditAlbumModal = openEditAlbumModal;
window.openEditAlbumModalFromBtn = openEditAlbumModalFromBtn;
window.openCoverModalFromBtn = openCoverModalFromBtn;
window.openTranscodeModalFromBtn = openTranscodeModalFromBtn;
window.openCoverModal = openCoverModal;
window.loadRemoteCoverProposals = loadRemoteCoverProposals;
window.closeCoverModal = closeCoverModal;
window.openCoverLightbox = openCoverLightbox;
window.closeCoverLightbox = closeCoverLightbox;
window.openInspectModal = openInspectModal;
window.openInspectInline = openInspectInline;
window.openEditTrackModal = openEditTrackModal;
window.fingerprintEditTrack = fingerprintEditTrack;
window.searchEditTrackMB = searchEditTrackMB;
window.saveTrackLyricsOnly = saveTrackLyricsOnly;
window.openBatchTrackModal = openBatchTrackModal;
window.openTranscodeModal = openTranscodeModal;

document.addEventListener("DOMContentLoaded", () => {
  const coverForm = document.getElementById("cover-modal-form");
  if (coverForm && !coverForm.dataset.submitBound) {
    coverForm.dataset.submitBound = "1";
    coverForm.addEventListener("submit", async (ev) => {
      ev.preventDefault();
      const actionUrl = coverForm.getAttribute("action") || coverForm.action;
      if (!actionUrl) return;
      const oldErr = coverForm.querySelector(".modal-htmx-error");
      if (oldErr) oldErr.remove();
      const submitBtn = coverForm.querySelector('button[type="submit"]');
      const origLabel = submitBtn ? submitBtn.textContent : "";
      if (submitBtn) {
        submitBtn.disabled = true;
        submitBtn.textContent = "Saving...";
      }
      try {
        const resp = await fetch(actionUrl, {
          method: "POST",
          body: new FormData(coverForm),
          credentials: "same-origin",
        });
        if (!resp.ok) {
          const msg = typeof mdExtractFetchError === "function" ? await mdExtractFetchError(resp) : ("HTTP " + resp.status);
          const errBanner = document.createElement("div");
          errBanner.className = "modal-htmx-error banner-warn";
          errBanner.style.cssText = "padding:0.45rem 0.65rem;border:1px solid var(--danger);border-radius:var(--radius);margin:0.5rem 0.85rem 0;font-size:0.84rem;color:var(--danger);";
          errBanner.textContent = msg;
          coverForm.prepend(errBanner);
          if (typeof showFlashToast === "function") showFlashToast(msg, true);
          return;
        }
        const bust = "t=" + Date.now();
        const prevSrc = (activeCoverCtx && activeCoverCtx.currentSrc) || "";
        closeCoverModal();
        if (typeof showFlashToast === "function") showFlashToast("Artwork updated.", false);
        if (prevSrc) {
          const baseSrc = prevSrc.split("?")[0];
          for (const img of document.querySelectorAll("img")) {
            const raw = img.getAttribute("src") || "";
            if (raw && raw.split("?")[0] === baseSrc) {
              img.src = raw + (raw.includes("?") ? "&" : "?") + bust;
            }
          }
        }
        const refreshUrl = window.location.pathname + window.location.search;
        if (window.htmx && typeof window.htmx.ajax === "function") {
          window.htmx.ajax("GET", refreshUrl, { target: "#main-content", select: "#main-content", swap: "outerHTML" });
        } else {
          window.location.reload();
        }
      } catch (err) {
        const msg = (err && err.message) ? ("Could not save artwork: " + err.message) : "Could not reach server to save artwork.";
        const errBanner = document.createElement("div");
        errBanner.className = "modal-htmx-error banner-warn";
        errBanner.style.cssText = "padding:0.45rem 0.65rem;border:1px solid var(--danger);border-radius:var(--radius);margin:0.5rem 0.85rem 0;font-size:0.84rem;color:var(--danger);";
        errBanner.textContent = msg;
        coverForm.prepend(errBanner);
        if (typeof showFlashToast === "function") showFlashToast(msg, true);
      } finally {
        if (submitBtn) {
          submitBtn.disabled = false;
          submitBtn.textContent = origLabel || "Save Artwork";
        }
      }
    });
  }
  const dz = document.getElementById("cover-dropzone");
  const fi = document.getElementById("cover-file-input");
  const lbl = document.getElementById("cover-file-label");
  if (fi) {
    fi.addEventListener("change", () => {
      if (fi.files && fi.files[0]) {
        resetCoverSources("file");
        lbl.textContent = fi.files[0].name;
        setCoverPreviewFile(fi.files[0]);
      }
    });
  }
  const urlIn = document.getElementById("cover-url-input");
  if (urlIn) {
    let urlPreviewTimer = null;
    urlIn.addEventListener("input", () => {
      const val = urlIn.value.trim();
      if (val) resetCoverSources("url");
      clearTimeout(urlPreviewTimer);
      urlPreviewTimer = setTimeout(() => {
        const curImg = document.getElementById("cover-modal-current");
        if (!curImg) return;
        if (/^https?:\/\/\S+$/i.test(val)) {
          curImg.onerror = () => { curImg.onerror = null; curImg.src = FALLBACK_COVER; };
          curImg.src = val;
        }
      }, 350);
    });
  }
  if (dz && fi) {
    dz.addEventListener("dragover", (e) => { e.preventDefault(); dz.classList.add("dragover"); });
    dz.addEventListener("dragleave", () => dz.classList.remove("dragover"));
    dz.addEventListener("drop", (e) => {
      e.preventDefault();
      dz.classList.remove("dragover");
      if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
        fi.files = e.dataTransfer.files;
        lbl.textContent = e.dataTransfer.files[0].name;
        setCoverPreviewFile(e.dataTransfer.files[0]);
      }
    });
  }
});
