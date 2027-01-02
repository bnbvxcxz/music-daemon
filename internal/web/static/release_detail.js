(function() {
  if (window.__mdReleaseDetailInit) return;
  window.__mdReleaseDetailInit = true;

  document.addEventListener("click", (ev) => {
    const copyBtn = ev.target.closest("[data-copy-mbid]");
    if (!copyBtn) return;
    const val = copyBtn.dataset.copyMbid || "";
    if (!val) return;
    const orig = copyBtn.textContent;
    const markCopied = () => {
      copyBtn.textContent = "Copied ✓";
      setTimeout(() => { copyBtn.textContent = orig; }, 1400);
    };
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      navigator.clipboard.writeText(val).then(markCopied).catch(() => {});
    } else {
      const ta = document.createElement("textarea");
      ta.value = val;
      ta.style.position = "fixed";
      ta.style.opacity = "0";
      document.body.appendChild(ta);
      ta.select();
      try { document.execCommand("copy"); markCopied(); } catch (_) {}
      ta.remove();
    }
  });

  let matchAlbumAidSeq = window.mdMatchAlbumAidSeq || 0;
  let matchAlbumAidCtrl = window.mdMatchAlbumAidCtrl || null;

  function toggleReleasePseudoTitles() {
    const btn = document.getElementById("toggle-pseudo-titles-btn");
    const showingAlias = btn && btn.dataset.mode === "alias";
    const nextAlias = !showingAlias;
    if (btn) {
      btn.dataset.mode = nextAlias ? "alias" : "native";
      btn.textContent = nextAlias ? "Native Titles" : "Romanized / Native Titles";
    }
    for (const row of document.querySelectorAll("tr.track-row")) {
      const mainEl = row.querySelector(".tr-main-title");
      const aliasEl = row.querySelector(".tr-alias-title");
      const hintEl = row.querySelector(".tr-alias-hint");
      if (mainEl && aliasEl) {
        mainEl.style.display = nextAlias ? "none" : "inline";
        aliasEl.style.display = nextAlias ? "inline" : "none";
        if (hintEl) hintEl.style.display = nextAlias ? "none" : "inline";
      }
    }
  }

  function setMatchAlbumTarget(mbid, srcLabel) {
    const inp = document.getElementById("match-target-mbid");
    const badge = document.getElementById("match-target-src");
    const rev = document.getElementById("match-target-revert");
    if (inp && typeof mbid === "string") inp.value = mbid;
    if (badge) {
      if (srcLabel && inp && inp.value.trim()) {
        badge.textContent = srcLabel;
        badge.style.display = "inline-block";
      } else {
        badge.textContent = "";
        badge.style.display = "none";
      }
    }
    if (rev && inp) {
      const initVal = inp.dataset.initialVal || "";
      rev.style.display = (inp.value.trim() !== initVal.trim()) ? "inline-block" : "none";
    }
  }

  function runMatchAlbumSearch() {
    const modal = document.getElementById("match-album-modal");
    const album = (document.getElementById("match-album-q")?.value || "").trim();
    const artist = (document.getElementById("match-album-artist")?.value || "").trim();
    const box = document.getElementById("match-album-results");
    if (!window.mdSearchMusicBrainz || !box) return;
    const ownedCount = document.querySelectorAll("#match-album-track-ids span[data-id]").length;
    const fallbackTracks = parseInt((modal && modal.dataset.trackCount) || "0", 10) || 0;
    const tracks = ownedCount || fallbackTracks;
    window.mdSearchMusicBrainz({
      kind: "release",
      artist: artist,
      album: album,
      tracks: tracks,
      resultsEl: box,
      serverUrl: "/match/search?kind=release&artist=" + encodeURIComponent(artist) + "&album=" + encodeURIComponent(album) + "&tracks=" + tracks,
      onSelect: (mbid) => {
        setMatchAlbumTarget(mbid, "MB");
      }
    });
  }

  function fingerprintMatchAlbum() {
    const box = document.getElementById("match-album-acoustid-results");
    if (!box) return;
    const ids = Array.from(document.querySelectorAll("#match-album-track-ids span[data-id]")).map(el => el.dataset.id).filter(Boolean);
    if (!ids.length) {
      box.innerHTML = '<span class="badge badge-warn">No local tracks on disk to fingerprint.</span>';
      return;
    }
    if (matchAlbumAidCtrl) { try { matchAlbumAidCtrl.abort(); } catch (_) {} }
    matchAlbumAidCtrl = typeof AbortController === "function" ? new AbortController() : null;
    window.mdMatchAlbumAidCtrl = matchAlbumAidCtrl;
    const myAidSeq = ++matchAlbumAidSeq;
    window.mdMatchAlbumAidSeq = matchAlbumAidSeq;
    box.innerHTML = '<span class="muted"><span class="md-spinner"></span>Fingerprinting album tracks via AcoustID...</span>';
    const body = new URLSearchParams();
    for (const id of ids) body.append("track_ids", id);
    fetch("/albums/fingerprint", {
      method: "POST",
      headers: { "Accept": "application/json", "Content-Type": "application/x-www-form-urlencoded" },
      body: body.toString(),
      signal: matchAlbumAidCtrl ? matchAlbumAidCtrl.signal : undefined
    }).then(async r => {
      const data = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(data.error || ("HTTP " + r.status));
      if (myAidSeq !== matchAlbumAidSeq) return;
      const matches = Array.isArray(data.matches) ? data.matches : [];
      if (!matches.length) {
        const errTxt = data.error || "";
        if (/acoustid|api key|not configured/i.test(errTxt)) {
          box.innerHTML = '<span class="badge badge-warn">AcoustID API key is not configured. <a href="/settings?tab=downloaders">Configure in Settings →</a></span>';
        } else {
          box.innerHTML = '<span class="muted">' + escHtml(errTxt || "No AcoustID release match found for these tracks.") + '</span>';
        }
        return;
      }
      let html = '<ul class="match-list" style="list-style:none;padding:0;margin:0;display:flex;flex-direction:column;gap:0.35rem;max-height:220px;overflow:auto;">';
      for (let i = 0; i < matches.length; i++) {
        const m = matches[i];
        const pct = Math.round((Number(m.score) || 0) * 100);
        const title = m.release_title || m.album || m.title || "AcoustID Match";
        const meta = [m.artist, m.release_country, m.track_count ? (m.track_count + " tracks") : ""].filter(Boolean).join(" · ");
        const hasRel = !!m.release_mbid;
        html += `<li style="display:flex;justify-content:space-between;align-items:center;gap:0.5rem;padding:0.35rem 0.5rem;border:1px solid var(--border);border-radius:var(--radius-sm);">`
          + `<div style="min-width:0;"><strong>${escHtml(title)}</strong> <span class="badge badge-ok">${pct}%</span>`
          + `<div class="muted" style="font-size:0.75rem;">${escHtml(meta)}</div>`
          + (hasRel ? `<code>${escHtml(m.release_mbid)}</code>` : `<span class="muted" style="font-size:0.75rem;">Recording matched — click Search MB to pick release</span>`)
          + `</div>`
          + (hasRel
            ? `<button type="button" class="ma-aid-use" data-idx="${i}">Use MBID</button>`
            : `<button type="button" class="ma-aid-fill" data-idx="${i}">Search MB</button>`)
          + `</li>`;
      }
      html += '</ul>';
      box.innerHTML = html;
      for (const btn of box.querySelectorAll(".ma-aid-use")) {
        btn.addEventListener("click", () => {
          const m = matches[parseInt(btn.dataset.idx || "0", 10)];
          if (!m || !m.release_mbid) return;
          setMatchAlbumTarget(m.release_mbid, "AcoustID");
          const listEl = box.querySelector("ul.match-list");
          if (listEl) listEl.style.display = "none";
          const prevCard = box.querySelector(".md-mb-selected");
          if (prevCard) prevCard.remove();
          const card = document.createElement("div");
          card.className = "md-mb-selected";
          card.style.cssText = "display:flex;justify-content:space-between;align-items:center;gap:0.5rem;padding:0.5rem 0.65rem;border:1px solid var(--ok,#22c55e);border-radius:var(--radius-sm);background:var(--surface-2,rgba(34,197,94,0.08));";
          const localCount = ids.length;
          const targetCount = Number(m.track_count) || 0;
          const countBadge = (localCount > 0 && targetCount > 0)
            ? `<span class="badge ${localCount === targetCount ? "badge-ok" : "badge-warn"}">Local: ${localCount} → Target: ${targetCount} tracks</span>`
            : "";
          card.innerHTML = `<div style="min-width:0;"><div style="display:flex;align-items:center;gap:0.4rem;flex-wrap:wrap;"><span class="badge badge-ok">Selected</span><strong>${escHtml(m.release_title || m.album || m.title || "AcoustID Match")}</strong> ${countBadge}</div><code>${escHtml(m.release_mbid)}</code></div><button type="button" class="md-mb-change">Change selection</button>`;
          card.querySelector(".md-mb-change").addEventListener("click", () => {
            card.remove();
            if (listEl) listEl.style.display = "flex";
          });
          box.prepend(card);
        });
      }
      for (const btn of box.querySelectorAll(".ma-aid-fill")) {
        btn.addEventListener("click", () => {
          const m = matches[parseInt(btn.dataset.idx || "0", 10)];
          if (!m) return;
          const qInp = document.getElementById("match-album-q");
          const aInp = document.getElementById("match-album-artist");
          if (qInp && (m.album || m.release_title)) qInp.value = m.album || m.release_title;
          if (aInp && m.artist) aInp.value = m.artist;
          runMatchAlbumSearch();
        });
      }
    }).catch(err => {
      if (err && err.name === "AbortError") return;
      if (myAidSeq !== matchAlbumAidSeq) return;
      const msg = (err && err.message) ? err.message : "lookup error";
      if (/acoustid|api key|not configured/i.test(msg)) {
        box.innerHTML = '<span class="badge badge-warn">AcoustID API key is not configured. <a href="/settings?tab=downloaders">Configure in Settings →</a></span>';
      } else {
        box.innerHTML = '<span class="badge badge-err">AcoustID failed: ' + escHtml(msg) + '</span>';
      }
    });
  }

  function openMatchAlbumModal() {
    const m = document.getElementById("match-album-modal");
    if (!m) return;
    const form = document.getElementById("match-album-form");
    const aidBtn = document.getElementById("match-album-acoustid-btn");
    const aidWrap = document.getElementById("match-album-acoustid-wrap");
    if (form) form.style.display = "";
    if (aidBtn) aidBtn.style.display = "";
    if (aidWrap) aidWrap.style.display = "";
    if (window.OverlayManager) window.OverlayManager.openModal(m);
    else m.classList.add("open");
  }

  function checkReassignCollisions(form) {
    const counts = new Map();
    for (const tr of form.querySelectorAll("tbody tr")) {
      const tid = tr.querySelector('input[name="track_id"]')?.value;
      let d = 0, t = 0;
      if (tid) {
        d = parseInt(tr.querySelector(`input[name="disc_${tid}"]`)?.value || "0", 10) || 0;
        t = parseInt(tr.querySelector(`input[name="track_${tid}"]`)?.value || "0", 10) || 0;
      } else {
        const sel = tr.querySelector('select[name^="disk_slot_"]');
        if (sel && sel.value) {
          const parts = sel.value.split("|");
          d = parseInt(parts[0] || "0", 10) || 0;
          t = parseInt(parts[1] || "0", 10) || 0;
        }
      }
      tr.dataset.slotKey = (d > 0 && t > 0) ? `${d}-${t}` : "";
      if (tr.dataset.slotKey) counts.set(tr.dataset.slotKey, (counts.get(tr.dataset.slotKey) || 0) + 1);
    }
    const dups = [];
    for (const tr of form.querySelectorAll("tbody tr")) {
      const k = tr.dataset.slotKey || "";
      const isDup = !!(k && (counts.get(k) || 0) > 1);
      tr.style.outline = isDup ? "1px solid var(--warn)" : "";
      if (isDup && !dups.includes(k)) dups.push(k);
    }
    const warn = document.getElementById("reassign-collision-warn");
    if (warn) {
      if (dups.length) {
        warn.style.display = "block";
        warn.textContent = "Duplicate slot assignment detected (" + dups.map(k => "Disc " + k.replace("-", " Track ")).join(", ") + ").";
      } else {
        warn.style.display = "none";
        warn.textContent = "";
      }
    }
  }

  function isValidHarmonyURL(u) {
    try {
      const host = new URL(u).hostname.toLowerCase();
      return ["bandcamp.com","open.spotify.com","music.apple.com","tidal.com","deezer.com","qobuz.com","beatport.com"].some(d => host === d || host.endsWith("." + d));
    } catch (_) { return false; }
  }

  function toggleHarmonyBtn(inp) {
    const btn = inp && inp.form && inp.form.querySelector('button[type="submit"]');
    if (!btn) return;
    btn.disabled = !isValidHarmonyURL(inp.value.trim());
  }

  function initReleaseDetailView(root) {
    const scope = root && root.querySelector ? root : document;
    const inp = scope.querySelector("#match-target-mbid") || document.getElementById("match-target-mbid");
    if (inp && !inp.dataset.srcWired) {
      inp.dataset.srcWired = "1";
      if (inp.value.trim()) setMatchAlbumTarget(inp.value.trim(), "Tags");
    }
  }

  document.addEventListener("input", (ev) => {
    const target = ev.target;
    if (!target) return;
    if (target.id === "match-target-mbid") {
      setMatchAlbumTarget(target.value, "Edited");
      return;
    }
    if (target.name === "harmony_url" && target.closest && target.closest(".js-harmony-form")) {
      toggleHarmonyBtn(target);
      return;
    }
    const reassignForm = target.closest && target.closest("#reassign-tracks-form");
    if (reassignForm) {
      checkReassignCollisions(reassignForm);
    }
  });

  document.addEventListener("change", (ev) => {
    const target = ev.target;
    if (!target) return;
    const reassignForm = target.closest && target.closest("#reassign-tracks-form");
    if (!reassignForm) return;
    const sel = target.closest('select[name^="slot_"]');
    if (sel) {
      const id = sel.name.slice("slot_".length);
      const parts = (sel.value || "").split("|");
      const sd = parseInt(parts[0] || "0", 10);
      const st = parseInt(parts[1] || "0", 10);
      const dIn = reassignForm.querySelector(`input[name="disc_${id}"]`);
      const tIn = reassignForm.querySelector(`input[name="track_${id}"]`);
      if (sd > 0 && dIn) dIn.value = String(sd);
      if (st > 0 && tIn) tIn.value = String(st);
    }
    checkReassignCollisions(reassignForm);
  });

  document.addEventListener("click", (ev) => {
    const rev = ev.target && ev.target.closest && ev.target.closest("#match-target-revert");
    if (!rev) return;
    const inp = document.getElementById("match-target-mbid");
    if (!inp) return;
    const initVal = inp.dataset.initialVal || "";
    setMatchAlbumTarget(initVal, initVal ? "Tags" : "");
  });

  document.addEventListener("keydown", (ev) => {
    const target = ev.target;
    if (ev.key === "Enter" && target && (target.id === "match-album-q" || target.id === "match-album-artist")) {
      ev.preventDefault();
      runMatchAlbumSearch();
    }
  });

  document.addEventListener("htmx:load", (ev) => {
    initReleaseDetailView(ev.detail && ev.detail.elt ? ev.detail.elt : document);
  });

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", () => initReleaseDetailView(document));
  } else {
    initReleaseDetailView(document);
  }

  window.toggleReleasePseudoTitles = toggleReleasePseudoTitles;
  window.setMatchAlbumTarget = setMatchAlbumTarget;
  window.runMatchAlbumSearch = runMatchAlbumSearch;
  window.fingerprintMatchAlbum = fingerprintMatchAlbum;
  window.openMatchAlbumModal = openMatchAlbumModal;
  window.isValidHarmonyURL = isValidHarmonyURL;
  window.toggleHarmonyBtn = toggleHarmonyBtn;
})();
