let mdMBLastFetchAt = 0;
const mdSearchTimers = new WeakMap();
const mdSearchControllers = new WeakMap();
const mdSearchResolvers = new WeakMap();
let mdMBChain = Promise.resolve();

function mdStripPlaceholder(v) {
  const s = String(v || "").trim();
  if (/^unknown\s+(artist|album)$/i.test(s)) return "";
  return s;
}

function mdQuoteLucene(v) {
  return mdStripPlaceholder(v).replace(/[+\-&|!(){}[\]^"~*?:\\/]/g, "\\$&").replace(/\s+/g, " ").trim();
}

function mdBuildMBQuery(kind, opts) {
  const q = mdStripPlaceholder(opts.query);
  const artist = mdQuoteLucene(opts.artist);
  if (kind === "recording") {
    const title = mdQuoteLucene(opts.title || q);
    if (artist && title) return `recording:"${title}" AND artist:"${artist}"`;
    if (title) return `recording:"${title}"`;
    return q;
  }
  const album = mdQuoteLucene(opts.album || q);
  if (artist && album) return `release:"${album}" AND artist:"${artist}"`;
  if (album) return `release:"${album}"`;
  return q;
}

function mdClearPendingMBSearch(box) {
  if (!box) return;
  const seq = (parseInt(box.dataset.mdSearchSeq || "0", 10) || 0) + 1;
  box.dataset.mdSearchSeq = String(seq);
  const timer = mdSearchTimers.get(box);
  if (timer) {
    clearTimeout(timer);
    mdSearchTimers.delete(box);
  }
  const ctrl = mdSearchControllers.get(box);
  if (ctrl) {
    try { ctrl.abort(); } catch (_) {}
    mdSearchControllers.delete(box);
  }
  const res = mdSearchResolvers.get(box);
  if (res) {
    mdSearchResolvers.delete(box);
    try { res([]); } catch (_) {}
  }
}

function mdLockMatchSource(box, source) {
  if (!box) return 0;
  mdClearPendingMBSearch(box);
  const seq = parseInt(box.dataset.mdSearchSeq || "0", 10) || 0;
  box.dataset.mdMatchLock = source || "";
  box.dataset.mdMatchLockSeq = String(seq);
  return seq;
}
window.mdClearPendingMBSearch = mdClearPendingMBSearch;

window.mdSearchMusicBrainz = function(opts) {
  const box = opts && opts.resultsEl;
  if (!box) return Promise.resolve([]);

  mdClearPendingMBSearch(box);
  const seq = parseInt(box.dataset.mdSearchSeq || "1", 10) || 1;
  box.dataset.mdMatchLock = "mbz";
  box.dataset.mdMatchLockSeq = String(seq);

  const ctrl = typeof AbortController === "function" ? new AbortController() : null;
  if (ctrl) mdSearchControllers.set(box, ctrl);

  const isStale = () => {
    if (box.dataset.mdSearchSeq !== String(seq)) return true;
    const lockSeq = parseInt(box.dataset.mdMatchLockSeq || "0", 10) || 0;
    return box.dataset.mdMatchLock === "acoustid" && lockSeq >= seq;
  };

  const kind = opts.kind === "recording" ? "recording" : "release";
  const rawInput = String(opts.query || "").trim();
  const uuidMatch = rawInput.match(/(?:musicbrainz\.org\/(?:release|release-group|recording|artist)\/)?([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/i);
  if (uuidMatch) {
    const directMBID = uuidMatch[1].toLowerCase();
    box.innerHTML = "";
    const row = document.createElement("div");
    row.style.cssText = "display:flex;justify-content:space-between;align-items:center;gap:0.5rem;padding:0.45rem 0.6rem;border:1px solid var(--accent);border-radius:var(--radius-sm);";
    const info = document.createElement("div");
    info.innerHTML = '<strong>Direct MusicBrainz ID</strong><div class="muted" style="font-size:0.75rem;"><code>' + escHtml(directMBID) + "</code></div>";
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "btn-primary";
    btn.textContent = "Use MBID";
    btn.addEventListener("click", () => {
      if (typeof opts.onSelect === "function") opts.onSelect(directMBID, { id: directMBID, title: "Direct MBID: " + directMBID });
      box.innerHTML = '<span class="badge badge-ok">Selected ' + escHtml(directMBID) + "</span>";
    });
    row.append(info, btn);
    box.appendChild(row);
    return Promise.resolve([{ id: directMBID }]);
  }
  const lucene = mdBuildMBQuery(kind, opts);
  const plainQuery = [mdStripPlaceholder(opts.title || opts.album || opts.query), mdStripPlaceholder(opts.artist)].filter(Boolean).join(" ").trim();
  if (!lucene && !plainQuery) {
    if (!isStale()) box.innerHTML = '<span class="muted">Enter artist or title to search MusicBrainz.</span>';
    return Promise.resolve([]);
  }
  box.innerHTML = '<span class="muted"><span class="md-spinner"></span>Searching MusicBrainz from browser...</span>';

  const fmtDurMs = (ms) => {
    const out = typeof window.mdFormatDurationMs === "function" ? window.mdFormatDurationMs(ms) : "-";
    return out === "-" ? "" : out;
  };

  const normalizeItems = (rawList) => {
    const wantTracks = Number(opts.tracks || 0);
    const wantAlbum = String(opts.album || "").trim().toLowerCase();
    const wantDurMs = Number(opts.durationMs || 0);
    return rawList.map(x => {
      const ac = Array.isArray(x["artist-credit"]) ? x["artist-credit"].map(a => a.name || (a.artist && a.artist.name) || "").filter(Boolean).join(", ") : "";
      const disambig = String(x.disambiguation || "").trim();
      let rank = Number(x.score || 0);
      if (kind === "recording") {
        const durMs = Number(x.length || 0);
        const durMatch = wantDurMs > 0 && durMs > 0 && Math.abs(durMs - wantDurMs) <= 3500;
        if (durMatch) rank += 15;
        const rels = Array.isArray(x.releases) ? x.releases : [];
        let bestRel = rels[0] || null;
        if (wantAlbum && rels.length) {
          const matched = rels.find(r => String(r.title || "").trim().toLowerCase() === wantAlbum)
            || rels.find(r => String(r.title || "").trim().toLowerCase().includes(wantAlbum));
          if (matched) { bestRel = matched; rank += 20; }
        }
        const relMedia = bestRel && Array.isArray(bestRel.media) ? bestRel.media : [];
        const trCnt = (bestRel && Number(bestRel["track-count"])) || relMedia.reduce((s, m) => s + (Number(m["track-count"]) || 0), 0);
        const fmt = relMedia.map(m => m.format).filter(Boolean).join("/");
        const relType = (bestRel && bestRel["release-group"] && bestRel["release-group"]["primary-type"]) || "";
        const relTitle = bestRel ? String(bestRel.title || "").trim() : "";
        const extraRels = rels.length > 1 ? ("+" + (rels.length - 1) + " releases") : "";
        return {
          id: x.id, releaseId: (bestRel && bestRel.id) || "", title: x.title || "", artist: ac, disambig: disambig,
          album: relTitle, relType: relType, extraRels: extraRels,
          date: (bestRel && bestRel.date) || x["first-release-date"] || "",
          country: (bestRel && bestRel.country) || "",
          tracks: trCnt, format: fmt, duration: fmtDurMs(durMs), durMatch: durMatch,
          score: Number(x.score || 0), _rank: rank
        };
      }
      const media = Array.isArray(x.media) ? x.media : [];
      const trCnt = media.reduce((s, m) => s + (Number(m["track-count"]) || 0), 0) || Number(x["track-count"] || 0);
      const fmt = media.map(m => m.format).filter(Boolean).join("/");
      const relType = (x["release-group"] && x["release-group"]["primary-type"]) || "";
      const status = String(x.status || "").trim();
      const labelInfo = Array.isArray(x["label-info"]) && x["label-info"][0] ? x["label-info"][0] : null;
      const labelParts = labelInfo ? [labelInfo.label && labelInfo.label.name, labelInfo["catalog-number"]].filter(Boolean).join(" ") : "";
      const trackMatch = wantTracks > 0 && trCnt === wantTracks;
      if (trackMatch) rank += 25;
      return {
        id: x.id, title: x.title || "", artist: ac, disambig: disambig,
        date: x.date || "", country: x.country || "", tracks: trCnt, trackMatch: trackMatch,
        format: fmt, relType: relType, status: status, label: labelParts,
        score: Number(x.score || 0), _rank: rank
      };
    }).sort((a, b) => b._rank - a._rank);
  };

  const showFailure = (msg) => {
    if (isStale()) return;
    box.innerHTML = "";
    const wrap = document.createElement("div");
    wrap.className = "actions";
    wrap.style.gap = "0.5rem";
    const badge = document.createElement("span");
    badge.className = "badge badge-err";
    badge.textContent = msg;
    const retryBtn = document.createElement("button");
    retryBtn.type = "button";
    retryBtn.textContent = "Retry Search";
    retryBtn.style.padding = "0.2rem 0.55rem";
    retryBtn.addEventListener("click", () => window.mdSearchMusicBrainz(opts));
    wrap.appendChild(badge);
    wrap.appendChild(retryBtn);
    box.appendChild(wrap);
  };

  const renderItems = (items) => {
    if (isStale()) return;
    if (!items.length) {
      box.innerHTML = '<span class="muted">No MusicBrainz matches found.</span>';
      return;
    }
    let html = '<ul class="match-list" style="list-style:none;padding:0;margin:0;display:flex;flex-direction:column;gap:0.35rem;max-height:260px;overflow:auto;">';
    for (let i = 0; i < items.length; i++) {
      const it = items[i];
      const badges = [];
      if (it.duration) badges.push(`<span class="badge${it.durMatch ? " badge-ok" : ""}">${escHtml(it.duration)}${it.durMatch ? " ✓" : ""}</span>`);
      if (it.tracks) badges.push(`<span class="badge${it.trackMatch ? " badge-ok" : ""}">${escHtml(String(it.tracks))} tracks${it.trackMatch ? " ✓" : ""}</span>`);
      if (it.relType) badges.push(`<span class="badge">${escHtml(it.relType)}</span>`);
      badges.push(`<span class="badge">${escHtml(String(it.score || 0))}%</span>`);
      const line1 = kind === "recording"
        ? [it.artist, it.album, it.date, it.country, it.format, it.extraRels].filter(Boolean).join(" · ")
        : [it.artist, it.date, it.country, it.format, it.label, it.status].filter(Boolean).join(" · ");
      const mbUrl = "https://musicbrainz.org/" + kind + "/" + encodeURIComponent(it.id);
      const localPreview = kind === "release"
        ? ` · <a href="/releases/mbz/${encodeURIComponent(it.id)}" target="_blank" rel="noopener noreferrer" class="muted">Preview ↗</a>`
        : "";
      html += `<li style="display:flex;justify-content:space-between;align-items:center;gap:0.5rem;padding:0.4rem 0.55rem;border:1px solid var(--border);border-radius:var(--radius-sm);">`
        + `<div style="min-width:0;"><strong><a href="${mbUrl}" target="_blank" rel="noopener noreferrer">${escHtml(it.title)}</a></strong>`
        + (it.disambig ? ` <span class="muted" style="font-size:0.75rem;">(${escHtml(it.disambig)})</span>` : "")
        + ` ${badges.join(" ")}`
        + (line1 ? `<div class="muted" style="font-size:0.75rem;">${escHtml(line1)}</div>` : "")
        + `<div style="font-size:0.74rem;display:flex;align-items:center;gap:0.45rem;flex-wrap:wrap;"><code>${escHtml(it.id)}</code><a href="${mbUrl}" target="_blank" rel="noopener noreferrer" class="muted">MB ↗</a>${localPreview}</div></div>`
        + `<button type="button" class="md-mb-pick" data-idx="${i}" style="white-space:nowrap;">Use MBID</button></li>`;
    }
    html += "</ul>";
    box.innerHTML = html;
    const listEl = box.querySelector("ul.match-list");
    for (const btn of box.querySelectorAll(".md-mb-pick")) {
      btn.addEventListener("click", () => {
        const picked = items[parseInt(btn.dataset.idx || "0", 10)];
        if (!picked) return;
        if (typeof opts.onSelect === "function") opts.onSelect(picked.id, picked);
        if (listEl) listEl.style.display = "none";
        const prevCard = box.querySelector(".md-mb-selected");
        if (prevCard) prevCard.remove();
        const card = document.createElement("div");
        card.className = "md-mb-selected";
        card.style.cssText = "display:flex;justify-content:space-between;align-items:center;gap:0.5rem;padding:0.5rem 0.65rem;border:1px solid var(--ok,#22c55e);border-radius:var(--radius-sm);background:var(--surface-2,rgba(34,197,94,0.08));";
        const meta = kind === "recording"
          ? [picked.artist, picked.album, picked.date, picked.country, picked.format].filter(Boolean).join(" · ")
          : [picked.artist, picked.date, picked.country, picked.format, picked.label, picked.status].filter(Boolean).join(" · ");
        const localCount = Number(opts.tracks) || 0;
        const targetCount = Number(picked.tracks) || 0;
        let countBadge = "";
        if (localCount > 0 && targetCount > 0) {
          const same = localCount === targetCount;
          countBadge = `<span class="badge ${same ? "badge-ok" : "badge-warn"}">Local: ${localCount} → Target: ${targetCount} tracks</span>`;
        } else if (targetCount > 0) {
          countBadge = `<span class="badge">${targetCount} tracks</span>`;
        }
        card.innerHTML = `<div style="min-width:0;">`
          + `<div style="display:flex;align-items:center;gap:0.4rem;flex-wrap:wrap;"><span class="badge badge-ok">Selected</span><strong>${escHtml(picked.title)}</strong>${picked.disambig ? ` <span class="muted" style="font-size:0.75rem;">(${escHtml(picked.disambig)})</span>` : ""} ${countBadge}</div>`
          + (meta ? `<div class="muted" style="font-size:0.75rem;margin-top:0.15rem;">${escHtml(meta)}</div>` : "")
          + `<div style="font-size:0.74rem;margin-top:0.15rem;"><code>${escHtml(picked.id)}</code></div>`
          + `</div>`
          + `<button type="button" class="md-mb-change" style="white-space:nowrap;">Change selection</button>`;
        card.querySelector(".md-mb-change").addEventListener("click", () => {
          card.remove();
          if (listEl) listEl.style.display = "flex";
        });
        box.prepend(card);
      });
    }
  };

  const runServerFallback = (browserErr) => {
    if (isStale()) return [];
    if (!opts.serverUrl) {
      showFailure("Browser MusicBrainz lookup failed" + (browserErr ? " (" + browserErr + ")" : "") + ".");
      return [];
    }
    box.innerHTML = '<span class="muted"><span class="md-spinner"></span>Falling back to server search...</span>';
    const fetchOpts = ctrl ? { signal: ctrl.signal } : {};
    return fetch(opts.serverUrl, fetchOpts)
      .then(async r => {
        const txt = await r.text();
        if (!r.ok) {
          const tmp = document.createElement("div");
          tmp.innerHTML = txt;
          const stripped = (tmp.textContent || tmp.innerText || "").replace(/\s+/g, " ").trim();
          throw new Error(stripped || ("HTTP " + r.status));
        }
        return txt;
      })
      .then(html => {
        if (isStale()) return [];
        box.innerHTML = html;
        for (const li of box.querySelectorAll("li.mb-release-card, li")) {
          const mbid = li.dataset.mbid || (li.querySelector("code")?.textContent || "").trim();
          const btn = li.querySelector(".mb-select-btn");
          if (btn && mbid && typeof opts.onSelect === "function") {
            btn.addEventListener("click", (ev) => {
              if (ev.target && ev.target.closest && ev.target.closest("a")) return;
              opts.onSelect(mbid, { id: mbid, title: li.dataset.title || "", artist: li.dataset.artist || "" });
              box.innerHTML = '<span class="badge badge-ok">Selected ' + escHtml(mbid) + "</span>";
            });
          }
        }
        return [];
      }).catch(err => {
        if (isStale() || (err && err.name === "AbortError")) return [];
        const reason = err && err.message ? err.message : (browserErr || "rate-limited or offline");
        showFailure("MusicBrainz search failed: " + reason);
        return [];
      });
  };

  const abortableSleep = (ms) => {
    if (ms <= 0 || isStale()) return Promise.resolve();
    return new Promise((res) => {
      const onAbort = () => {
        clearTimeout(t);
        res();
      };
      const t = setTimeout(() => {
        if (ctrl && ctrl.signal) ctrl.signal.removeEventListener("abort", onAbort);
        res();
      }, ms);
      if (ctrl && ctrl.signal) {
        if (ctrl.signal.aborted) {
          clearTimeout(t);
          res();
          return;
        }
        ctrl.signal.addEventListener("abort", onAbort, { once: true });
      }
    });
  };

  const fetchWithRetry = async (qStr) => {
    for (let attempt = 0; attempt < 3; attempt++) {
      if (isStale()) return [];
      const waitMs = Math.max(0, 1150 - (Date.now() - mdMBLastFetchAt));
      if (waitMs > 0) await abortableSleep(waitMs);
      if (isStale()) return [];
      mdMBLastFetchAt = Date.now();
      const url = "https://musicbrainz.org/ws/2/" + kind + "?query=" + encodeURIComponent(qStr) + "&limit=10&fmt=json";
      let r;
      try {
        const fetchOpts = { headers: { "Accept": "application/json" } };
        if (ctrl) fetchOpts.signal = ctrl.signal;
        r = await fetch(url, fetchOpts);
      } catch (netErr) {
        if (isStale() || (netErr && netErr.name === "AbortError")) return [];
        if (attempt < 2) {
          box.innerHTML = '<span class="muted"><span class="md-spinner"></span>MusicBrainz connection hiccup — retrying (' + (attempt + 2) + '/3)...</span>';
          await abortableSleep(1500 * (attempt + 1));
          continue;
        }
        throw netErr;
      }
      if (isStale()) return [];
      if ((r.status === 429 || r.status === 503 || r.status >= 500) && attempt < 2) {
        const raSec = parseInt(r.headers.get("Retry-After") || "0", 10);
        const delay = Math.min(6000, Math.max(1600 * (attempt + 1), (raSec > 0 ? raSec * 1000 : 0)));
        if (!isStale()) {
          box.innerHTML = '<span class="muted"><span class="md-spinner"></span>MusicBrainz busy (HTTP ' + r.status + ') — retrying in ' + (delay / 1000).toFixed(1) + 's...</span>';
        }
        await abortableSleep(delay);
        continue;
      }
      if (!r.ok) throw new Error("HTTP " + r.status);
      const data = await r.json();
      if (isStale()) return [];
      const rawList = kind === "recording" ? (data.recordings || []) : (data.releases || []);
      return normalizeItems(rawList);
    }
    return [];
  };

  const debounceMs = Math.max(350, Number(opts.debounceMs) || 350);
  return new Promise((resolve) => {
    mdSearchResolvers.set(box, resolve);
    const finish = (items) => {
      if (mdSearchResolvers.get(box) === resolve) {
        mdSearchResolvers.delete(box);
      }
      resolve(items);
    };
    const timer = setTimeout(() => {
      mdSearchTimers.delete(box);
      if (isStale()) {
        finish([]);
        return;
      }
      mdMBChain = mdMBChain.then(async () => {
        if (isStale()) return [];
        let norm = await fetchWithRetry(lucene || plainQuery);
        if (isStale()) return [];
        if (!norm.length && plainQuery && plainQuery !== lucene) {
          box.innerHTML = '<span class="muted"><span class="md-spinner"></span>Trying broader MusicBrainz query...</span>';
          norm = await fetchWithRetry(plainQuery);
        }
        if (isStale()) return [];
        renderItems(norm);
        return norm;
      }).catch(err => {
        if (isStale() || (err && err.name === "AbortError")) return [];
        return runServerFallback(err && err.message ? err.message : "");
      });
      mdMBChain.then(finish, () => finish([]));
    }, debounceMs);
    mdSearchTimers.set(box, timer);
  });
};
