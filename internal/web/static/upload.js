const UPLOAD_STORAGE_KEY = "md_active_upload";

(function() {
  const MiB = 1024 * 1024;
  const CHUNK_LADDER = [1 * MiB, 2 * MiB, 4 * MiB, 8 * MiB, 16 * MiB];

  function manifestSignature(entries) {
    if (!Array.isArray(entries) || !entries.length) return "";
    return entries.map((e) => {
      const rel = String((e && e.relpath) || "");
      const size = Number(e && e.size != null ? e.size : (e && e.file && e.file.size) || 0);
      return rel + ":" + size;
    }).sort().join("\n");
  }

  function mergeRanges(ranges) {
    if (!Array.isArray(ranges) || !ranges.length) return [];
    const sorted = ranges
      .filter((r) => r && Number(r.end) > Number(r.start))
      .map((r) => ({ start: Number(r.start), end: Number(r.end) }))
      .sort((a, b) => a.start - b.start || a.end - b.end);
    const out = [];
    for (const r of sorted) {
      if (!out.length || r.start > out[out.length - 1].end) {
        out.push({ start: r.start, end: r.end });
      } else if (r.end > out[out.length - 1].end) {
        out[out.length - 1].end = r.end;
      }
    }
    return out;
  }

  function coveredBytes(ranges) {
    return mergeRanges(ranges).reduce((acc, r) => acc + (r.end - r.start), 0);
  }

  function computeMissingRanges(fileSize, existingRanges, done) {
    const size = Math.max(0, Number(fileSize) || 0);
    if (size === 0) {
      return done ? [] : [{ start: 0, end: 0 }];
    }
    const merged = mergeRanges(existingRanges);
    const missing = [];
    let cursor = 0;
    for (const r of merged) {
      const s = Math.max(0, Math.min(size, r.start));
      const e = Math.max(0, Math.min(size, r.end));
      if (e <= s) continue;
      if (s > cursor) missing.push({ start: cursor, end: s });
      if (e > cursor) cursor = e;
    }
    if (cursor < size) missing.push({ start: cursor, end: size });
    return missing;
  }

  function detectUploadProfile(nav) {
    const n = nav || (typeof navigator !== "undefined" ? navigator : {});
    const ua = String(n.userAgent || "");
    const maxTouch = Number(n.maxTouchPoints || 0);
    const scrW = (typeof window !== "undefined" && window.screen) ? Number(window.screen.width || 0) : 1920;
    const isMobile = /Mobi|Android|iPhone|iPad|iPod/i.test(ua) || (maxTouch > 1 && scrW <= 1024);
    const conn = n.connection || n.mozConnection || n.webkitConnection || null;
    const eff = conn ? String(conn.effectiveType || "").toLowerCase() : "";
    const connType = conn ? String(conn.type || "").toLowerCase() : "";
    const isSlow = !!(conn && (conn.saveData || eff === "slow-2g" || eff === "2g" || eff === "3g" || connType === "cellular"));
    if (isSlow) {
      return { name: "slow", initialBytes: 2 * MiB, minBytes: 1 * MiB, maxBytes: 4 * MiB, workers: 1, stallMs: 90000 };
    }
    if (isMobile) {
      return { name: "mobile-wifi", initialBytes: 4 * MiB, minBytes: 1 * MiB, maxBytes: 8 * MiB, workers: 2, stallMs: 45000 };
    }
    return { name: "desktop", initialBytes: 8 * MiB, minBytes: 1 * MiB, maxBytes: 16 * MiB, workers: 3, stallMs: 45000 };
  }

  function ladderStep(current, minBytes, maxBytes, dir) {
    let idx = CHUNK_LADDER.indexOf(current);
    if (idx === -1) {
      idx = CHUNK_LADDER.findIndex((b) => b >= current);
      if (idx === -1) idx = CHUNK_LADDER.length - 1;
    }
    const next = Math.max(0, Math.min(CHUNK_LADDER.length - 1, idx + dir));
    return Math.max(minBytes, Math.min(maxBytes, CHUNK_LADDER[next]));
  }

  function createAdaptiveChunkController(profile) {
    const p = profile || detectUploadProfile();
    const ctrl = {
      profile: p.name,
      chunkBytes: p.initialBytes,
      minBytes: p.minBytes,
      maxBytes: p.maxBytes,
      workers: p.workers,
      stallMs: p.stallMs,
      ewmaBps: 0,
      recordSuccess(bytes, durationMs) {
        const dt = Math.max(1, Number(durationMs) || 1);
        const bps = (Math.max(1, Number(bytes) || 1) * 1000) / dt;
        ctrl.ewmaBps = ctrl.ewmaBps > 0 ? (0.3 * bps + 0.7 * ctrl.ewmaBps) : bps;
        const projectedMs = (ctrl.chunkBytes * 1000) / ctrl.ewmaBps;
        if (projectedMs < 2000 && dt < 2500) {
          ctrl.chunkBytes = ladderStep(ctrl.chunkBytes, ctrl.minBytes, ctrl.maxBytes, 1);
        } else if (projectedMs > 6000 || dt > 6000) {
          ctrl.chunkBytes = ladderStep(ctrl.chunkBytes, ctrl.minBytes, ctrl.maxBytes, -1);
        }
        return ctrl.chunkBytes;
      },
      recordError() {
        if (ctrl.chunkBytes <= 2 * MiB) {
          ctrl.chunkBytes = ctrl.minBytes;
        } else {
          ctrl.chunkBytes = Math.max(ctrl.minBytes, 2 * MiB);
        }
        ctrl.workers = 1;
        ctrl.stallMs = 90000;
        return ctrl.chunkBytes;
      }
    };
    return ctrl;
  }

  function isRetryableUploadError(status, err) {
    if (err) return true;
    const s = Number(status || 0);
    if (s === 408 || s === 429 || s === 502 || s === 503 || s === 504) return true;
    if (s === 400 || s === 404 || s === 413 || s === 507) return false;
    if (s >= 400 && s < 500) return false;
    return s >= 500;
  }

  function computeBackoffMs(attempt, rng) {
    const rand = typeof rng === "function" ? rng() : Math.random();
    const exp = Math.min(30000, 1000 * Math.pow(2, Math.max(0, Number(attempt) || 0)));
    const jittered = exp * (0.7 + 0.6 * rand);
    return Math.max(1000, Math.min(30000, Math.round(jittered)));
  }

  function isNetworkOrHiddenPause() {
    const offline = typeof navigator !== "undefined" && navigator.onLine === false;
    const hidden = typeof document !== "undefined" && document.visibilityState === "hidden";
    return offline || hidden;
  }

  function waitForOnlineAndVisible(onPause) {
    if (!isNetworkOrHiddenPause()) return Promise.resolve(false);
    if (typeof onPause === "function") {
      const reason = (typeof navigator !== "undefined" && navigator.onLine === false)
        ? "Offline — paused until connection returns"
        : "Tab hidden — paused until foreground";
      onPause(reason);
    }
    return new Promise((resolve) => {
      const check = () => {
        if (!isNetworkOrHiddenPause()) {
          window.removeEventListener("online", check);
          document.removeEventListener("visibilitychange", check);
          resolve(true);
        }
      };
      window.addEventListener("online", check);
      document.addEventListener("visibilitychange", check);
    });
  }

  function createWakeLockManager() {
    let active = false;
    let sentinel = null;
    async function acquire() {
      if (!active || sentinel) return;
      if (typeof navigator === "undefined" || !navigator.wakeLock || typeof navigator.wakeLock.request !== "function") return;
      if (typeof document !== "undefined" && document.visibilityState !== "visible") return;
      try {
        const s = await navigator.wakeLock.request("screen");
        if (!active) {
          try { await s.release(); } catch (_) {}
          return;
        }
        sentinel = s;
        if (s && typeof s.addEventListener === "function") {
          s.addEventListener("release", () => {
            if (sentinel === s) sentinel = null;
          });
        }
      } catch (err) {
        // Ignore NotAllowedError or unsupported contexts (battery saver, background tab, etc.).
        if (!err || err.name === "NotAllowedError") return;
      }
    }
    function onVis() {
      if (active && typeof document !== "undefined" && document.visibilityState === "visible") {
        acquire();
      }
    }
    return {
      async start() {
        active = true;
        if (typeof document !== "undefined") {
          document.addEventListener("visibilitychange", onVis);
        }
        await acquire();
      },
      async stop() {
        active = false;
        if (typeof document !== "undefined") {
          document.removeEventListener("visibilitychange", onVis);
        }
        if (sentinel) {
          const s = sentinel;
          sentinel = null;
          try { await s.release(); } catch (_) {}
        }
      }
    };
  }

  const api = {
    CHUNK_LADDER,
    manifestSignature,
    mergeRanges,
    coveredBytes,
    computeMissingRanges,
    detectUploadProfile,
    createAdaptiveChunkController,
    isRetryableUploadError,
    computeBackoffMs,
    isNetworkOrHiddenPause,
    waitForOnlineAndVisible,
    createWakeLockManager
  };
  if (typeof window !== "undefined") {
    window.mdUploadSched = api;
  }
  if (typeof module !== "undefined" && module.exports) {
    module.exports = api;
  }
})();

function dismissUploadPopup() {
  try {
    localStorage.removeItem(UPLOAD_STORAGE_KEY);
  } catch (_) {}
  const popup = document.getElementById("upload-float-popup");
  if (popup) popup.style.display = "none";
}

function renderUploadFloatPopup(data) {
  const popup = document.getElementById("upload-float-popup");
  if (!popup) return;
  if (!data || !data.id || window.location.pathname === "/import" || window.location.pathname.startsWith("/import/sessions/")) {
    popup.style.display = "none";
    return;
  }
  const status = String(data.status || "uploading");
  const isDone = status === "done";
  const isErr = status === "error";
  const pct = status === "extracting"
    ? 100
    : (status === "importing"
      ? (data.totalTracks > 0 ? Math.min(100, Math.round(((data.importedCount || 0) / data.totalTracks) * 100)) : 50)
      : (data.total > 0 ? Math.min(100, Math.round(((data.received || 0) / data.total) * 100)) : (isDone ? 100 : 0)));
  const badgeCls = isDone ? "badge-ok" : (isErr ? "badge-err" : "badge-warn");
  const href = isDone && data.resultUrl ? data.resultUrl : (status === "ready" ? ("/import/sessions/" + encodeURIComponent(data.id)) : "/import");
  const linkText = isDone && data.resultLabel ? ("Open " + data.resultLabel) : (isDone ? "View Import" : (status === "ready" ? "Open Review" : "Open Upload"));
  const sub = isErr
    ? (data.label || "Upload failed")
    : (isDone
      ? (data.label || "Import complete")
      : (data.label && (status === "extracting" || status === "importing")
        ? data.label
        : (data.totalTracks > 0
          ? ((data.importedCount || 0) + "/" + data.totalTracks + " tracks (" + status + ")")
          : (fmtBytes(data.received || 0) + " / " + fmtBytes(data.total || 0) + " · " + pct + "%"))));

  popup.innerHTML =
    '<div style="display:flex;align-items:center;justify-content:space-between;gap:0.5rem;">' +
      '<div style="display:flex;align-items:center;gap:0.45rem;min-width:0;">' +
        '<span class="badge ' + badgeCls + '">' + escHtml(status.toUpperCase()) + '</span>' +
        '<strong style="font-size:0.84rem;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">Upload</strong>' +
      '</div>' +
      '<button type="button" class="upload-popup-dismiss" title="Dismiss" style="min-height:0;padding:0.1rem 0.35rem;font-size:0.75rem;">✕</button>' +
    '</div>' +
    '<div class="muted" style="font-size:0.78rem;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">' + escHtml(sub) + '</div>' +
    (!isDone && !isErr
      ? '<div style="width:100%;height:5px;background:var(--bg);border:1px solid var(--border);border-radius:var(--radius-sm);overflow:hidden;"><div style="width:' + pct + '%;height:100%;background:var(--accent);"></div></div>'
      : '') +
    '<div style="display:flex;justify-content:flex-end;">' +
      '<a href="' + escHtml(href) + '" style="font-size:0.78rem;font-weight:600;">' + escHtml(linkText) + ' →</a>' +
    '</div>';

  popup.style.display = "flex";
  const dBtn = popup.querySelector(".upload-popup-dismiss");
  if (dBtn) {
    dBtn.addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      dismissUploadPopup();
    });
  }
}

function refreshUploadStatusPill() {
  const pill = document.getElementById("footer-upload-pill");
  const live = window.__mdUploadState;
  if (live && live.uploading && live.id) {
    const total = live.total || 0;
    const pct = total > 0 ? Math.min(100, Math.round(((live.received || 0) / total) * 100)) : 0;
    if (pill) {
      pill.href = "/import";
      pill.textContent = "Upload: " + fmtBytes(live.received || 0) + " / " + fmtBytes(total) + " (" + pct + "%)";
      pill.className = "badge badge-warn";
      pill.style.display = "inline-block";
    }
    renderUploadFloatPopup({
      id: live.id,
      status: "uploading",
      received: live.received || 0,
      total: total,
      label: live.label || ""
    });
    return;
  }
  try {
    const raw = localStorage.getItem(UPLOAD_STORAGE_KEY);
    if (!raw) {
      if (pill) pill.style.display = "none";
      renderUploadFloatPopup(null);
      return;
    }
    const st = JSON.parse(raw);
    if (!st || !st.id || st.dismissed) {
      if (pill) pill.style.display = "none";
      renderUploadFloatPopup(null);
      return;
    }
    renderUploadFloatPopup(st);
    if (pill) pill.href = st.status === "ready" ? ("/import/sessions/" + encodeURIComponent(st.id)) : "/import";
    fetch("/upload/session/" + encodeURIComponent(st.id))
      .then(r => {
        if (r.status === 404) {
          localStorage.removeItem(UPLOAD_STORAGE_KEY);
          if (pill) pill.style.display = "none";
          renderUploadFloatPopup(null);
          return null;
        }
        return r.ok ? r.json() : null;
      })
      .then(s => {
        if (!s) return;
        const done = s.status === "done";
        const err = s.status === "error";
        if (pill) {
          if (done || err) {
            pill.href = done && s.result_url ? s.result_url : (s.status === "ready" ? ("/import/sessions/" + encodeURIComponent(st.id)) : "/import");
            pill.textContent = done ? ("Upload: " + (s.message || "Done")) : ("Upload: " + (s.error || "Finished"));
            pill.className = done ? "badge badge-ok" : "badge badge-err";
          } else {
            const label = (s.message && (s.status === "extracting" || s.status === "importing"))
              ? s.message
              : (s.total_tracks > 0 ? ((s.imported_count || 0) + "/" + s.total_tracks + " tracks (" + (s.status || "active") + ")") : (fmtBytes(s.received_bytes || 0) + "/" + fmtBytes(s.total_bytes || 0) + " (" + (s.status || "active") + ")"));
            pill.textContent = "Upload: " + label;
            pill.className = "badge badge-warn";
          }
          pill.style.display = "inline-block";
        }
        const nextState = {
          id: s.id || st.id,
          status: s.status || st.status,
          received: s.received_bytes || st.received || 0,
          total: s.total_bytes || st.total || 0,
          importedCount: s.imported_count || 0,
          totalTracks: s.total_tracks || 0,
          label: done ? (s.message || "Import complete") : (err ? (s.error || "Upload error") : (s.message || st.label || "")),
          resultUrl: s.result_url || st.resultUrl || "",
          resultLabel: s.result_label || st.resultLabel || "",
          dismissed: false,
          updatedAt: Date.now()
        };
        try {
          const curRaw = localStorage.getItem(UPLOAD_STORAGE_KEY);
          if (!curRaw) return;
          const cur = JSON.parse(curRaw);
          if (!cur || cur.dismissed || cur.id !== st.id) return;
          localStorage.setItem(UPLOAD_STORAGE_KEY, JSON.stringify(nextState));
          if (done || err) localStorage.removeItem("md_last_upload_session");
        } catch (_) {}
        renderUploadFloatPopup(nextState);
      }).catch(() => {});
  } catch (_) {}
}

if (!window.__mdUploadClickWired) {
  window.__mdUploadClickWired = true;
  document.addEventListener("click", (e) => {
    const link = e.target.closest("#footer-upload-pill, #upload-float-popup a[href]");
    if (!link) return;
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const href = link.getAttribute("href") || "";
    if (!href || href === "#") return;
    e.preventDefault();
    if (typeof window.mdNavigate === "function") {
      window.mdNavigate(href, false);
    } else {
      window.location.href = href;
    }
  });
}

if (!window.__mdUploadUnloadWired) {
  window.__mdUploadUnloadWired = true;
  window.addEventListener("beforeunload", (e) => {
    if (window.__mdUploadState && window.__mdUploadState.uploading) {
      e.preventDefault();
      e.returnValue = "";
    }
  });
}

document.addEventListener("DOMContentLoaded", () => {
  refreshUploadStatusPill();
  setInterval(() => {
    if (document.visibilityState !== "visible") return;
    const raw = localStorage.getItem(UPLOAD_STORAGE_KEY);
    if (!raw && !(window.__mdUploadState && window.__mdUploadState.uploading)) return;
    try {
      const parsed = raw ? JSON.parse(raw) : null;
      if (parsed && (parsed.status === "done" || parsed.status === "error" || parsed.status === "ready" || parsed.status === "paused") && !(window.__mdUploadState && window.__mdUploadState.uploading)) {
        renderUploadFloatPopup(parsed);
        return;
      }
    } catch (_) {}
    refreshUploadStatusPill();
  }, 2500);
});
