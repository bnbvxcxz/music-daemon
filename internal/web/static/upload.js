const UPLOAD_STORAGE_KEY = "md_active_upload";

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
