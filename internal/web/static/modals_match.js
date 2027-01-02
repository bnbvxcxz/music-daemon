let activeReplaceAlbumCtx = { mbid: "", trackId: "" };
let replaceAlbumSearchSeq = 0;

async function mdExtractFetchError(r) {
  const fallback = "HTTP " + r.status;
  try {
    const txt = (await r.text()).trim();
    if (!txt) return fallback;
    try {
      const parsed = JSON.parse(txt);
      if (parsed && (parsed.error || parsed.message)) return String(parsed.error || parsed.message);
    } catch (_) {}
    return txt.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").trim() || fallback;
  } catch (_) {
    return fallback;
  }
}

let mergePreviewSeq = 0;
let lastMergePreviewData = null;

function mdNormalizeTrackTitle(s) {
  return String(s || "").toLowerCase().trim().replace(/\s+/g, " ");
}

function mdAnalyzeMergeCollisions(p) {
  const cols = (p && Array.isArray(p.collisions)) ? p.collisions : [];
  const albums = (p && Array.isArray(p.albums)) ? p.albums : [];
  const mbidSet = new Set();
  for (const a of albums) {
    const m = String((a && a.release_mbid) || "").trim().toLowerCase();
    if (m) mbidSet.add(m);
  }
  const distinctMBIDs = mbidSet.size > 1;
  let duplicateCount = 0;
  let conflictCount = 0;
  const rows = cols.map(c => {
    const rawTitles = Array.isArray(c.titles) ? c.titles.map(t => String(t || "").trim()).filter(Boolean) : [];
    const normSet = new Set(rawTitles.map(mdNormalizeTrackTitle).filter(Boolean));
    const isDuplicate = rawTitles.length > 1 && normSet.size === 1;
    if (isDuplicate) duplicateCount++;
    else conflictCount++;
    return { disc: c.disc, track: c.track, isDuplicate, titles: rawTitles };
  });
  const looksLikeDuplicate = cols.length > 0 && duplicateCount > 0 && duplicateCount >= conflictCount;
  return { total: cols.length, duplicateCount, conflictCount, distinctMBIDs, looksLikeDuplicate, rows };
}

function buildMergeCollisionWarningHTML(p) {
  const info = mdAnalyzeMergeCollisions(p);
  if (!info.total) return "";
  let html = '<div class="banner-warn" style="padding:0.55rem 0.7rem;border:1px solid var(--warn);border-radius:var(--radius);margin-bottom:0.45rem;font-size:0.83rem;">';
  if (info.looksLikeDuplicate) {
    html += '<div><strong style="color:var(--warn);">Looks like duplicate copies of the same album</strong> ('
      + info.duplicateCount + "/" + info.total + " tracks match) — keep one copy instead of merging.</div>";
  } else {
    html += '<div><strong style="color:var(--warn);">Disc/Track Collisions (' + info.total + "):</strong> "
      + info.conflictCount + " conflicting track number(s)"
      + (info.duplicateCount > 0 ? ", " + info.duplicateCount + " duplicate track(s)" : "")
      + " — consider enabling <em>Auto-renumber discs sequentially</em>.</div>";
  }
  if (info.distinctMBIDs) {
    html += '<div class="muted" style="margin-top:0.2rem;">Selected folders have different Release MBIDs.</div>';
  }
  const summaryParts = [];
  if (info.duplicateCount > 0) summaryParts.push(info.duplicateCount + " duplicate track" + (info.duplicateCount === 1 ? "" : "s"));
  if (info.conflictCount > 0) summaryParts.push(info.conflictCount + " conflicting track number" + (info.conflictCount === 1 ? "" : "s"));
  html += '<details style="margin-top:0.35rem;"><summary style="cursor:pointer;">Show details (' + summaryParts.join(", ") + ")</summary>"
    + '<ul style="list-style:none;padding:0.3rem 0 0;margin:0;max-height:160px;overflow:auto;display:flex;flex-direction:column;gap:0.2rem;">';
  for (const r of info.rows) {
    const pos = "D" + r.disc + "-T" + r.track;
    const desc = r.isDuplicate
      ? escHtml(r.titles[0] || "(untitled)") + ' <span class="muted">(duplicate)</span>'
      : r.titles.map(t => escHtml(t || "(untitled)")).join(" vs ");
    html += "<li><code>" + pos + "</code> · " + desc + "</li>";
  }
  html += "</ul></details></div>";
  return html;
}
window.buildMergeCollisionWarningHTML = buildMergeCollisionWarningHTML;

function renderMergePreview() {
  const prevBox = document.getElementById("merge-preview-box");
  const p = lastMergePreviewData;
  if (!prevBox || !p) return;
  const form = document.getElementById("merge-modal-form");
  const autoDiscs = !!(form && form.querySelector('input[name="auto_discs"]')?.checked);
  let html = '<div class="table-wrap" style="margin-bottom:0.55rem;"><table><thead><tr><th>Album</th><th>Folder</th><th>Format</th><th>Artist</th><th>Year</th><th>Tracks</th><th>Discs</th>'
    + (autoDiscs ? '<th>Result Disc</th>' : '')
    + '<th>RO</th><th style="width:2.5rem;"></th></tr></thead><tbody>';
  const albums = p.albums || [];
  for (let idx = 0; idx < albums.length; idx++) {
    const a = albums[idx];
    html += "<tr><td><strong>" + escHtml(a.title) + "</strong>" + (a.release_mbid ? '<div class="muted"><code>' + escHtml(a.release_mbid) + "</code></div>" : "") + "</td>"
      + '<td class="muted"><code>' + escHtml(a.folder_path || "-") + "</code></td>"
      + "<td>" + (a.format ? '<span class="badge">' + escHtml(a.format) + "</span>" : "-") + "</td>"
      + '<td class="muted">' + escHtml(a.album_artist) + "</td>"
      + "<td>" + (a.year || "-") + "</td>"
      + "<td>" + a.track_count + "</td>"
      + "<td>" + escHtml(a.disc_range || "-") + "</td>"
      + (autoDiscs ? '<td><span class="badge badge-ok">Disc ' + (idx + 1) + "</span></td>" : "")
      + "<td>" + (a.read_only_cnt > 0 ? '<span class="badge badge-warn">' + a.read_only_cnt + "</span>" : "0") + "</td>"
      + '<td><button type="button" data-merge-remove="' + Number(a.first_track_id) + '" title="Remove from merge" style="min-height:0;padding:0.1rem 0.4rem;">✕</button></td></tr>';
  }
  html += "</tbody></table></div>";
  html += '<div class="actions" style="margin-bottom:0.45rem;">'
    + '<span class="badge">Total: ' + p.total_tracks + " tracks</span>"
    + (p.read_only_tracks > 0 ? '<span class="badge badge-warn">' + p.read_only_tracks + " read-only (DB-only merge)</span>" : "")
    + (p.remote_note ? '<span class="badge">' + escHtml(p.remote_note) + "</span>" : "")
    + "</div>";
  if (autoDiscs && p.read_only_tracks > 0) {
    html += '<div class="banner-warn" style="padding:0.5rem 0.65rem;border:1px solid var(--warn);border-radius:var(--radius);margin-bottom:0.45rem;font-size:0.83rem;">'
      + '<strong style="color:var(--warn);">Read-only tracks skipped with Auto-renumber discs:</strong> '
      + p.read_only_tracks + ' read-only track(s) will not be merged or renumbered when Auto-renumber discs is checked. Uncheck Auto-renumber discs for a DB-only merge of read-only tracks.</div>';
  }
  html += buildMergeCollisionWarningHTML(p);
  prevBox.innerHTML = html;
}

function loadMergePreview(ids, compareMbid) {
  const prevBox = document.getElementById("merge-preview-box");
  if (!prevBox) return;
  const seq = ++mergePreviewSeq;
  lastMergePreviewData = null;
  prevBox.innerHTML = '<span class="muted">Loading merge preview...</span>';
  fetch("/library/merge/preview?album_ids=" + encodeURIComponent(ids.join(",")) + "&compare_mbid=" + encodeURIComponent(compareMbid || ""))
    .then(async r => {
      if (!r.ok) throw new Error(await mdExtractFetchError(r));
      return r.json();
    })
    .then(p => {
      if (seq !== mergePreviewSeq) return;
      lastMergePreviewData = p;
      renderMergePreview();
      if (!compareMbid) {
        if (p.suggested_title) document.getElementById("merge-target-title").value = p.suggested_title;
        if (p.suggested_artist) document.getElementById("merge-target-artist").value = p.suggested_artist;
        if (p.suggested_mbid) document.getElementById("merge-target-mbid").value = p.suggested_mbid;
      }
    })
    .catch((err) => {
      if (seq !== mergePreviewSeq) return;
      const msg = (err && err.message) ? err.message : "Could not load merge preview.";
      prevBox.innerHTML = '<span class="badge badge-err">' + escHtml(msg) + '</span>';
    });
}

function removeFromMerge(firstTrackId) {
  const target = String(firstTrackId);
  for (const c of document.querySelectorAll(".album-card.selected")) {
    if (String(c.dataset.trackId) === target) c.classList.remove("selected");
  }
  for (const cb of document.querySelectorAll(".album-select")) {
    if (String(cb.value) === target) cb.checked = false;
  }
  const box = document.getElementById("merge-modal-ids");
  const curIds = box ? Array.from(box.querySelectorAll('input[name="album_ids"]')).map(el => el.value).filter(Boolean) : [];
  const nextIds = curIds.filter(id => String(id) !== target);
  const bar = document.getElementById("album-bulk-bar");
  if (bar && (bar.dataset.selectedIds || "").split(",").filter(Boolean).length > 0 && window.syncAlbumSelection) {
    window.syncAlbumSelection();
  }
  if (!nextIds.length) {
    const mm = document.getElementById("merge-modal");
    if (window.OverlayManager) window.OverlayManager.closeElement(mm);
    else if (mm) mm.classList.remove("open");
    return;
  }
  if (box) {
    box.innerHTML = "";
    for (const id of nextIds) {
      const inp = document.createElement("input");
      inp.type = "hidden"; inp.name = "album_ids"; inp.value = id;
      box.appendChild(inp);
    }
  }
  const mbid = document.getElementById("merge-target-mbid")?.value || "";
  loadMergePreview(nextIds, mbid);
}

function refreshMergePreview() {
  const box = document.getElementById("merge-modal-ids");
  const ids = box ? Array.from(box.querySelectorAll('input[name="album_ids"]')).map(el => el.value).filter(Boolean) : [];
  const mbid = document.getElementById("merge-target-mbid")?.value || "";
  if (ids.length) loadMergePreview(ids, mbid);
}

function openMergeModal() {
  const bar = document.getElementById("album-bulk-bar");
  const ids = (bar?.dataset.selectedIds || "").split(",").filter(Boolean);
  if (!ids.length) return;
  openMergeModalForIDs(ids, bar.dataset.firstTitle || "", bar.dataset.firstArtist || "", bar.dataset.firstMbid || "", false);
}

function openMergeModalForIDs(ids, title, artist, mbid, autoDiscs) {
  if (!ids || !ids.length) return;
  const box = document.getElementById("merge-modal-ids");
  if (!box) return;
  box.innerHTML = "";
  for (const id of ids) {
    const inp = document.createElement("input");
    inp.type = "hidden"; inp.name = "album_ids"; inp.value = id;
    box.appendChild(inp);
  }
  const titleEl = document.getElementById("merge-target-title");
  if (titleEl) titleEl.value = title || "";
  const artistEl = document.getElementById("merge-target-artist");
  if (artistEl) artistEl.value = artist || "";
  const mbidEl = document.getElementById("merge-target-mbid");
  if (mbidEl) mbidEl.value = mbid || "";
  const form = document.getElementById("merge-modal-form");
  const autoCb = form ? form.querySelector('input[name="auto_discs"]') : null;
  if (autoCb) {
    autoCb.checked = !!autoDiscs;
    if (!autoCb.dataset.previewBound) {
      autoCb.dataset.previewBound = "1";
      autoCb.addEventListener("change", renderMergePreview);
    }
  }
  const redirEl = document.getElementById("merge-modal-redirect");
  if (redirEl) redirEl.value = window.location.pathname + window.location.search;
  const modal = document.getElementById("merge-modal");
  if (window.OverlayManager) window.OverlayManager.openModal(modal);
  else if (modal) modal.classList.add("open");
  loadMergePreview(ids, mbid || "");
}
window.openMergeModalForIDs = openMergeModalForIDs;

function openSplitModal() {
  const bar = document.getElementById("track-bulk-bar");
  const ids = (bar?.dataset.selectedIds || "").split(",").filter(Boolean);
  if (!ids.length) return;
  const box = document.getElementById("split-modal-ids");
  box.innerHTML = "";
  for (const id of ids) {
    const inp = document.createElement("input");
    inp.type = "hidden"; inp.name = "track_ids"; inp.value = id;
    box.appendChild(inp);
  }
  const preview = document.getElementById("split-modal-tracks-preview");
  if (preview) {
    const items = ids.map(id => {
      const cb = document.querySelector('.track-select[value="' + CSS.escape(String(id)) + '"]');
      const row = cb ? cb.closest("tr") : null;
      const title = row?.dataset.ctxTitle || row?.querySelector("td:nth-child(3)")?.textContent?.trim() || ("Track #" + id);
      const artist = row?.dataset.ctxArtist || "";
      return `<li><strong>${escHtml(title)}</strong>${artist ? ` <span class="muted">· ${escHtml(artist)}</span>` : ""}</li>`;
    });
    preview.innerHTML = `<div style="margin-bottom:0.35rem;"><span class="badge">${ids.length} track${ids.length === 1 ? "" : "s"} selected</span></div>`
      + `<ul style="margin:0;padding-left:1.1rem;max-height:130px;overflow-y:auto;font-size:0.84rem;">${items.join("")}</ul>`;
  }
  const sm = document.getElementById("split-modal");
  const red = document.getElementById("split-modal-redirect");
  if (red) red.value = window.location.pathname + window.location.search;
  if (window.OverlayManager) window.OverlayManager.openModal(sm);
  else if (sm) sm.classList.add("open");
}

function collectLocalAlbumContext() {
  const seen = new Set();
  for (const el of document.querySelectorAll('[data-ctx-type="album"]')) {
    const t = (el.dataset.ctxAlbum || el.dataset.album || el.dataset.title || "").trim();
    if (t) seen.add(t);
    if (seen.size >= 12) break;
  }
  return Array.from(seen).join("|");
}

function cancelArtistModalSearch(resultsId) {
  const resEl = document.getElementById(resultsId || "match-artist-mb-results");
  if (!resEl) return;
  const prevTimer = mdArtistSearchTimers.get(resEl);
  if (prevTimer) {
    clearTimeout(prevTimer);
    mdArtistSearchTimers.delete(resEl);
  }
  const prevCtrl = mdArtistSearchControllers.get(resEl);
  if (prevCtrl) {
    try { prevCtrl.abort(); } catch (_) {}
    mdArtistSearchControllers.delete(resEl);
  }
  const seq = (parseInt(resEl.dataset.mdArtistSeq || "0", 10) || 0) + 1;
  resEl.dataset.mdArtistSeq = String(seq);
}
window.cancelArtistModalSearch = cancelArtistModalSearch;

function openMatchArtistModal(artistName, albumsStr, existingMBID) {
  const modal = document.getElementById("match-artist-modal");
  if (!modal) return;
  cancelArtistModalSearch("match-artist-mb-results");
  const setVal = window.mdSetVal;
  const cleanName = /^unknown artist$/i.test((artistName || "").trim()) ? "" : artistName;
  setVal("match-artist-current", artistName);
  setVal("match-artist-query", cleanName);
  setVal("match-artist-canonical", cleanName);
  setVal("match-artist-mbid", existingMBID || "");
  setVal("match-artist-redirect", window.location.pathname + window.location.search);
  const rmBtn = document.getElementById("match-artist-remove-btn");
  if (rmBtn) {
    const linked = !!(existingMBID && String(existingMBID).trim());
    rmBtn.style.display = linked ? "" : "none";
    rmBtn.disabled = !linked;
  }
  const res = document.getElementById("match-artist-mb-results");
  if (res) res.innerHTML = "";
  const albums = (albumsStr || "").trim() || collectLocalAlbumContext();
  modal.dataset.albums = albums;
  if (window.OverlayManager) window.OverlayManager.openModal(modal);
  else modal.classList.add("open");
  if ((cleanName || "").trim()) {
    searchArtistForModal("match-artist-query", "match-artist-mb-results", "match-artist-mbid", "match-artist-canonical", { albums, autoFill: true });
  }
}

function updateArtistMergeMBIDWarning() {
  const list = document.getElementById("artist-merge-sources-list");
  const warnBox = document.getElementById("artist-merge-mbid-warning");
  if (!list || !warnBox) return;
  const byMBID = new Map();
  for (const cb of list.querySelectorAll('input[name="source_artists"]:checked')) {
    const mbid = (cb.dataset.mbid || "").trim().toLowerCase();
    if (!mbid) continue;
    if (!byMBID.has(mbid)) byMBID.set(mbid, []);
    byMBID.get(mbid).push(cb.value);
  }
  if (byMBID.size > 1) {
    const parts = Array.from(byMBID.entries()).map(([uuid, owners]) => owners.join(", ") + " (" + uuid + ")");
    warnBox.style.display = "block";
    warnBox.textContent = "Warning: Selected artists carry conflicting MusicBrainz IDs: " + parts.join(" vs ") + ". Merging will collapse distinct artists.";
  } else {
    warnBox.style.display = "none";
    warnBox.textContent = "";
  }
}

function updateArtistMergeSourceHeader(list) {
  if (!list) return;
  const hdr = list.querySelector(".artist-merge-sources-hdr");
  const count = list.querySelectorAll('input[name="source_artists"]').length;
  if (hdr) hdr.textContent = "Source artists to merge (" + count + "):";
}

function appendArtistMergeSourceRow(list, info) {
  if (!list || !info) return false;
  const name = String(info.name || "").trim();
  if (!name) return false;
  const norm = name.toLowerCase();
  for (const existing of list.querySelectorAll('input[name="source_artists"]')) {
    if (String(existing.value || "").trim().toLowerCase() === norm) {
      existing.checked = true;
      updateArtistMergeMBIDWarning();
      return false;
    }
  }
  const mbid = String(info.mbid || "").trim();
  const row = document.createElement("div");
  row.style.cssText = "display:flex;align-items:center;gap:0.45rem;flex-wrap:wrap;margin-bottom:0.25rem;";
  const cb = document.createElement("input");
  cb.type = "checkbox";
  cb.name = "source_artists";
  cb.value = name;
  cb.checked = true;
  cb.dataset.mbid = mbid;
  cb.addEventListener("change", updateArtistMergeMBIDWarning);
  const lbl = document.createElement("span");
  lbl.textContent = name;
  row.append(cb, lbl);
  if (info.albums || info.tracks) {
    const cnt = document.createElement("span");
    cnt.className = "muted";
    cnt.style.fontSize = "0.78rem";
    cnt.textContent = "(" + (info.albums || 0) + " albums · " + (info.tracks || 0) + " tracks)";
    row.appendChild(cnt);
  }
  const mbBadge = document.createElement("span");
  if (mbid) {
    mbBadge.className = "badge";
    mbBadge.innerHTML = "<code>" + escHtml(mbid) + "</code>";
  } else {
    mbBadge.className = "badge badge-warn";
    mbBadge.textContent = "Unmatched";
  }
  row.appendChild(mbBadge);
  list.appendChild(row);
  updateArtistMergeSourceHeader(list);
  updateArtistMergeMBIDWarning();
  return true;
}

let mdLocalMergeSearchTimer = null;
let mdLocalMergeSearchCtrl = null;

function searchLocalArtistsForMerge(query) {
  const resEl = document.getElementById("artist-merge-local-results");
  const list = document.getElementById("artist-merge-sources-list");
  if (!resEl || !list) return;
  if (mdLocalMergeSearchTimer) {
    clearTimeout(mdLocalMergeSearchTimer);
    mdLocalMergeSearchTimer = null;
  }
  if (mdLocalMergeSearchCtrl) {
    mdLocalMergeSearchCtrl.abort();
    mdLocalMergeSearchCtrl = null;
  }
  const q = String(query || "").trim();
  if (!q) {
    resEl.innerHTML = "";
    return;
  }
  resEl.innerHTML = '<span class="muted"><span class="md-spinner"></span>Searching local artists…</span>';
  mdLocalMergeSearchTimer = setTimeout(() => {
    mdLocalMergeSearchTimer = null;
    const ctrl = typeof AbortController === "function" ? new AbortController() : null;
    mdLocalMergeSearchCtrl = ctrl;
    const fetchOpts = ctrl ? { signal: ctrl.signal } : {};
    fetch("/match/search?kind=local_artist&q=" + encodeURIComponent(q), fetchOpts)
      .then(async r => {
        if (!r.ok) throw new Error(await mdExtractFetchError(r));
        return r.json();
      })
      .then(data => {
        const items = (data && Array.isArray(data.artists)) ? data.artists : [];
        resEl.innerHTML = "";
        if (!items.length) {
          resEl.innerHTML = '<span class="muted" style="font-size:0.82rem;">No matching local artists found.</span>';
          return;
        }
        const ul = document.createElement("ul");
        ul.className = "match-list";
        ul.style.cssText = "list-style:none;padding:0;margin:0;display:flex;flex-direction:column;gap:0.25rem;max-height:180px;overflow:auto;";
        items.forEach(a => {
          const li = document.createElement("li");
          const btn = document.createElement("button");
          btn.type = "button";
          btn.style.cssText = "width:100%;text-align:left;display:flex;align-items:center;justify-content:space-between;gap:0.5rem;flex-wrap:wrap;";
          const left = document.createElement("span");
          left.textContent = a.name;
          const right = document.createElement("span");
          right.style.cssText = "display:inline-flex;align-items:center;gap:0.35rem;font-size:0.78rem;";
          const cnt = document.createElement("span");
          cnt.className = "muted";
          cnt.textContent = (a.albums || 0) + " albums · " + (a.tracks || 0) + " tracks";
          const badge = document.createElement("span");
          if (a.mbid) {
            badge.className = "badge";
            badge.innerHTML = "<code>" + escHtml(a.mbid) + "</code>";
          } else {
            badge.className = "badge badge-warn";
            badge.textContent = "Unmatched";
          }
          right.append(cnt, badge);
          btn.append(left, right);
          btn.addEventListener("click", () => {
            appendArtistMergeSourceRow(list, a);
            const inp = document.getElementById("artist-merge-local-query");
            if (inp) inp.value = "";
            resEl.innerHTML = "";
          });
          li.appendChild(btn);
          ul.appendChild(li);
        });
        resEl.appendChild(ul);
      })
      .catch(err => {
        if (err && err.name === "AbortError") return;
        resEl.innerHTML = '<span class="badge badge-err">' + escHtml(err.message || "Search failed") + "</span>";
      });
  }, 200);
}

document.addEventListener("input", ev => {
  const target = ev.target;
  if (target && target.id === "artist-merge-local-query") {
    searchLocalArtistsForMerge(target.value);
  }
});

function openArtistMergeModal(sources, targetName, targetMBID, sourceMBIDs, sourceDetails) {
  const modal = document.getElementById("artist-merge-modal");
  const list = document.getElementById("artist-merge-sources-list");
  if (!modal || !list) return;
  list.innerHTML = "";
  const uniq = Array.from(new Set((sources || []).map(s => String(s || "").trim()).filter(Boolean)));
  const detailByName = new Map();
  if (Array.isArray(sourceDetails)) {
    for (const d of sourceDetails) {
      if (d && d.name) detailByName.set(String(d.name).trim(), d);
    }
  } else if (Array.isArray(sourceMBIDs)) {
    sources.forEach((s, idx) => {
      const k = String(s || "").trim();
      if (k && !detailByName.has(k)) detailByName.set(k, { name: k, mbid: String(sourceMBIDs[idx] || "").trim() });
    });
  }
  const hdr = document.createElement("div");
  hdr.className = "muted artist-merge-sources-hdr";
  hdr.style.marginBottom = "0.35rem";
  hdr.textContent = "Source artists to merge (" + uniq.length + "):";
  list.appendChild(hdr);
  uniq.forEach((name) => {
    const info = detailByName.get(name) || { name };
    appendArtistMergeSourceRow(list, Object.assign({ name }, info));
  });
  updateArtistMergeMBIDWarning();
  const redirEl = document.getElementById("artist-merge-redirect");
  if (redirEl) redirEl.value = window.location.pathname + window.location.search;
  const tn = document.getElementById("artist-merge-target-name");
  if (tn) tn.value = targetName || uniq[0] || "";
  const tm = document.getElementById("artist-merge-target-mbid");
  if (tm) tm.value = targetMBID || "";
  const lq = document.getElementById("artist-merge-local-query");
  if (lq) lq.value = "";
  const lr = document.getElementById("artist-merge-local-results");
  if (lr) lr.innerHTML = "";
  const res = document.getElementById("artist-merge-mb-results");
  if (res) res.innerHTML = "";
  if (window.OverlayManager) window.OverlayManager.openModal(modal);
  else modal.classList.add("open");
}

function openSelectedArtistsMergeModal() {
  const checked = Array.from(document.querySelectorAll(".artist-lib-select:checked"));
  if (!checked.length) {
    if (window.showFlashToast) window.showFlashToast("Select one or more artists first.", true);
    return;
  }
  const names = checked.map(cb => cb.value);
  const mbids = checked.map(cb => cb.dataset.mbid || "").filter(Boolean);
  const details = checked.map(cb => ({
    name: cb.value,
    mbid: cb.dataset.mbid || "",
    albums: parseInt(cb.dataset.albums || "0", 10) || 0,
    tracks: parseInt(cb.dataset.tracks || "0", 10) || 0
  }));
  const mbid = mbids[0] || "";
  openArtistMergeModal(names, names[0], mbid, mbids, details);
}

const mdArtistSearchTimers = new WeakMap();
const mdArtistSearchControllers = new WeakMap();

function searchArtistForModal(queryInputId, resultsId, mbidInputId, nameInputId, opts) {
  const qEl = document.getElementById(queryInputId);
  const resEl = document.getElementById(resultsId);
  if (!qEl || !resEl) return;
  cancelArtistModalSearch(resultsId);
  const q = (qEl.value || "").trim();
  if (!q || /^unknown artist$/i.test(q)) {
    resEl.innerHTML = "<span class='muted'>Enter an artist name to search MusicBrainz.</span>";
    return;
  }
  const seq = parseInt(resEl.dataset.mdArtistSeq || "1", 10) || 1;
  const modal = resEl.closest(".modal-backdrop");
  const albums = (opts && opts.albums) || (modal && modal.dataset.albums) || "";
  const attempt = (opts && opts.attempt) || 0;
  resEl.innerHTML = attempt > 0
    ? '<span class="muted"><span class="md-spinner"></span>Queued — waiting on MusicBrainz…</span>'
    : '<span class="muted"><span class="md-spinner"></span>Searching MusicBrainz…</span>';
  const ctrl = typeof AbortController === "function" ? new AbortController() : null;
  if (ctrl) mdArtistSearchControllers.set(resEl, ctrl);
  const debounceMs = attempt > 0 ? 900 : Math.max(250, Number(opts && opts.debounceMs) || 250);
  const timer = setTimeout(() => {
    mdArtistSearchTimers.delete(resEl);
    if (resEl.dataset.mdArtistSeq !== String(seq)) return;
    let url = "/match/search?kind=artist&q=" + encodeURIComponent(q);
    if (albums) url += "&albums=" + encodeURIComponent(albums);
    const fetchOpts = ctrl ? { signal: ctrl.signal } : {};
    fetch(url, fetchOpts)
      .then(async r => {
        if (!r.ok && r.status !== 202) throw new Error(await mdExtractFetchError(r));
        return r.json();
      })
      .then(data => {
        if (resEl.dataset.mdArtistSeq !== String(seq)) return;
        if (data && data.status === "loading") {
          if (attempt >= 12) {
            throw new Error("MusicBrainz search timed out while queued.");
          }
          searchArtistForModal(queryInputId, resultsId, mbidInputId, nameInputId, Object.assign({}, opts, { attempt: attempt + 1 }));
          return;
        }
        const items = (data && data.artists) || [];
        const splitTerms = (data && Array.isArray(data.split_terms)) ? data.split_terms : [];
        const groups = (data && Array.isArray(data.groups)) ? data.groups : [];
        const appendSplitChips = () => {
          if (splitTerms.length <= 1) return;
          const wrap = document.createElement("div");
          wrap.className = "mb-split-chips";
          wrap.style.cssText = "display:flex;flex-wrap:wrap;align-items:center;gap:0.35rem;margin-bottom:0.5rem;";
          const lbl = document.createElement("span");
          lbl.className = "muted";
          lbl.style.fontSize = "0.78rem";
          lbl.textContent = "Search individual artist:";
          wrap.appendChild(lbl);
          splitTerms.forEach((term) => {
            const chip = document.createElement("button");
            chip.type = "button";
            chip.className = "btn btn-compact";
            chip.textContent = term;
            chip.addEventListener("click", () => {
              qEl.value = term;
              searchArtistForModal(queryInputId, resultsId, mbidInputId, nameInputId, Object.assign({}, opts, { attempt: 0, debounceMs: 50 }));
            });
            wrap.appendChild(chip);
          });
          resEl.appendChild(wrap);
        };
        const renderArtistRow = (a) => {
          const row = document.createElement("div");
          row.style.cssText = "display:flex;justify-content:space-between;align-items:center;gap:0.65rem;padding:0.4rem 0;border-bottom:1px solid var(--border);";
          const left = document.createElement("div");
          left.style.cssText = "display:flex;align-items:center;gap:0.55rem;min-width:0;flex:1;";
          if (a.photo_url) {
            const img = document.createElement("img");
            img.src = a.photo_url;
            img.alt = "";
            img.style.cssText = "width:40px;height:40px;aspect-ratio:1;object-fit:cover;border-radius:6px;flex-shrink:0;background:var(--border);";
            img.onerror = function () { this.style.visibility = "hidden"; };
            left.appendChild(img);
          }
          const textWrap = document.createElement("div");
          textWrap.style.cssText = "min-width:0;flex:1;";
          const titleLine = document.createElement("div");
          titleLine.style.cssText = "display:flex;align-items:center;gap:0.35rem;flex-wrap:wrap;";
          const strong = document.createElement("strong");
          if (a.mbid) {
            const previewLink = document.createElement("a");
            previewLink.href = "/artists/mbz/" + encodeURIComponent(a.mbid);
            previewLink.target = "_blank";
            previewLink.rel = "noopener noreferrer";
            previewLink.textContent = a.name || "";
            previewLink.addEventListener("click", (e) => e.stopPropagation());
            strong.appendChild(previewLink);
          } else {
            strong.textContent = a.name || "";
          }
          titleLine.appendChild(strong);
          if (a.mbid) {
            const mbLink = document.createElement("a");
            mbLink.href = "https://musicbrainz.org/artist/" + encodeURIComponent(a.mbid);
            mbLink.target = "_blank";
            mbLink.rel = "noopener noreferrer";
            mbLink.className = "muted";
            mbLink.style.fontSize = "0.74rem";
            mbLink.textContent = "MB ↗";
            mbLink.addEventListener("click", (e) => e.stopPropagation());
            titleLine.appendChild(mbLink);
          }
          if (a.type) {
            const b = document.createElement("span");
            b.className = "badge";
            b.textContent = a.type;
            titleLine.appendChild(b);
          }
          const metaLine = document.createElement("div");
          metaLine.className = "muted";
          metaLine.style.fontSize = "0.78rem";
          const meta = [];
          if (a.disambiguation) meta.push(a.disambiguation);
          if (a.country) meta.push(a.country);
          if (a.release_group_count) meta.push(a.release_group_count + " release group(s)");
          if (a.matched_albums) meta.push(a.matched_albums + " local album match");
          if (Array.isArray(a.aliases) && a.aliases.length) meta.push("Aliases: " + a.aliases.slice(0, 3).join(", "));
          metaLine.textContent = meta.join(" · ");
          textWrap.append(titleLine, metaLine);
          left.appendChild(textWrap);
          const btn = document.createElement("button");
          btn.type = "button";
          btn.textContent = "Use";
          btn.addEventListener("click", () => {
            const mbEl = document.getElementById(mbidInputId);
            if (mbEl) mbEl.value = a.mbid || "";
            if (nameInputId) {
              const nEl = document.getElementById(nameInputId);
              if (nEl) nEl.value = a.name || "";
            }
          });
          row.append(left, btn);
          resEl.appendChild(row);
        };
        if (!items.length) {
          resEl.innerHTML = "";
          appendSplitChips();
          const empty = document.createElement("span");
          empty.className = "muted";
          empty.textContent = splitTerms.length > 1
            ? "No exact match for the full credit. Pick a constituent artist above to search."
            : "No MusicBrainz artist matches found.";
          resEl.appendChild(empty);
          return;
        }
        resEl.innerHTML = "";
        appendSplitChips();
        if (opts && opts.autoFill && data.unambiguous && items[0]) {
          const mbEl = document.getElementById(mbidInputId);
          if (mbEl) mbEl.value = items[0].mbid || "";
          if (nameInputId) {
            const nEl = document.getElementById(nameInputId);
            if (nEl && items[0].name) nEl.value = items[0].name;
          }
          const note = document.createElement("div");
          note.className = "badge badge-ok";
          note.style.marginBottom = "0.4rem";
          note.textContent = "Auto-matched best candidate" + (items[0].matched_albums ? " (" + items[0].matched_albums + " local album match)" : "") + " — select below to override";
          resEl.appendChild(note);
        }
        if (groups.length > 0) {
          groups.forEach((g) => {
            const hdr = document.createElement("div");
            hdr.className = "muted";
            hdr.style.cssText = "font-size:0.78rem;font-weight:600;margin:0.45rem 0 0.15rem 0;";
            hdr.textContent = g.term || "";
            resEl.appendChild(hdr);
            if (g.error) {
              const gErr = document.createElement("span");
              gErr.className = "badge badge-err";
              gErr.textContent = g.error;
              resEl.appendChild(gErr);
            } else if (Array.isArray(g.artists)) {
              g.artists.slice(0, 4).forEach(renderArtistRow);
            }
          });
        } else {
          items.slice(0, 6).forEach(renderArtistRow);
        }
      })
      .catch((err) => {
        if ((err && err.name === "AbortError") || resEl.dataset.mdArtistSeq !== String(seq)) return;
        const msg = (err && err.message) ? err.message : "MusicBrainz search failed.";
        resEl.innerHTML = "";
        const errSpan = document.createElement("span");
        errSpan.className = "badge badge-err";
        errSpan.textContent = msg;
        const retryBtn = document.createElement("button");
        retryBtn.type = "button";
        retryBtn.textContent = "Retry";
        retryBtn.style.marginLeft = "0.5rem";
        retryBtn.addEventListener("click", () => {
          searchArtistForModal(queryInputId, resultsId, mbidInputId, nameInputId, Object.assign({}, opts, { attempt: 0, debounceMs: 50 }));
        });
        resEl.append(errSpan, retryBtn);
      });
  }, debounceMs);
  mdArtistSearchTimers.set(resEl, timer);
}

if (!window.__mdMatchArtistDelegated) {
  window.__mdMatchArtistDelegated = true;
  document.addEventListener("click", (e) => {
    const btn = e.target.closest(".js-match-artist-btn");
    if (btn) {
      openMatchArtistModal(btn.dataset.artist || "", btn.dataset.albums || "", btn.dataset.mbid || "");
      return;
    }
    const mergeBtn = e.target.closest(".js-suggested-merge-btn");
    if (mergeBtn) {
      const sources = (mergeBtn.dataset.sources || "").split("|").map(s => s.trim()).filter(Boolean);
      const sourceMBIDs = (mergeBtn.dataset.sourceMbids || "").split("|").map(s => s.trim()).filter(Boolean);
      openArtistMergeModal(sources, mergeBtn.dataset.target || "", mergeBtn.dataset.mbid || "", sourceMBIDs);
    }
  });
}

function openReplaceTrackModal(tid, title) {
  const modal = document.getElementById("replace-track-modal");
  if (!modal) return;
  const h = document.getElementById("replace-track-heading");
  if (h) h.textContent = "Replace Track: " + (title || tid);
  const f1 = document.getElementById("replace-track-reacquire-form");
  const f2 = document.getElementById("replace-track-upload-form");
  const curLoc = window.location.pathname + window.location.search;
  const r1 = document.getElementById("replace-track-redirect-reacquire");
  const r2 = document.getElementById("replace-track-redirect-upload");
  if (r1) r1.value = curLoc;
  if (r2) r2.value = curLoc;
  if (f1) f1.action = "/tracks/" + encodeURIComponent(tid) + "/replace";
  if (f2) f2.action = "/tracks/" + encodeURIComponent(tid) + "/replace";
  const sBtn = document.getElementById("replace-search-btn");
  const cList = document.getElementById("replace-candidates-list");
  if (cList) cList.innerHTML = "";
  if (sBtn) {
    sBtn.setAttribute("hx-get", "/tracks/" + encodeURIComponent(tid) + "/replace/candidates?redirect=" + encodeURIComponent(curLoc));
    if (window.htmx) window.htmx.process(sBtn);
  }
  if (window.OverlayManager) window.OverlayManager.openModal(modal);
  else modal.classList.add("open");
}

function openReplaceAlbumModal(mbid, tid, title, artist) {
  const modal = document.getElementById("replace-album-modal");
  if (!modal) return;
  replaceAlbumSearchSeq++;
  activeReplaceAlbumCtx = { mbid: mbid || "", trackId: tid || "" };
  const h = document.getElementById("replace-album-heading");
  if (h) h.textContent = "Replace / Upgrade Album: " + (title || mbid || tid);
  const qInp = document.getElementById("replace-album-query");
  const cleanArtist = /^unknown artist$/i.test((artist || "").trim()) ? "" : artist;
  const cleanTitle = /^unknown album$/i.test((title || "").trim()) ? "" : title;
  const initialQ = [cleanArtist || "", cleanTitle || ""].filter(Boolean).join(" ").trim();
  if (qInp) qInp.value = initialQ;
  const autoQ = document.getElementById("replace-album-auto-query");
  if (autoQ) autoQ.value = initialQ;
  if (qInp && !qInp.dataset.mdQueryWired) {
    qInp.dataset.mdQueryWired = "1";
    qInp.addEventListener("input", () => {
      const aq = document.getElementById("replace-album-auto-query");
      if (aq) aq.value = qInp.value;
    });
    qInp.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        ev.preventDefault();
        runReplaceAlbumSearch();
      }
    });
  }
  const list = document.getElementById("replace-album-candidates-list");
  if (list) list.innerHTML = "";
  const base = mbid ? ("/releases/mbz/" + encodeURIComponent(mbid)) : ("/albums/local/" + encodeURIComponent(tid));
  const form = document.getElementById("replace-album-auto-form");
  if (form) {
    form.action = base + "/replace";
    if (!form.dataset.mdQueryWired) {
      form.dataset.mdQueryWired = "1";
      form.addEventListener("submit", () => {
        const aq = document.getElementById("replace-album-auto-query");
        const qi = document.getElementById("replace-album-query");
        if (aq && qi) aq.value = qi.value;
      });
    }
  }
  const red = document.getElementById("replace-album-redirect");
  if (red) red.value = window.location.pathname + window.location.search;
  if (window.OverlayManager) window.OverlayManager.openModal(modal);
  else modal.classList.add("open");
}

function runReplaceAlbumSearch() {
  const list = document.getElementById("replace-album-candidates-list");
  if (!list) return;
  const seq = ++replaceAlbumSearchSeq;
  const base = activeReplaceAlbumCtx.mbid
    ? ("/releases/mbz/" + encodeURIComponent(activeReplaceAlbumCtx.mbid))
    : ("/albums/local/" + encodeURIComponent(activeReplaceAlbumCtx.trackId));
  const q = (document.getElementById("replace-album-query")?.value || "").trim();
  const redir = window.location.pathname + window.location.search;
  list.innerHTML = '<span class="muted"><span class="md-spinner"></span>Searching Soulseek album candidates...</span>';
  fetch(base + "/replace/candidates?q=" + encodeURIComponent(q) + "&redirect=" + encodeURIComponent(redir))
    .then(async r => {
      if (!r.ok) throw new Error(await mdExtractFetchError(r));
      return r.text();
    })
    .then(html => { if (seq === replaceAlbumSearchSeq) list.innerHTML = html; })
    .catch((err) => {
      if (seq !== replaceAlbumSearchSeq) return;
      const msg = (err && err.message) ? err.message : "Album candidate search failed.";
      list.innerHTML = '<span class="badge badge-err">' + escHtml(msg) + '</span>';
    });
}

window.loadMergePreview = loadMergePreview;
window.removeFromMerge = removeFromMerge;
window.refreshMergePreview = refreshMergePreview;
window.openMergeModal = openMergeModal;
window.openSplitModal = openSplitModal;
window.openMatchArtistModal = openMatchArtistModal;
window.cancelReplaceAlbumSearch = function() { replaceAlbumSearchSeq++; };
window.openArtistMergeModal = openArtistMergeModal;
window.openSelectedArtistsMergeModal = openSelectedArtistsMergeModal;
window.searchArtistForModal = searchArtistForModal;
window.openReplaceTrackModal = openReplaceTrackModal;
window.openReplaceAlbumModal = openReplaceAlbumModal;
window.openPickReleaseModal = openPickReleaseModal;

function openPickReleaseModal(targetInput, initialQuery) {
  const matchModal = document.getElementById("match-album-modal");
  if (matchModal) {
    const qInp = document.getElementById("match-album-q");
    const aInp = document.getElementById("match-album-artist");
    const resEl = document.getElementById("match-album-results");
    const form = document.getElementById("match-album-form");
    const aidBtn = document.getElementById("match-album-acoustid-btn");
    const aidWrap = document.getElementById("match-album-acoustid-wrap");
    if (qInp) qInp.value = initialQuery || "";
    if (aInp) aInp.value = "";
    if (form) form.style.display = "none";
    if (aidBtn) aidBtn.style.display = "none";
    if (aidWrap) aidWrap.style.display = "none";
    if (window.OverlayManager) window.OverlayManager.openModal(matchModal);
    else matchModal.classList.add("open");
    if (resEl && qInp && qInp.value.trim() && typeof window.mdSearchMusicBrainz === "function") {
      window.mdSearchMusicBrainz({
        kind: "release",
        query: qInp.value.trim(),
        resultsEl: resEl,
        serverUrl: "/match/search?kind=release&q=" + encodeURIComponent(qInp.value.trim()),
        onSelect: (mbid) => {
          if (targetInput) targetInput.value = mbid;
          if (form) form.style.display = "";
          if (aidBtn) aidBtn.style.display = "";
          if (aidWrap) aidWrap.style.display = "";
          if (window.OverlayManager) window.OverlayManager.closeElement(matchModal);
          else matchModal.classList.remove("open");
        }
      });
    }
    return;
  }
  const modal = document.getElementById("pick-release-modal");
  const qInp = document.getElementById("pick-release-query");
  const resEl = document.getElementById("pick-release-results");
  if (!modal || !qInp || !resEl) return;
  qInp.value = initialQuery || "";
  const run = () => {
    window.mdSearchMusicBrainz({
      kind: "release",
      query: qInp.value.trim(),
      resultsEl: resEl,
      serverUrl: "/match/search?kind=release&q=" + encodeURIComponent(qInp.value.trim()),
      onSelect: (mbid) => {
        if (targetInput) targetInput.value = mbid;
        if (window.OverlayManager) window.OverlayManager.closeElement(modal);
        else modal.classList.remove("open");
      }
    });
  };
  const goBtn = document.getElementById("pick-release-search-btn");
  if (goBtn) goBtn.onclick = run;
  qInp.onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); run(); } };
  if (window.OverlayManager) window.OverlayManager.openModal(modal);
  else modal.classList.add("open");
  if (qInp.value.trim()) run();
}

if (!window.__mdPickReleaseWired) {
  window.__mdPickReleaseWired = true;
  document.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-ui-action='pick-release-mbid']");
    if (!btn) return;
    const actionUrl = btn.dataset.action || "";
    if (actionUrl) {
      const targetInp = {
        set value(mbid) {
          if (!mbid) return;
          const form = document.createElement("form");
          form.method = "post";
          form.action = actionUrl;
          const mbidInp = document.createElement("input");
          mbidInp.type = "hidden";
          mbidInp.name = "target_release_mbid";
          mbidInp.value = mbid;
          form.appendChild(mbidInp);
          const redirInp = document.createElement("input");
          redirInp.type = "hidden";
          redirInp.name = "redirect";
          redirInp.value = btn.dataset.redirect || window.location.pathname + window.location.search;
          form.appendChild(redirInp);
          if (typeof window.mdSubmitBoostedForm === "function") {
            window.mdSubmitBoostedForm(form);
          } else {
            document.body.appendChild(form);
            form.submit();
          }
        }
      };
      openPickReleaseModal(targetInp, btn.dataset.query || "");
      return;
    }
    const cell = btn.closest("td") || btn.parentElement;
    const inp = cell ? cell.querySelector("input[name='release_mbid']") : null;
    openPickReleaseModal(inp, btn.dataset.query || "");
  });
}
window.runReplaceAlbumSearch = runReplaceAlbumSearch;
