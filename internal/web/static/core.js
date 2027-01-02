const FALLBACK_COVER_PALETTE = [
  ["#1d2433", "#8fa8d6"],
  ["#1c2a2a", "#7fbab5"],
  ["#282233", "#b29ad8"],
  ["#2b241d", "#cfa97a"],
  ["#2a1f26", "#cf8ea8"],
  ["#1f2922", "#88b892"],
  ["#24242b", "#a3a7bd"],
  ["#2c2020", "#d18f8f"],
];
const fallbackCoverCache = new Map();

function fallbackCoverSVG(label) {
  const key = String(label || "").trim().toLowerCase();
  if (fallbackCoverCache.has(key)) return fallbackCoverCache.get(key);
  const words = key.replace(/[^a-z0-9\s]+/gi, " ").trim().split(/\s+/).filter(Boolean);
  let initials = "♪";
  if (words.length >= 2) {
    initials = (words[0][0] + words[1][0]).toUpperCase();
  } else if (words.length === 1 && words[0].length > 0) {
    initials = words[0].slice(0, 2).toUpperCase();
  }
  let h = 2166136261;
  for (let i = 0; i < key.length; i++) {
    h ^= key.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  const [bg, fg] = FALLBACK_COVER_PALETTE[(h >>> 0) % FALLBACK_COVER_PALETTE.length];
  const svg = `<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 80 80'><rect width='80' height='80' fill='${bg}'/><text x='40' y='49' text-anchor='middle' font-family='system-ui,-apple-system,sans-serif' font-size='28' font-weight='600' letter-spacing='1' fill='${fg}'>${initials}</text></svg>`;
  const uri = "data:image/svg+xml," + encodeURIComponent(svg);
  if (fallbackCoverCache.size >= 256) fallbackCoverCache.clear();
  fallbackCoverCache.set(key, uri);
  return uri;
}
window.fallbackCoverSVG = fallbackCoverSVG;
const FALLBACK_COVER = fallbackCoverSVG("");
const MD_THEME_KEYS = ["--bg", "--fg", "--muted", "--card", "--sidebar", "--border", "--accent", "--danger", "--ok", "--warn"];
const MD_THEME_COLOR_RE = /^(?:#(?:[0-9a-f]{3,4}|[0-9a-f]{6}|[0-9a-f]{8})|(?:rgb|hsl)a?\(\s*[0-9.%\s,/+-]+\))$/i;

function escHtml(v) {
  return String(v ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
}

function fmtBytes(bytes) {
  const n = Number(bytes || 0);
  if (!isFinite(n) || n <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let u = 0;
  let val = n;
  while (val >= 1024 && u < units.length - 1) {
    val /= 1024;
    u++;
  }
  return (u === 0 ? Math.round(val) : val.toFixed(1)) + " " + units[u];
}

const bindTransientCleanup = (el) => {
  const cleanup = () => { if (el.parentNode) el.remove(); };
  el.addEventListener("htmx:afterRequest", cleanup, { once: true });
  setTimeout(cleanup, 15000);
};

window.mdSetVal = (id, v) => { const el = document.getElementById(id); if (el) el.value = v || ""; };
window.mdFormatDurationMs = (ms) => {
  const n = Number(ms || 0);
  return n > 0 ? (Math.floor(n / 60000) + ":" + String(Math.floor((n % 60000) / 1000)).padStart(2, "0")) : "-";
};

window.mdNavigate = function(targetUrl, replace) {
  if (!targetUrl) return;
  const hashIdx = targetUrl.indexOf("#");

  const hashPart = hashIdx >= 0 ? targetUrl.slice(hashIdx) : "";
  if (hashPart) window.__mdPendingHash = hashPart;
  if (window.htmx && typeof window.htmx.ajax === "function") {
    const destUrl = hashIdx >= 0 ? targetUrl.slice(0, hashIdx) : targetUrl;
    window.htmx.ajax("GET", destUrl, {
      target: "#main-content",
      select: "#main-content",
      swap: "outerHTML show:window:top",
    }).then(() => {
      if (replace) window.history.replaceState({ htmx: true }, "", targetUrl);
      else window.history.pushState({ htmx: true }, "", targetUrl);
    });
    return;
  }
  if (replace) { window.location.replace(targetUrl); } else { window.location.href = targetUrl; }
};

window.mdSubmitBoostedForm = function(f) {
  f.style.display = "none";
  if (window.htmx && typeof f.requestSubmit === "function") {
    f.setAttribute("hx-boost", "true");
    f.setAttribute("hx-target", "#main-content");
    f.setAttribute("hx-select", "#main-content");
    f.setAttribute("hx-swap", "outerHTML show:window:top");
    bindTransientCleanup(f);
    document.body.appendChild(f);
    window.htmx.process(f);
    f.requestSubmit();
    return;
  }
  document.body.appendChild(f);
  f.submit();
};

function toggleSidebar() {
  document.body.classList.toggle("sidebar-collapsed");
  try { localStorage.setItem("md_sidebar_collapsed", document.body.classList.contains("sidebar-collapsed") ? "1" : "0"); } catch (_) {}
}

function copyToClipboard(text) {
  if (!text) return false;
  if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
    navigator.clipboard.writeText(text).catch(() => fallbackExecCopy(text));
    return true;
  }
  return fallbackExecCopy(text);
}

function fallbackExecCopy(text) {
  try {
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.left = "-9999px";
    ta.style.top = "0";
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand("copy");
    document.body.removeChild(ta);
    return ok;
  } catch (_) {
    return false;
  }
}
window.copyToClipboard = copyToClipboard;

function copyText(text, btn) {
  if (!text) return;
  copyToClipboard(text);
  if (!btn) {
    showFlashToast("Copied ✓", false);
    return;
  }
  const orig = btn.dataset.origLabel || btn.textContent;
  btn.dataset.origLabel = orig;
  btn.textContent = "Copied ✓";
  clearTimeout(btn.__mdCopyTimer);
  btn.__mdCopyTimer = setTimeout(() => { btn.textContent = orig; }, 1200);
}

function setSearchScope(scope, skipCookie) {
  const sc = document.getElementById("global-search-scope");
  const btn = document.getElementById("global-search-mode");
  const inp = document.getElementById("global-search");
  if (!sc || !btn || !inp) return;
  sc.value = (scope === "remote" || scope === "unified") ? "remote" : "local";
  if (!skipCookie) {
    document.cookie = "md_search_scope=" + sc.value + "; path=/; max-age=2592000; SameSite=Lax";
  }
  if (sc.value === "remote") {
    btn.textContent = "All";
    btn.classList.add("active");
    inp.placeholder = "Search all (Ctrl+/)";
  } else {
    btn.textContent = "Local";
    btn.classList.remove("active");
    inp.placeholder = "Search local... (/)";
  }
}

function toggleSearchScope() {
  const sc = document.getElementById("global-search-scope");
  setSearchScope(sc && sc.value === "remote" ? "local" : "remote", false);
  const inp = document.getElementById("global-search");
  if (inp) inp.focus();
}

function closeCtx() {
  const ctx = document.getElementById("album-ctx-menu");
  if (ctx) {
    ctx.classList.remove("open", "flip-left");
    if (window.OverlayManager) window.OverlayManager.remove(ctx);
  }
}

window.OverlayManager = (function() {
  const stack = [];
  const transientKinds = new Set(["ctx", "menu", "queue"]);
  const focusableSel = 'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

  function focusableInside(el) {
    if (!el) return [];
    return Array.from(el.querySelectorAll(focusableSel)).filter(node => node.offsetParent !== null || node === document.activeElement);
  }

  function focusModalEntry(el) {
    if (!el) return;
    const auto = el.querySelector("[autofocus]");
    if (auto && typeof auto.focus === "function") { auto.focus(); return; }
    const list = focusableInside(el);
    if (list.length > 0) { list[0].focus(); return; }
    if (!el.hasAttribute("tabindex")) el.setAttribute("tabindex", "-1");
    el.focus();
  }

  function restoreFocus(item) {
    if (item && item.returnFocus && item.returnFocus.isConnected && typeof item.returnFocus.focus === "function") {
      try { item.returnFocus.focus(); } catch (_) {}
    }
  }

  function findIndex(el) {
    return stack.findIndex(item => item.el === el);
  }

  function isElOpen(el) {
    if (!el || !el.isConnected) return false;
    if (el.tagName === "DETAILS") return el.hasAttribute("open");
    return el.classList.contains("open");
  }

  function closeElement(el) {
    if (!el) return;
    if (el.id === "cover-lightbox-modal" && typeof closeCoverLightbox === "function") { closeCoverLightbox(); return; }
    if (el.id === "cover-picker-modal" && typeof closeCoverModal === "function") { closeCoverModal(); return; }
    if (el.id === "match-artist-modal" && typeof window.cancelArtistModalSearch === "function") { window.cancelArtistModalSearch("match-artist-mb-results"); }
    if (el.id === "artist-merge-modal" && typeof window.cancelArtistModalSearch === "function") { window.cancelArtistModalSearch("artist-merge-mb-results"); }
    if (el.id === "match-album-modal" && typeof window.mdClearPendingMBSearch === "function") { window.mdClearPendingMBSearch(document.getElementById("match-album-results")); }
    if (el.id === "replace-album-modal" && typeof window.cancelReplaceAlbumSearch === "function") { window.cancelReplaceAlbumSearch(); }
    if (el.id === "album-ctx-menu") { closeCtx(); return; }
    if (el.tagName === "DETAILS") { el.removeAttribute("open"); return; }
    el.classList.remove("open");
  }

  function positionMenuPop(detailsEl) {
    if (!detailsEl || !detailsEl.hasAttribute("open")) return;
    const summary = detailsEl.querySelector("summary");
    const pop = detailsEl.querySelector(".menu-pop, .queue-row-more-menu");
    if (!summary || !pop) return;
    pop.style.position = "fixed";
    pop.style.right = "auto";
    pop.style.bottom = "auto";
    pop.style.marginTop = "0";
    const sr = summary.getBoundingClientRect();
    const pr = pop.getBoundingClientRect();
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    let left = sr.right - pr.width;
    if (left < 8) left = sr.left;
    if (left + pr.width > vw - 8) left = vw - pr.width - 8;
    left = Math.max(8, left);
    let top = sr.bottom + 4;
    if (top + pr.height > vh - 12 && sr.top - pr.height - 4 >= 8) {
      top = sr.top - pr.height - 4;
    }
    top = Math.max(8, Math.min(top, Math.max(8, vh - pr.height - 8)));
    pop.style.left = Math.round(left) + "px";
    pop.style.top = Math.round(top) + "px";
  }

  function push(kind, el) {
    if (!el || el.id === "slskd-leech-banner") return;
    const idx = findIndex(el);
    let returnFocus = (idx !== -1 && stack[idx].returnFocus) ? stack[idx].returnFocus : null;
    if (!returnFocus && kind === "modal" && document.activeElement && !el.contains(document.activeElement)) {
      returnFocus = document.activeElement;
    }
    if (idx !== -1) stack.splice(idx, 1);
    stack.push({ kind, el, returnFocus });
    if (kind === "menu") positionMenuPop(el);
    if (kind === "modal") focusModalEntry(el);
  }

  function openModal(el) {
    if (!el) return;
    el.classList.add("open");
    push("modal", el);
  }

  function remove(el) {
    const idx = findIndex(el);
    if (idx !== -1) {
      const removed = stack.splice(idx, 1)[0];
      if (removed && removed.kind === "modal") restoreFocus(removed);
    }
  }

  function closeTop() {
    while (stack.length > 0) {
      const top = stack.pop();
      if (isElOpen(top.el)) {
        closeElement(top.el);
        if (top.kind === "modal") restoreFocus(top);
        return true;
      }
    }
    for (const d of document.querySelectorAll("details.menu[open], details[open]")) {
      d.removeAttribute("open");
      return true;
    }
    const ctx = document.getElementById("album-ctx-menu");
    if (ctx && ctx.classList.contains("open")) { closeCtx(); return true; }
    const qPop = document.getElementById("player-queue-pop");
    if (qPop && qPop.classList.contains("open")) { qPop.classList.remove("open"); return true; }
    const modals = Array.from(document.querySelectorAll(".modal-backdrop.open")).filter(m => m.id !== "slskd-leech-banner");
    if (modals.length > 0) {
      closeElement(modals[modals.length - 1]);
      return true;
    }
    const albumBar = document.getElementById("album-bulk-bar");
    if (albumBar && albumBar.classList.contains("open")) {
      if (typeof window.clearAlbumSelection === "function") window.clearAlbumSelection();
      else albumBar.classList.remove("open");
      return true;
    }
    const trackBar = document.getElementById("track-bulk-bar");
    if (trackBar && trackBar.classList.contains("open")) {
      if (typeof window.clearTrackSelection === "function") window.clearTrackSelection();
      else trackBar.classList.remove("open");
      return true;
    }
    const artistBar = document.getElementById("artist-bulk-bar");
    if (artistBar && artistBar.classList.contains("open")) {
      if (typeof window.clearArtistSelection === "function") window.clearArtistSelection();
      else artistBar.classList.remove("open");
      return true;
    }
    return false;
  }

  function closeTransient(target) {
    for (let i = stack.length - 1; i >= 0; i--) {
      const entry = stack[i];
      if (!transientKinds.has(entry.kind)) continue;
      if (target && entry.el && entry.el.contains(target)) continue;
      if (entry.el && entry.el.id === "album-ctx-menu" && target && target.closest(".card-more, .track-more")) continue;
      if (entry.el && entry.el.id === "player-queue-pop" && target && target.closest('[data-ui-action="player-queue-pop"], [onclick*="togglePlayerQueuePop"]')) continue;
      stack.splice(i, 1);
      if (isElOpen(entry.el)) closeElement(entry.el);
    }
  }

  function syncOpenClass(el) {
    if (!el || !el.classList) return;
    const isModal = el.classList.contains("modal-backdrop");
    const isCtx = el.id === "album-ctx-menu";
    const isQueue = el.id === "player-queue-pop";
    if (!isModal && !isCtx && !isQueue) return;
    const kind = isModal ? "modal" : (isCtx ? "ctx" : "queue");
    if (el.classList.contains("open")) push(kind, el);
    else remove(el);
  }

  function repositionOpenMenus() {
    for (const d of document.querySelectorAll("details.menu[open], details.queue-row-more[open]")) positionMenuPop(d);
  }

  function init() {
    if (window.__mdOverlayManagerWired) return;
    window.__mdOverlayManagerWired = true;
    document.addEventListener("toggle", (e) => {
      const d = e.target;
      if (!d || d.tagName !== "DETAILS") return;
      if (d.hasAttribute("open")) push((d.classList.contains("menu") || d.classList.contains("queue-row-more")) ? "menu" : "details", d);
      else remove(d);
    }, true);
    window.addEventListener("resize", repositionOpenMenus);
    window.addEventListener("scroll", repositionOpenMenus, true);
    document.addEventListener("keydown", (e) => {
      if (e.key !== "Tab") return;
      const topModal = [...stack].reverse().find(item => item.kind === "modal" && isElOpen(item.el));
      if (!topModal) return;
      const list = focusableInside(topModal.el);
      if (list.length === 0) {
        e.preventDefault();
        return;
      }
      const first = list[0];
      const last = list[list.length - 1];
      if (e.shiftKey) {
        if (document.activeElement === first || !topModal.el.contains(document.activeElement)) {
          e.preventDefault();
          last.focus();
        }
      } else if (document.activeElement === last || !topModal.el.contains(document.activeElement)) {
        e.preventDefault();
        first.focus();
      }
    }, true);
    if (typeof MutationObserver === "function" && document.body) {
      const mo = new MutationObserver((muts) => {
        for (const m of muts) {
          if (m.type === "attributes" && m.attributeName === "class") syncOpenClass(m.target);
        }
      });
      mo.observe(document.body, { attributes: true, attributeFilter: ["class"], subtree: true });
    }
  }

  return { init, push, remove, openModal, closeTop, closeTransient, closeElement, positionMenuPop };
})();

window.toggleSidebar = toggleSidebar;
window.copyMBID = copyText;
window.copyText = copyText;
window.setSearchScope = setSearchScope;
window.toggleSearchScope = toggleSearchScope;
window.closeCtx = closeCtx;
window.wireBulk = wireBulk;
window.wireAllBulk = wireAllBulk;
window.syncSidebarState = syncSidebarState;
window.validateThemeVars = validateThemeVars;
window.applyThemeState = applyThemeState;
window.setThemeMode = setThemeMode;
window.setThemePreset = setThemePreset;
window.wireThemeControls = wireThemeControls;
window.toggleArtistCustomTypes = function(cb) {
  const box = document.getElementById("artist-custom-types");
  if (!box) return;
  box.style.display = (cb && cb.checked) ? "none" : "flex";
};

document.addEventListener("keydown", (e) => {
  if (e.isComposing) return;
  const ae = document.activeElement;
  const inField = ae && (["INPUT", "TEXTAREA", "SELECT"].includes(ae.tagName) || ae.isContentEditable);
  const search = document.getElementById("global-search");
  if (e.key === "/" && (e.ctrlKey || e.metaKey || e.altKey)) {
    e.preventDefault();
    setSearchScope("remote");
    if (search) { search.focus(); search.select(); }
  } else if (e.key === "/" && !inField) {
    e.preventDefault();
    setSearchScope("local");
    if (search) { search.focus(); search.select(); }
  } else if (e.key === "Escape") {
    if (ae === search) search.blur();
    if (window.OverlayManager) window.OverlayManager.closeTop();
  }
});

// Global click-outside dismissal via OverlayManager, plus bulk cell delegation and dismissible flash toasts.
document.addEventListener("click", (e) => {
  const toastClose = e.target.closest(".flash-toast-close");
  if (toastClose) {
    const toast = toastClose.closest(".flash-toast");
    if (toast) toast.remove();
    return;
  }

  if (e.target.classList && e.target.classList.contains("modal-backdrop") && e.target.classList.contains("open")) {
    if (e.target.dataset.backdropClose === "1") {
      window.OverlayManager.closeElement(e.target);
    }
    return;
  }

  window.OverlayManager.closeTransient(e.target);

  for (const d of document.querySelectorAll("details.menu[open]")) {
    if (!d.contains(e.target)) d.removeAttribute("open");
  }

  const checkCell = e.target.closest("td.col-check, th.col-check");
  if (checkCell && !e.target.closest("input, button, a, label, select")) {
    const cb = checkCell.querySelector('input[type="checkbox"]:not(:disabled)');
    if (cb) {
      cb.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, shiftKey: e.shiftKey }));
    }
    return;
  }
  const pickerRow = e.target.closest(".picker-row");
  if (pickerRow && !e.target.closest("button, a, input, select, label")) {
    const cb = pickerRow.querySelector('input[type="checkbox"]:not(:disabled)');
    if (cb) {
      cb.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, shiftKey: e.shiftKey }));
    }
  }
});

function ensureFlashToastStack() {
  let stack = document.getElementById("flash-toast-stack");
  if (!stack) {
    stack = document.createElement("div");
    stack.id = "flash-toast-stack";
    document.body.appendChild(stack);
  }
  return stack;
}

function findMatchingToast(stack, msg) {
  const target = (msg || "").trim();
  if (!target) return null;
  for (const el of stack.querySelectorAll(".flash-toast")) {
    const sp = el.querySelector("span");
    const txt = (sp ? sp.textContent : el.textContent || "").trim();
    if (txt === target) return el;
  }
  return null;
}

function capFlashToastStack(stack, maxCount) {
  const items = stack.querySelectorAll(".flash-toast");
  let excess = items.length - maxCount;
  for (let i = 0; i < excess; i++) {
    items[i].remove();
  }
}

function showFlashToast(msg, isErr, action) {
  if (!msg) return;
  const stack = ensureFlashToastStack();
  const existing = findMatchingToast(stack, msg);
  if (existing) {
    existing.className = "flash-toast" + (isErr ? " flash-toast-err" : "");
    if (typeof existing.__mdResetTimer === "function") existing.__mdResetTimer();
    return;
  }
  capFlashToastStack(stack, 2);
  const el = document.createElement("div");
  el.className = "flash-toast" + (isErr ? " flash-toast-err" : "");
  el.setAttribute("role", isErr ? "alert" : "status");
  const txt = document.createElement("span");
  txt.textContent = msg;
  el.append(txt);
  if (action && action.label && action.href) {
    const a = document.createElement("a");
    a.href = action.href;
    a.className = "btn";
    a.style.cssText = "min-height:0;padding:0.1rem 0.45rem;font-size:0.76rem;";
    a.textContent = action.label;
    el.append(a);
  }
  const close = document.createElement("button");
  close.type = "button";
  close.className = "flash-toast-close";
  close.setAttribute("aria-label", "Dismiss");
  close.textContent = "×";
  el.append(close);
  stack.appendChild(el);
  wireFlashToasts(stack);
}
window.showFlashToast = showFlashToast;

function wireFlashToasts(root) {
  const stack = ensureFlashToastStack();
  for (const toast of (root || document).querySelectorAll(".flash-toast")) {
    if (toast.parentNode !== stack) {
      const sp = toast.querySelector("span");
      const msg = (sp ? sp.textContent : toast.textContent || "").trim();
      const dup = findMatchingToast(stack, msg);
      if (dup && dup !== toast) {
        toast.remove();
        if (typeof dup.__mdResetTimer === "function") dup.__mdResetTimer();
        continue;
      }
      capFlashToastStack(stack, 2);
      stack.appendChild(toast);
    }
    if (toast.dataset.toastWired) continue;
    toast.dataset.toastWired = "1";
    const dismissMs = toast.classList.contains("flash-toast-err") ? 8000 : 4500;
    let timer = null;
    const arm = (delay) => {
      clearTimeout(timer);
      timer = setTimeout(() => { if (toast.parentNode) toast.remove(); }, delay);
    };
    toast.__mdResetTimer = () => arm(dismissMs);
    arm(dismissMs);
    toast.addEventListener("mouseenter", () => { clearTimeout(timer); });
    toast.addEventListener("mouseleave", () => { arm(2500); });
  }
}

function wireBulk(allId, itemCls, countId) {
  const selectAll = document.getElementById(allId);
  const getChecks = () => Array.from(document.querySelectorAll("." + itemCls));
  const updateCount = () => {
    const cnt = getChecks().filter(c => c.checked).length;
    const el = document.getElementById(countId);
    if (el) {
      el.textContent = cnt + " selected";
      const bar = el.closest(".floating-bulk-bar");
      if (bar) {
        bar.classList.toggle("open", cnt > 0);
        if (typeof window.syncBulkBarBodyClass === "function") window.syncBulkBarBodyClass();
      }
      const dupBtn = document.getElementById("dup-bulk-delete-btn");
      if (dupBtn && itemCls === "dup-check") {
        dupBtn.dataset.confirm = "Delete " + cnt + " selected duplicate file(s)? (Staged for undo in the Audit Log)";
        if (cnt === 0) {
          const note = document.getElementById("dup-poll-paused-note");
          if (note) note.remove();
        }
      }
    }
  };
  if (!window.__mdBulkWired) window.__mdBulkWired = {};
  if (!window.__mdBulkWired[itemCls]) {
    window.__mdBulkWired[itemCls] = true;
    let lastChecked = null;
    document.addEventListener("click", (e) => {
      if (!e.target.classList || !e.target.classList.contains(itemCls)) return;
      const curSelectAll = document.getElementById(allId);
      const checks = getChecks();
      if (lastChecked && !lastChecked.isConnected) lastChecked = null;
      if (e.shiftKey && lastChecked && lastChecked !== e.target) {
        const a = checks.indexOf(lastChecked), b = checks.indexOf(e.target);
        if (a !== -1 && b !== -1) {
          const [lo, hi] = a < b ? [a, b] : [b, a];
          for (let i = lo; i <= hi; i++) checks[i].checked = e.target.checked;
        }
      }
      lastChecked = e.target;
      if (curSelectAll) curSelectAll.checked = checks.length > 0 && checks.every(c => c.checked);
      updateCount();
    });
  }
  const wiredAttr = "data-bulk-wired-" + itemCls;
  if (selectAll && !selectAll.hasAttribute(wiredAttr)) {
    selectAll.setAttribute(wiredAttr, "1");
    selectAll.addEventListener("change", () => {
      for (const c of getChecks()) c.checked = selectAll.checked;
      updateCount();
    });
  }
  updateCount();
}

function wireAllBulk() {
  wireBulk("select-all-dups", "dup-check", "bulk-selected-count");
  wireBulk("select-all-artists", "artist-check", "artist-selected-count");
  wireBulk("select-all-artists", "artist-lib-select", "artist-selected-count");
  wireBulk("select-all-tracks", "track-select", "track-selected-count");
}

function syncSidebarState() {
  try {
    const saved = localStorage.getItem("md_sidebar_collapsed");
    const shouldCollapse = saved === "1" || (saved === null && window.innerWidth <= 1024);
    document.body.classList.toggle("sidebar-collapsed", shouldCollapse);
  } catch (_) {}
}

function validateThemeVars(obj) {
  if (!obj || typeof obj !== "object" || Array.isArray(obj)) return null;
  const out = {};
  for (const k of MD_THEME_KEYS) {
    if (obj[k] == null || obj[k] === "") continue;
    const v = String(obj[k]).trim();
    if (!MD_THEME_COLOR_RE.test(v)) return null;
    out[k] = v;
  }
  return Object.keys(out).length ? out : null;
}

function clearCustomThemeVars() {
  for (const k of MD_THEME_KEYS) document.documentElement.style.removeProperty(k);
}

function updateColorScheme(mode) {
  const scheme = (mode === "light" || mode === "dark") ? mode : "light dark";
  document.documentElement.style.colorScheme = scheme;
  let meta = document.querySelector('meta[name="color-scheme"]');
  if (!meta) {
    meta = document.createElement("meta");
    meta.name = "color-scheme";
    document.head && document.head.appendChild(meta);
  }
  if (meta) meta.setAttribute("content", scheme);
}

const MD_THEME_PRESET_MODES = {
  "nord": "dark",
  "catppuccin-mocha": "dark",
  "catppuccin-latte": "light",
  "solarized-dark": "dark",
  "solarized-light": "light",
  "high-contrast-dark": "dark",
  "high-contrast-light": "light"
};

function applyThemeState() {
  const root = document.documentElement;
  let mode = "system";
  let preset = "default";
  try {
    mode = localStorage.getItem("md_theme_mode") || "system";
    if (mode !== "dark" && mode !== "light" && mode !== "system") mode = "system";
    preset = localStorage.getItem("md_theme_preset") || "default";
  } catch (_) {}
  const resolved = mode === "system"
    ? (window.matchMedia && window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark")
    : mode;
  root.dataset.themeMode = mode;
  clearCustomThemeVars();
  if (preset === "custom") {
    try {
      const valid = validateThemeVars(JSON.parse(localStorage.getItem("md_theme_custom") || "{}"));
      if (valid) {
        updateColorScheme(mode);
        for (const [k, v] of Object.entries(valid)) root.style.setProperty(k, v);
        root.dataset.theme = "custom";
        syncThemeButtons(mode, "custom");
        return;
      }
    } catch (_) {}
    preset = "default";
  }
  if (MD_THEME_PRESET_MODES[preset]) {
    updateColorScheme(MD_THEME_PRESET_MODES[preset]);
    root.dataset.theme = preset;
    syncThemeButtons(mode, preset);
    return;
  }
  preset = "default";
  updateColorScheme(mode);
  root.dataset.theme = resolved === "light" ? "default-light" : "default-dark";
  syncThemeButtons(mode, preset);
}

function syncThemeButtons(mode, preset) {
  const toggleBtn = document.getElementById("theme-mode-toggle");
  if (toggleBtn) {
    const labels = { dark: "Dark", light: "Light", system: "System" };
    toggleBtn.textContent = labels[mode] || "System";
  }
  for (const b of document.querySelectorAll(".theme-mode-btn")) {
    b.classList.toggle("active", b.dataset.mode === mode);
  }
  for (const b of document.querySelectorAll(".theme-preset-btn")) {
    b.classList.toggle("active", b.dataset.preset === preset);
  }
  const presetNote = document.getElementById("theme-preset-mode-note");
  if (presetNote) {
    if (preset && preset !== "default" && preset !== "custom" && MD_THEME_PRESET_MODES[preset]) {
      const pm = MD_THEME_PRESET_MODES[preset] === "light" ? "Light" : "Dark";
      presetNote.textContent = "Fixed " + pm + " preset active — selecting a Color Mode above resets to Default.";
    } else {
      presetNote.textContent = "";
    }
  }
}

function syncUserPreferencesPatch(patch) {
  try {
    if (!document.body || !document.body.dataset.authUser) return;
    fetch("/api/preferences", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(patch),
      keepalive: true
    }).catch(() => {});
  } catch (_) {}
}

function setThemeMode(mode) {
  const clean = (mode === "dark" || mode === "light" || mode === "system") ? mode : "system";
  let nextPreset = "default";
  try {
    localStorage.setItem("md_theme_mode", clean);
    if (localStorage.getItem("md_theme_preset") !== "custom") {
      localStorage.setItem("md_theme_preset", "default");
    } else {
      nextPreset = "custom";
    }
  } catch (_) {}
  applyThemeState();
  syncUserPreferencesPatch({ theme_mode: clean, theme_preset: nextPreset });
}

function setThemePreset(preset) {
  const clean = (preset === "custom" || MD_THEME_PRESET_MODES[preset]) ? preset : "default";
  try {
    localStorage.setItem("md_theme_preset", clean);
  } catch (_) {}
  applyThemeState();
  syncUserPreferencesPatch({ theme_preset: clean });
}

function wireThemeControls() {
  const toggleBtn = document.getElementById("theme-mode-toggle");
  if (toggleBtn && !toggleBtn.dataset.wired) {
    toggleBtn.dataset.wired = "1";
    toggleBtn.addEventListener("click", () => {
      const order = ["system", "dark", "light"];
      const cur = document.documentElement.dataset.themeMode || "system";
      setThemeMode(order[(order.indexOf(cur) + 1) % order.length]);
    });
  }
  for (const b of document.querySelectorAll(".theme-mode-btn")) {
    if (b.dataset.wired) continue;
    b.dataset.wired = "1";
    b.addEventListener("click", () => setThemeMode(b.dataset.mode || "system"));
  }
  for (const b of document.querySelectorAll(".theme-preset-btn")) {
    if (b.dataset.wired) continue;
    b.dataset.wired = "1";
    b.addEventListener("click", () => setThemePreset(b.dataset.preset || "default"));
  }
  const fileInp = document.getElementById("theme-json-file");
  const statusEl = document.getElementById("theme-status-msg");
  if (fileInp && !fileInp.dataset.wired) {
    fileInp.dataset.wired = "1";
    fileInp.addEventListener("change", async () => {
      const f = fileInp.files && fileInp.files[0];
      if (!f) return;
      try {
        const parsed = JSON.parse(await f.text());
        const valid = validateThemeVars(parsed);
        if (!valid) {
          if (statusEl) statusEl.innerHTML = '<span class="badge badge-err">Invalid theme JSON: use safe hex/rgb/hsl color values for allowed CSS variables.</span>';
          return;
        }
        localStorage.setItem("md_theme_custom", JSON.stringify(valid));
        localStorage.setItem("md_theme_preset", "custom");
        applyThemeState();
        syncUserPreferencesPatch({ theme_preset: "custom", theme_custom: valid });
        if (statusEl) statusEl.innerHTML = '<span class="badge badge-ok">Applied custom theme (' + Object.keys(valid).length + ' variables)</span>';
      } catch (_) {
        if (statusEl) statusEl.innerHTML = '<span class="badge badge-err">Could not parse JSON theme file.</span>';
      }
    });
  }
  const expBtn = document.getElementById("theme-export-btn");
  if (expBtn && !expBtn.dataset.wired) {
    expBtn.dataset.wired = "1";
    expBtn.addEventListener("click", () => {
      const cs = getComputedStyle(document.documentElement);
      const obj = {};
      for (const k of MD_THEME_KEYS) obj[k] = cs.getPropertyValue(k).trim();
      const blob = new Blob([JSON.stringify(obj, null, 2)], { type: "application/json" });
      const a = document.createElement("a");
      a.href = URL.createObjectURL(blob);
      a.download = "music-daemon-theme.json";
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 1000);
    });
  }
  const resetBtn = document.getElementById("theme-reset-btn");
  if (resetBtn && !resetBtn.dataset.wired) {
    resetBtn.dataset.wired = "1";
    resetBtn.addEventListener("click", () => {
      try {
        localStorage.removeItem("md_theme_custom");
        localStorage.setItem("md_theme_preset", "default");
        localStorage.setItem("md_theme_mode", "system");
      } catch (_) {}
      applyThemeState();
      syncUserPreferencesPatch({ theme_mode: "system", theme_preset: "default" });
      if (statusEl) statusEl.innerHTML = '<span class="badge">Reset to Default (System)</span>';
    });
  }
  applyThemeState();
}

function writeLibraryPrefsCookie(form) {
  if (!form) return;
  try {
    const rg = form.querySelector('[name="group_rg"]');
    const data = {
      tab: (form.querySelector('[name="tab"]') || {}).value || "",
      sort: (form.querySelector('[name="sort"]') || {}).value || "",
      dir: (form.querySelector('[name="dir"]') || {}).value || "",
      genre: (form.querySelector('[name="genre"]') || {}).value || "",
      artist_mode: (form.querySelector('[name="artist_mode"]') || {}).value || "",
      density: document.body.dataset.density || ""
    };
    if (rg) data.group_rg = !!rg.checked;
    document.cookie = "md_library_prefs=" + encodeURIComponent(JSON.stringify(data)) + "; path=/; max-age=2592000; SameSite=Lax";
  } catch (_) {}
}

// Cookie-backed sort/filter/density preferences for /library (no client redirect flash)
function syncLibraryPrefs() {
  if (window.location.pathname !== "/library") return;
  const form = document.querySelector('form[action="/library"]');
  if (form && !form.dataset.prefsWired) {
    form.dataset.prefsWired = "1";
    form.addEventListener("submit", () => writeLibraryPrefsCookie(form));
    form.addEventListener("change", () => writeLibraryPrefsCookie(form));
  }
}

function syncSlskdThrottleReminder() {
  const el = document.getElementById("slskd-throttle-reminder");
  if (!el) return;
  if (document.cookie.indexOf("md_slskd_throttle_dismissed=1") !== -1) {
    el.remove();
    return;
  }
  const btn = document.getElementById("slskd-throttle-dismiss-btn");
  if (btn && !btn.dataset.wired) {
    btn.dataset.wired = "1";
    btn.addEventListener("click", () => {
      document.cookie = "md_slskd_throttle_dismissed=1; path=/; max-age=1209600; SameSite=Lax";
      el.remove();
    });
  }
}

function wirePriorityList(listId, rowSel, inputId, upSel, downSel) {
  const list = document.getElementById(listId);
  const inp = document.getElementById(inputId);
  if (!list || !inp || list.dataset.prioWired) return;
  list.dataset.prioWired = "1";
  const sync = () => {
    inp.value = Array.from(list.querySelectorAll(rowSel)).map(r => r.dataset.key).filter(Boolean).join(",");
  };
  list.addEventListener("click", (e) => {
    const up = e.target.closest(upSel), dn = e.target.closest(downSel);
    if (!up && !dn) return;
    const row = e.target.closest(rowSel);
    if (!row) return;
    if (up && row.previousElementSibling) list.insertBefore(row, row.previousElementSibling);
    if (dn && row.nextElementSibling) list.insertBefore(row.nextElementSibling, row);
    sync();
  });
}

document.addEventListener("DOMContentLoaded", () => {
  window.OverlayManager.init();
  syncSidebarState();
  wireThemeControls();
  wireFlashToasts(document);
  if (window.matchMedia) {
    try {
      window.matchMedia("(prefers-color-scheme: light)").addEventListener("change", () => {
        if ((localStorage.getItem("md_theme_mode") || "system") === "system") applyThemeState();
      });
    } catch (_) {}
  }

  const coverLabelFor = (img) => {
    const ctx = img.closest ? img.closest("[data-ctx-title],[data-ctx-artist]") : null;
    return (ctx && (ctx.dataset.ctxTitle || ctx.dataset.ctxArtist)) || img.getAttribute("alt") || "";
  };
  const bindCoverFallbacks = (root) => {
    for (const img of (root || document).querySelectorAll("img.thumb, img.thumb-sm")) {
      const fb = fallbackCoverSVG(coverLabelFor(img));
      if (!img.getAttribute("src")) img.src = fb;
      if (!img.dataset.fallbackBound) {
        img.dataset.fallbackBound = "1";
        img.addEventListener("error", () => {
          const curFb = fallbackCoverSVG(coverLabelFor(img));
          if (img.src !== curFb) img.src = curFb;
        }, { once: true });
      }
    }
  };
  bindCoverFallbacks(document);
  wireAllBulk();
  const pageScopeEl = document.querySelector("[data-search-page-scope]");
  if (pageScopeEl) {
    setSearchScope(pageScopeEl.getAttribute("data-search-page-scope") === "local" ? "local" : "remote", true);
  } else {
    setSearchScope(document.getElementById("global-search-scope")?.value || "local", true);
  }

  document.addEventListener("click", (e) => {
    const copyEl = e.target.closest("[data-copy-text], .track-path");
    if (copyEl && !e.altKey && !e.target.closest("a, button")) {
      const txt = (copyEl.dataset.copyText || copyEl.textContent || "").trim();
      if (txt) copyText(txt, copyEl.dataset.copyText ? copyEl : null);
    }
    const artLink = e.target.closest("a.md-artist-link[data-artist]");
    if (artLink && e.altKey) {
      const name = (artLink.dataset.artist || "").trim();
      if (name) {
        e.preventDefault();
        e.stopPropagation();
        if (typeof e.stopImmediatePropagation === "function") e.stopImmediatePropagation();
        window.mdNavigate("/artists/lookup?q=" + encodeURIComponent(name), false);
      }
    }
  }, true);

  function syncSideNavActive() {
    const path = window.location.pathname;
    const isLibraryDetail = path.startsWith("/release-groups/mbz/") || path.startsWith("/releases/mbz/") || path.startsWith("/albums/local");
    for (const a of document.querySelectorAll(".side-nav a")) {
      const href = a.getAttribute("href");
      const active = href === "/" ? path === "/" : (path === href || path.startsWith(href + "/") || (href === "/library" && isLibraryDetail));
      a.classList.toggle("active", active);
    }
  }

  function onMainContentReady(fromHistory, targetEl) {
    const path = window.location.pathname;
    syncSideNavActive();
    const h2 = document.querySelector("#main-content h2");
    if (h2 && h2.textContent.trim()) {
      const baseTitle = "music-daemon — " + h2.textContent.trim();
      window.__mdBaseTitle = baseTitle;
      document.title = (window.__mdPlayingPrefix || "") + baseTitle;
    }
    try {
      const sp = new URLSearchParams(window.location.search);
      if (path === "/search" && sp.has("scope")) {
        const sc = sp.get("scope");
        if (sc === "local" || sc === "remote" || sc === "unified") setSearchScope(sc, false);
      }
    } catch (_) {}
    if (targetEl && targetEl.id === "main-content") {
      if (typeof window.clearAlbumSelection === "function") window.clearAlbumSelection();
      if (typeof window.clearTrackSelection === "function") window.clearTrackSelection();
      if (typeof window.syncWantedTrackSelection === "function") window.syncWantedTrackSelection();
    }
    const scope = (targetEl && targetEl.querySelectorAll) ? targetEl : document;
    wireAllBulk();
    syncSidebarState();
    wireThemeControls();
    wireFlashToasts(scope);
    bindCoverFallbacks(scope);
    syncLibraryPrefs();
    syncSlskdThrottleReminder();
    wirePriorityList("lyr-priority-list", ".lyr-prio-row", "lyrics-priority-input", ".lyr-move-up", ".lyr-move-down");
    if (typeof highlightPlayingRow === "function") highlightPlayingRow();
    if (typeof applyAlbumTint === "function") applyAlbumTint();
    if (typeof refreshUploadStatusPill === "function") refreshUploadStatusPill();
    if (targetEl && targetEl.id === "main-content") {
      for (const m of document.querySelectorAll(".modal-backdrop.open")) {
        if (window.OverlayManager) window.OverlayManager.closeElement(m);
        else m.classList.remove("open");
      }
      if (typeof window.openAlbumTagsIfHash === "function") window.openAlbumTagsIfHash();
    }
    if (!window.__mdRuleScopeWired) {
      window.__mdRuleScopeWired = true;
      document.addEventListener("change", (ev) => {
        const sel = ev.target && ev.target.closest && ev.target.closest(".js-rule-scope-select");
        if (!sel) return;
        const form = sel.closest("form") || sel.parentElement;
        if (!form) return;
        const ignored = sel.value === "all" || sel.value === "albums" || sel.value === "none" || sel.value === "unmonitored";
        for (const box of form.querySelectorAll(".md-rule-types")) {
          box.classList.toggle("is-ignored", ignored);
        }
      });
    }
    if (!fromHistory && targetEl && targetEl.id === "main-content" && !window.location.hash) {
      window.scrollTo(0, 0);
    }
    if (fromHistory && path === "/import" && typeof window.initImportPage === "function") {
      window.initImportPage();
    }
  }
  window.mdExtractMBID = function mdExtractMBID(val) {
    const s = String(val || "").trim();
    const m = s.match(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/i);
    return m ? m[0].toLowerCase() : s;
  };
  document.addEventListener("submit", (ev) => {
    const form = ev.target;
    if (!form || !(form instanceof HTMLFormElement)) return;
    if (form.id === "match-album-form" || form.id === "match-artist-form" || form.id === "artist-merge-form") {
      for (const inp of form.querySelectorAll('input[name="target_release_mbid"], input[name="artist_mbid"], input[name="target_mbid"]')) {
        if (inp.value) inp.value = window.mdExtractMBID(inp.value);
      }
    }
  }, true);
  window.mdConfirmDialog = function mdConfirmDialog(opts) {
    const modal = document.getElementById("md-confirm-modal");
    if (!modal) {
      if (opts && opts.defaultValue !== undefined) {
        return Promise.resolve(window.prompt(opts.message || "", opts.defaultValue));
      }
      return Promise.resolve(window.confirm((opts && opts.message) || "Confirm?"));
    }
    const titleEl = document.getElementById("md-confirm-title");
    const msgEl = document.getElementById("md-confirm-message");
    const inpEl = document.getElementById("md-confirm-input");
    const checkWrap = document.getElementById("md-confirm-check-wrap");
    const checkEl = document.getElementById("md-confirm-check");
    const checkLabel = document.getElementById("md-confirm-check-label");
    const okBtn = document.getElementById("md-confirm-ok");
    const cancelBtn = document.getElementById("md-confirm-cancel");
    const cancelX = document.getElementById("md-confirm-cancel-x");
    const isPrompt = opts && opts.defaultValue !== undefined;
    const hasCheck = !!(opts && opts.checkboxLabel);
    if (titleEl) titleEl.textContent = (opts && opts.title) || (isPrompt ? "Enter Value" : "Confirm Action");
    if (msgEl) msgEl.textContent = (opts && opts.message) || "";
    if (inpEl) {
      inpEl.style.display = isPrompt ? "block" : "none";
      inpEl.value = isPrompt ? String(opts.defaultValue || "") : "";
    }
    if (checkWrap && checkEl && checkLabel) {
      checkWrap.style.display = hasCheck ? "flex" : "none";
      checkEl.checked = hasCheck ? opts.checkboxDefault !== false : false;
      checkLabel.textContent = hasCheck ? String(opts.checkboxLabel) : "";
    }
    if (okBtn) {
      okBtn.textContent = (opts && opts.confirmLabel) || (isPrompt ? "OK" : "Confirm");
      okBtn.className = (opts && opts.danger) ? "btn-danger" : "btn-primary";
    }
    return new Promise((resolve) => {
      let settled = false;
      const finish = (val) => {
        if (settled) return;
        settled = true;
        okBtn?.removeEventListener("click", onOK);
        cancelBtn?.removeEventListener("click", onCancel);
        cancelX?.removeEventListener("click", onCancel);
        inpEl?.removeEventListener("keydown", onInpKey);
        OverlayManager.closeElement(modal);
        resolve(val);
      };
      const onOK = () => {
        if (isPrompt) return finish(inpEl ? inpEl.value : "");
        if (hasCheck) return finish({ confirmed: true, checked: !!(checkEl && checkEl.checked) });
        return finish(true);
      };
      const onCancel = () => finish(isPrompt ? null : (hasCheck ? { confirmed: false, checked: false } : false));
      const onInpKey = (ev) => {
        if (ev.key === "Enter") { ev.preventDefault(); onOK(); }
      };
      okBtn?.addEventListener("click", onOK);
      cancelBtn?.addEventListener("click", onCancel);
      cancelX?.addEventListener("click", onCancel);
      inpEl?.addEventListener("keydown", onInpKey);
      OverlayManager.openModal(modal);
      if (isPrompt && inpEl) { inpEl.focus(); inpEl.select(); }
    });
  };
  // Delegated handler for safe album file removal on the Storage visualizer tab.
  document.addEventListener("click", (ev) => {
    const btn = ev.target.closest("[data-storage-remove-album]");
    if (!btn || btn.disabled) return;
    ev.preventDefault();
    const title = btn.dataset.title || "this album";
    const action = btn.dataset.action || "";
    const albumId = btn.dataset.albumId || "";
    const artistMbid = btn.dataset.artistMbid || "";
    const redirect = btn.dataset.redirect || "/maintenance/health?tab=storage&mode=albums";
    if (!action) return;
    const opts = {
      title: "Remove Album Files",
      message: "Delete writable audio files for \"" + title + "\" from disk?",
      confirmLabel: "Remove Files",
      danger: true,
    };
    if (artistMbid) {
      opts.checkboxLabel = "Unmonitor artist so it doesn't silently re-download";
      opts.checkboxDefault = true;
    }
    window.mdConfirmDialog(opts).then((res) => {
      const confirmed = typeof res === "object" && res !== null ? !!res.confirmed : !!res;
      if (!confirmed) return;
      const form = document.createElement("form");
      form.method = "post";
      form.action = action;
      const addField = (name, val) => {
        if (!val) return;
        const inp = document.createElement("input");
        inp.type = "hidden";
        inp.name = name;
        inp.value = val;
        form.appendChild(inp);
      };
      addField("redirect", redirect);
      if (action === "/library/albums/batch") {
        addField("action", "delete");
        addField("album_ids", albumId);
      }
      if (typeof res === "object" && res !== null && res.checked && artistMbid) {
        addField("unmonitor", "1");
        addField("artist_mbid", artistMbid);
      }
      document.body.appendChild(form);
      form.submit();
    });
  });

  // Shortcut precedence: Esc closes topmost OverlayManager overlay; ? opens shortcuts help; / focuses search; Space/arrows control player when no modal/input is focused.
  document.addEventListener("keydown", (ev) => {
    if (ev.key === "?" && !ev.ctrlKey && !ev.metaKey && !ev.altKey) {
      const ae = document.activeElement;
      if (ae && ae.matches("input, textarea, select, [contenteditable]")) return;
      const sm = document.getElementById("md-shortcuts-modal");
      if (sm) {
        ev.preventDefault();
        OverlayManager.openModal(sm);
      }
    }
  });
  const dz = document.getElementById("cover-dropzone");
  if (dz && !dz.dataset.keyWired) {
    dz.dataset.keyWired = "1";
    dz.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter" || ev.key === " ") {
        ev.preventDefault();
        document.getElementById("cover-file-input")?.click();
      }
    });
  }
  window.syncBulkBarBodyClass = function syncBulkBarBodyClass() {
    const anyOpen = !!document.querySelector(".floating-bulk-bar.open");
    document.body.classList.toggle("has-bulk-bar", anyOpen);
  };

  function syncLayoutChromeHeights() {
    const root = document.documentElement;
    const topbar = document.querySelector(".topbar");
    const dock = document.querySelector(".bottom-dock");
    if (topbar) root.style.setProperty("--topbar-h", Math.ceil(topbar.getBoundingClientRect().height) + "px");
    if (dock) root.style.setProperty("--dock-h", Math.ceil(dock.getBoundingClientRect().height) + "px");
  }
  syncLayoutChromeHeights();
  if (typeof ResizeObserver === "function") {
    const ro = new ResizeObserver(syncLayoutChromeHeights);
    const topbar = document.querySelector(".topbar");
    const dock = document.querySelector(".bottom-dock");
    if (topbar) ro.observe(topbar);
    if (dock) ro.observe(dock);
  }
  window.addEventListener("resize", syncLayoutChromeHeights);

  function collectInflightButtons(elt) {
    if (!elt) return [];
    const btns = [];
    if (elt.tagName === "BUTTON") btns.push(elt);
    if (elt.querySelectorAll) {
      for (const b of elt.querySelectorAll('button[type="submit"], button:not([type]), button[hx-post], button[hx-delete], button[hx-put], button[hx-patch]')) {
        if (!btns.includes(b)) btns.push(b);
      }
    }
    return btns;
  }

  function setInflightDisabled(elt, disabled) {
    if (!elt || !elt.dataset) return;
    if (disabled) {
      elt.dataset.mdInflight = "1";
      for (const b of collectInflightButtons(elt)) {
        if (!b.disabled) {
          b.disabled = true;
          b.dataset.mdDisabledByInflight = "1";
          b.classList.add("is-loading");
          b.setAttribute("aria-busy", "true");
        }
      }
    } else {
      delete elt.dataset.mdInflight;
      for (const b of collectInflightButtons(elt)) {
        if (b.dataset.mdDisabledByInflight === "1") {
          b.disabled = false;
          delete b.dataset.mdDisabledByInflight;
          b.classList.remove("is-loading");
          b.removeAttribute("aria-busy");
        }
      }
    }
  }

  const activePollXHRs = new Set();
  const pollTrackers = new Map();
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") {
      const now = Date.now();
      for (const st of pollTrackers.values()) {
        st.startedAt = now;
      }
    }
  });
  const isPollElt = (elt) => !!(elt && elt.getAttribute && (elt.getAttribute("hx-trigger") || "").includes("every "));
  const isBoundedPollElt = (elt) => !!(elt && elt.getAttribute && (elt.getAttribute("hx-trigger") || "").includes("every 1s"));
  const isRecoverablePollElt = (elt) => {
    const trig = (elt && elt.getAttribute && elt.getAttribute("hx-trigger")) || "";
    return trig.includes("every 1s") || trig.includes("every 2s") || trig.includes("every 3s") || (elt && elt.dataset && elt.dataset.pollRecoverable === "1");
  };
  const pollKeyFor = (elt) => (elt && (elt.id || (elt.getAttribute && elt.getAttribute("hx-get")))) || "";
  const stopPollingWithNotice = (elt, reason) => {
    if (!elt) return;
    const pollUrl = elt.getAttribute("hx-get") || "";
    const swapMode = elt.getAttribute("hx-swap") || "outerHTML";
    const selectAttr = elt.getAttribute("hx-select") || "";
    const targetAttr = elt.getAttribute("hx-target") || "";
    elt.removeAttribute("hx-trigger");
    if (window.htmx && window.htmx.process) window.htmx.process(elt);
    pollTrackers.delete(pollKeyFor(elt));
    const existing = elt.querySelector(".md-poll-recovery");
    if (existing) existing.remove();
    const notice = document.createElement("div");
    notice.className = "card md-poll-recovery";
    notice.style.cssText = "display:flex;align-items:center;justify-content:space-between;gap:0.75rem;flex-wrap:wrap;border-color:var(--warn);margin-bottom:0.75rem;";
    const msg = document.createElement("span");
    msg.className = "badge badge-warn";
    msg.textContent = reason;
    const btn = document.createElement("button");
    btn.type = "button";
    btn.textContent = "Retry";
    btn.addEventListener("click", () => {
      notice.remove();
      if (pollUrl && window.htmx && window.htmx.ajax) {
        const opts = { target: targetAttr || elt, swap: swapMode };
        if (selectAttr) opts.select = selectAttr;
        window.htmx.ajax("GET", pollUrl, opts);
      } else {
        window.location.reload();
      }
    });
    notice.append(msg, btn);
    elt.prepend(notice);
  };

  document.body.addEventListener("htmx:beforeRequest", (ev) => {
    const elt = ev.detail && ev.detail.elt;
    const xhr = ev.detail && ev.detail.xhr;
    const target = ev.detail && ev.detail.target;
    if (target && (target.id === "main-content" || target.id === "activity-results") && !isPollElt(elt)) {
      for (const pXhr of activePollXHRs) {
        try { pXhr.abort(); } catch (_) {}
      }
      activePollXHRs.clear();
      pollTrackers.clear();
    }
    if (isBoundedPollElt(elt)) {
      const key = pollKeyFor(elt);
      const now = Date.now();
      let st = pollTrackers.get(key);
      if (!st) {
        st = { startedAt: now, count: 0 };
        pollTrackers.set(key, st);
      }
      st.count += 1;
      if (st.count > 30 || (now - st.startedAt) > 30000) {
        ev.preventDefault();
        stopPollingWithNotice(elt, "Still waiting on remote response — polling paused after 30s.");
        return;
      }
    }
    if (isPollElt(elt) && xhr) {
      xhr._mdPollPath = window.location.pathname + window.location.search;
      activePollXHRs.add(xhr);
    }
    const verb = ((ev.detail && ev.detail.requestConfig && ev.detail.requestConfig.verb) || "get").toLowerCase();
    if (!elt || verb === "get") return;
    if (elt.dataset && elt.dataset.mdInflight === "1") {
      ev.preventDefault();
      return;
    }
    setInflightDisabled(elt, true);
  });

  document.body.addEventListener("htmx:beforeSwap", (ev) => {
    const xhr = ev.detail && ev.detail.xhr;
    const target = ev.detail && ev.detail.target;
    if (xhr && xhr._mdPollPath && xhr._mdPollPath !== (window.location.pathname + window.location.search)) {
      ev.detail.shouldSwap = false;
      return;
    }
    if (target && target.id === "queue-rows") {
      const ae = document.activeElement;
      if (target.querySelector("details[open]") || (ae && target.contains(ae) && ae.matches("input, button, summary, select, textarea"))) {
        ev.detail.shouldSwap = false;
        if (!document.getElementById("queue-poll-paused-note")) {
          const note = document.createElement("div");
          note.id = "queue-poll-paused-note";
          note.className = "badge badge-warn";
          note.style.marginBottom = "0.5rem";
          note.textContent = "Live refresh paused while interacting with queue.";
          target.prepend(note);
        }
      }
    }
    if (target && target.id === "duplicates-container") {
      if (target.querySelector("input.dup-check:checked")) {
        ev.detail.shouldSwap = false;
        if (!document.getElementById("dup-poll-paused-note")) {
          const note = document.createElement("div");
          note.id = "dup-poll-paused-note";
          note.className = "badge badge-warn";
          note.style.marginBottom = "0.5rem";
          note.textContent = "Live refresh paused while items are selected.";
          target.prepend(note);
        }
      }
    }
  });

  const clearHtmxInflight = (ev) => {
    const elt = ev.detail && ev.detail.elt;
    const xhr = ev.detail && ev.detail.xhr;
    if (xhr) activePollXHRs.delete(xhr);
    if (elt) setInflightDisabled(elt, false);
  };
  document.body.addEventListener("htmx:afterRequest", clearHtmxInflight);
  document.body.addEventListener("htmx:sendError", clearHtmxInflight);

  // Visibility-gated /ping RTT + Server-Timing measurement + live artist refresh on library mutations.
  let lastPingText = "";
  let lastPingAt = 0;
  let lastLibrarySeq = null;
  let pendingArtistRefresh = false;

  const hasOpenInteractiveOverlay = () => {
    return !!document.querySelector(".modal-backdrop.open, #album-ctx-menu.open, details.menu[open]");
  };

  const refreshArtistPageInPlace = () => {
    const path = window.location.pathname || "";
    if (!path.startsWith("/artists/mbz/") && !path.startsWith("/artists/local")) return;
    if (document.visibilityState !== "visible") return;
    if (hasOpenInteractiveOverlay()) {
      pendingArtistRefresh = true;
      return;
    }
    pendingArtistRefresh = false;
    const reqPath = window.location.pathname + window.location.search;
    fetch(window.location.href, { headers: { "X-Requested-With": "md-live-refresh" }, credentials: "same-origin" })
      .then((r) => r.ok ? r.text() : "")
      .then((html) => {
        if (!html || hasOpenInteractiveOverlay()) return;
        if ((window.location.pathname + window.location.search) !== reqPath) return;
        const doc = new DOMParser().parseFromString(html, "text/html");
        for (const id of ["artist-header-counts", "artist-mismatched-albums", "artist-discography", "artist-local-albums"]) {
          const nextEl = doc.getElementById(id);
          const curEl = document.getElementById(id);
          if (nextEl && curEl && curEl.innerHTML !== nextEl.innerHTML) {
            const openDetails = new Set();
            curEl.querySelectorAll("details[open]").forEach((d, idx) => {
              const key = d.id || d.getAttribute("data-key") || (d.querySelector("summary")?.textContent?.trim() || ("idx:" + idx));
              openDetails.add(key);
            });
            const focusId = (document.activeElement && curEl.contains(document.activeElement)) ? document.activeElement.id : "";
            curEl.innerHTML = nextEl.innerHTML;
            if (openDetails.size > 0) {
              curEl.querySelectorAll("details").forEach((d, idx) => {
                const key = d.id || d.getAttribute("data-key") || (d.querySelector("summary")?.textContent?.trim() || ("idx:" + idx));
                if (openDetails.has(key)) d.setAttribute("open", "");
              });
            }
            if (window.htmx && typeof window.htmx.process === "function") window.htmx.process(curEl);
            bindCoverFallbacks(curEl);
            if (focusId) {
              const restored = document.getElementById(focusId);
              if (restored && typeof restored.focus === "function") restored.focus();
            }
          }
        }
        if (typeof highlightPlayingRow === "function") highlightPlayingRow();
      })
      .catch(() => {});
  };

  const measureFooterPing = (force) => {
    if (document.visibilityState !== "visible") return;
    const now = Date.now();
    if (!force && lastPingAt && (now - lastPingAt) < 10000) return;
    lastPingAt = now;
    const t0 = performance.now();
    fetch("/ping", { method: "GET", cache: "no-store", credentials: "same-origin" })
      .then((resp) => {
        const rtt = Math.round(performance.now() - t0);
        const st = resp.headers.get("Server-Timing") || "";
        const m = /app;dur=([0-9.]+)/.exec(st);
        const appMs = m ? Math.round(parseFloat(m[1])) : null;
        lastPingText = appMs !== null ? ("RTT " + rtt + "ms · app " + appMs + "ms") : ("RTT " + rtt + "ms");
        const el = document.getElementById("footer-rtt");
        if (el) el.textContent = lastPingText;
        const seq = resp.headers.get("X-Library-Seq");
        if (seq !== null && seq !== "") {
          if (lastLibrarySeq !== null && lastLibrarySeq !== seq) {
            refreshArtistPageInPlace();
          }
          lastLibrarySeq = seq;
        }
      })
      .catch(() => {});
  };
  document.addEventListener("click", () => {
    if (pendingArtistRefresh && !hasOpenInteractiveOverlay()) {
      setTimeout(refreshArtistPageInPlace, 50);
    }
  });
  setInterval(() => measureFooterPing(true), 15000);
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") measureFooterPing(false);
  });
  document.body.addEventListener("htmx:afterSwap", (ev) => {
    const target = ev.detail && ev.detail.target;
    if (target && !isPollElt(target)) {
      pollTrackers.delete(pollKeyFor(target));
    }
    const el = document.getElementById("footer-rtt");
    if (el && lastPingText && !el.textContent) el.textContent = lastPingText;
    if (target && target.id === "main-content") {
      const scopeEl = document.querySelector("[data-search-page-scope]");
      if (scopeEl) {
        const s = scopeEl.getAttribute("data-search-page-scope");
        setSearchScope(s === "local" ? "local" : "remote", true);
      }
      measureFooterPing(false);
    }
    onMainContentReady(false, target);
  });
  setTimeout(() => measureFooterPing(false), 1500);

  function isHTMXConfirmTarget(el) {
    if (!el || !el.hasAttribute) return false;
    if (el.hasAttribute("hx-post") || el.hasAttribute("hx-delete") || el.hasAttribute("hx-put") || el.hasAttribute("hx-patch") || el.hasAttribute("hx-get")) {
      return true;
    }
    if ((el.tagName === "FORM" || el.tagName === "A") && el.getAttribute("hx-boost") !== "false" && el.closest && el.closest('[hx-boost="true"]')) {
      return true;
    }
    return false;
  }

  document.addEventListener("submit", (ev) => {
    const form = ev.target;
    if (!form || form.tagName !== "FORM") return;
    if (isHTMXConfirmTarget(form)) return;
    if (form.dataset.confirm && !window.confirm(form.dataset.confirm)) {
      ev.preventDefault();
      ev.stopImmediatePropagation();
    }
  }, true);

  document.body.addEventListener("htmx:confirm", (ev) => {
    const elt = ev.detail && ev.detail.elt;
    if (!elt || !elt.dataset || !elt.dataset.confirm) return;
    ev.preventDefault();
    if (window.confirm(elt.dataset.confirm)) {
      ev.detail.issueRequest(true);
    }
  });

  document.addEventListener("submit", (ev) => {
    const form = ev.target;
    if (!form || form.tagName !== "FORM") return;
    if ((form.method || "get").toLowerCase() === "get") return;
    if (form.hasAttribute("hx-post") || form.hasAttribute("hx-boost")) return;
    if (form.dataset.mdSubmitting === "1") {
      ev.preventDefault();
      return;
    }
    setInflightDisabled(form, true);
    form.dataset.mdSubmitting = "1";
    window.setTimeout(() => {
      delete form.dataset.mdSubmitting;
      setInflightDisabled(form, false);
    }, 15000);
  });
  document.body.addEventListener("htmx:pushedIntoHistory", syncSideNavActive);
  window.addEventListener("popstate", syncSideNavActive);
  document.body.addEventListener("htmx:afterSettle", () => {
    wireFlashToasts(document);
    if (typeof window.syncBulkBarBodyClass === "function") window.syncBulkBarBodyClass();
  });
  document.body.addEventListener("htmx:historyRestore", () => onMainContentReady(true, document.getElementById("main-content")));
  document.body.addEventListener("showToast", (ev) => {
    const d = ev.detail || {};
    if (d.message) showFlashToast(d.message, !!d.error);
  });
  document.body.addEventListener("refreshLibraryTracks", () => {
    if (window.location.pathname === "/library" && window.htmx) {
      window.htmx.ajax("GET", window.location.pathname + window.location.search, {
        target: "#main-content",
        select: "#main-content",
        swap: "outerHTML"
      });
    }
  });
  function extractXHRMessage(xhr, fallback) {
    const raw = (xhr && typeof xhr.responseText === "string") ? xhr.responseText.trim() : "";
    if (!raw) return fallback;
    try {
      const parsed = JSON.parse(raw);
      if (parsed && (parsed.error || parsed.message)) return String(parsed.error || parsed.message);
    } catch (_) {}
    const plain = raw.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").trim();
    return plain ? plain.slice(0, 280) : fallback;
  }
  document.body.addEventListener("htmx:beforeRequest", (ev) => {
    const elt = ev && ev.detail && ev.detail.elt;
    const modal = elt && elt.closest ? elt.closest(".modal-backdrop") : null;
    if (modal) {
      const prevErr = modal.querySelector(".modal-htmx-error");
      if (prevErr) prevErr.remove();
    }
  });
  document.body.addEventListener("htmx:responseError", (ev) => {
    const elt = ev && ev.detail && ev.detail.elt;
    if (elt && elt.id === "status-footer") return;
    const xhr = ev && ev.detail ? ev.detail.xhr : null;
    const status = xhr ? xhr.status : 0;
    if (isRecoverablePollElt(elt)) {
      stopPollingWithNotice(elt, "Live update failed (HTTP " + (status || "error") + ").");
      return;
    }
    const msg = extractXHRMessage(xhr, status === 404 ? "Item no longer exists — refresh to update view." : ("Request failed (HTTP " + (status || "error") + ") — please try again."));
    const openModal = (elt && elt.closest && elt.closest(".modal-backdrop.open")) || document.querySelector(".modal-backdrop.open");
    if (openModal) {
      const host = openModal.querySelector("form") || openModal.querySelector(".modal-box");
      if (host) {
        let errBanner = host.querySelector(".modal-htmx-error");
        if (!errBanner) {
          errBanner = document.createElement("div");
          errBanner.className = "modal-htmx-error banner-warn";
          errBanner.style.cssText = "padding:0.45rem 0.65rem;border:1px solid var(--danger);border-radius:var(--radius);margin-bottom:0.65rem;font-size:0.84rem;color:var(--danger);";
          host.prepend(errBanner);
        }
        errBanner.textContent = msg;
      }
    }
    showFlashToast(msg, true);
  });
  document.body.addEventListener("htmx:sendError", (ev) => {
    const elt = ev && ev.detail && ev.detail.elt;
    if (isRecoverablePollElt(elt)) {
      stopPollingWithNotice(elt, "Network error during live update.");
      return;
    }
    showFlashToast("Network error — request could not be sent.", true);
  });

  // Keyset cursor stack for /library ← Prev navigation, plus delegated data-confirm & modal actions.
  const libStackKey = () => {
    const u = new URL(window.location.href);
    return "md_lib_cursors:" + ["tab", "sort", "dir", "q", "genre", "artist_mode", "group_rg", "starred", "starred_cutoff", "folder"].map((k) => u.searchParams.get(k) || "").join("|");
  };
  document.addEventListener("click", (ev) => {
    const confirmEl = ev.target.closest("[data-confirm]");
    if (confirmEl && confirmEl.tagName !== "FORM" && !isHTMXConfirmTarget(confirmEl)) {
      if (!window.confirm(confirmEl.dataset.confirm)) {
        ev.preventDefault();
        ev.stopImmediatePropagation();
        return;
      }
    }
    const nextLink = ev.target.closest("a[data-lib-next]");
    if (nextLink && nextLink.dataset.nextCursor) {
      try {
        const curUrl = new URL(window.location.href);
        const curCursor = curUrl.searchParams.get("cursor") || "";
        const key = libStackKey();
        const stack = JSON.parse(sessionStorage.getItem(key) || "[]");
        stack.push(curCursor);
        if (stack.length > 50) stack.shift();
        sessionStorage.setItem(key, JSON.stringify(stack));
      } catch (_) {}
      return;
    }
    const prevLink = ev.target.closest("a[data-lib-prev]");
    if (prevLink) {
      if (ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey) return;
      ev.preventDefault();
      let dest = prevLink.getAttribute("href") || "";
      try {
        const key = libStackKey();
        const stack = JSON.parse(sessionStorage.getItem(key) || "[]");
        if (stack.length > 0) {
          const prevCursor = stack.pop();
          sessionStorage.setItem(key, JSON.stringify(stack));
          const targetUrl = new URL(prevLink.href, window.location.origin);
          if (prevCursor) targetUrl.searchParams.set("cursor", prevCursor);
          else targetUrl.searchParams.delete("cursor");
          dest = targetUrl.pathname + targetUrl.search;
        }
      } catch (_) {}
      if (dest) window.mdNavigate(dest, false);
      return;
    }
    const openId = ev.target.closest("[data-modal-open]");
    if (openId) {
      const m = document.getElementById(openId.dataset.modalOpen);
      if (m) window.OverlayManager.openModal(m);
      return;
    }
    const closeId = ev.target.closest("[data-modal-close]");
    if (closeId) {
      const m = document.getElementById(closeId.dataset.modalClose);
      if (m) window.OverlayManager.closeElement(m);
      return;
    }
    if (ev.target && ev.target.classList && ev.target.classList.contains("modal-backdrop") && ev.target.dataset.backdropClose === "1") {
      ev.target.classList.remove("open");
      return;
    }
    const lbImg = ev.target.closest("[data-cover-lightbox]");
    if (lbImg && typeof window.openCoverLightbox === "function") {
      window.openCoverLightbox(lbImg.src, lbImg.alt || "");
      return;
    }
    const scopeBtn = ev.target.closest("[data-search-scope-btn]");
    if (scopeBtn) {
      const sc = scopeBtn.getAttribute("data-search-scope-btn");
      setSearchScope(sc === "local" ? "local" : "remote", false);
    }
    const actBtn = ev.target.closest("[data-ui-action]");
    if (!actBtn) return;
    const act = actBtn.dataset.uiAction;
    if (act === "inspect-dup" && typeof window.openInspectInline === "function") window.openInspectInline(actBtn);
    else if (act === "artist-merge" && typeof window.openArtistMergeModal === "function") window.openArtistMergeModal([actBtn.dataset.artist], actBtn.dataset.artist, actBtn.dataset.mbid);
    else if (act === "transcode-modal" && typeof window.openTranscodeModalFromBtn === "function") window.openTranscodeModalFromBtn(actBtn);
    else if (act === "cover-modal" && typeof window.openCoverModalFromBtn === "function") window.openCoverModalFromBtn(actBtn);
    else if (act === "edit-album-modal" && typeof window.openEditAlbumModalFromBtn === "function") window.openEditAlbumModalFromBtn(actBtn);
    else if (act === "preview-switch-edition") {
      const modal = document.getElementById("switch-edition-modal");
      const mbidIn = document.getElementById("switch-edition-target-mbid");
      const lblEl = document.getElementById("switch-edition-target-label");
      const diffEl = document.getElementById("switch-edition-diff");
      const codeEl = document.getElementById("switch-edition-mbid-code");
      const prevLink = document.getElementById("switch-edition-preview-link");
      const targetMBID = actBtn.dataset.targetMbid || "";
      if (mbidIn) mbidIn.value = targetMBID;
      if (lblEl) lblEl.textContent = actBtn.dataset.targetLabel || targetMBID;
      if (codeEl) codeEl.textContent = targetMBID;
      if (prevLink) prevLink.href = actBtn.dataset.previewUrl || ("/releases/mbz/" + encodeURIComponent(targetMBID));
      const ownedTracks = document.querySelectorAll("#match-album-track-ids span").length;
      const ownedDiscs = parseInt(actBtn.dataset.ownedDiscs || "0", 10);
      const targetTracks = parseInt(actBtn.dataset.targetTracks || "0", 10);
      const targetDiscs = parseInt(actBtn.dataset.targetDiscs || "0", 10);
      if (diffEl) {
        const ownedStr = ownedTracks + " owned track" + (ownedTracks === 1 ? "" : "s") + (ownedDiscs > 0 ? " (" + ownedDiscs + " disc" + (ownedDiscs === 1 ? "" : "s") + ")" : "");
        const targetStr = (targetTracks > 0 ? targetTracks + " track" + (targetTracks === 1 ? "" : "s") : "unknown tracks") + (targetDiscs > 0 ? " (" + targetDiscs + " disc" + (targetDiscs === 1 ? "" : "s") + ")" : "");
        const mismatch = targetTracks > 0 && ownedTracks > 0 && targetTracks !== ownedTracks;
        diffEl.innerHTML = escHtml(ownedStr + " → " + targetStr) + (mismatch ? ' <span class="badge badge-warn">Track count differs</span>' : "");
      }
      if (modal) OverlayManager.openModal(modal);
    }
    else if (act === "match-album-modal" && typeof window.openMatchAlbumModal === "function") window.openMatchAlbumModal();
    else if (act === "replace-album-modal" && typeof window.openReplaceAlbumModal === "function") window.openReplaceAlbumModal(actBtn.dataset.mbid || "", actBtn.dataset.trackId || "", actBtn.dataset.title || "", actBtn.dataset.artist || "");
    else if (act === "toggle-pseudo-titles" && typeof window.toggleReleasePseudoTitles === "function") window.toggleReleasePseudoTitles();
    else if (act === "clear-wanted-sel" && typeof window.clearWantedTrackSelection === "function") window.clearWantedTrackSelection();
    else if (act === "submit-wanted-sel" && typeof window.submitWantedSelectedTracks === "function") window.submitWantedSelectedTracks();
    else if (act === "run-match-album-search" && typeof window.runMatchAlbumSearch === "function") window.runMatchAlbumSearch();
    else if (act === "fingerprint-match-album" && typeof window.fingerprintMatchAlbum === "function") window.fingerprintMatchAlbum();
    else if (act === "logs-pause" && typeof window.toggleLogsPause === "function") window.toggleLogsPause();
    else if (act === "logs-copy" && typeof window.copyVisibleLogs === "function") window.copyVisibleLogs(actBtn);
    else if (act === "logs-download" && typeof window.downloadVisibleLogs === "function") window.downloadVisibleLogs();
    else if (act === "logs-save-prefs" && typeof window.saveLogsPrefsCookie === "function") window.saveLogsPrefsCookie();
    else if (act === "toggle-sidebar" && typeof window.toggleSidebar === "function") window.toggleSidebar();
    else if (act === "toggle-search-scope" && typeof window.toggleSearchScope === "function") window.toggleSearchScope();
    else if (act === "player-cover-lightbox" && typeof window.openCoverLightbox === "function") {
      const title = document.getElementById("player-album-link")?.textContent || document.getElementById("player-title-link")?.textContent || "Artwork";
      window.openCoverLightbox(actBtn.src, title);
    } else if (act === "player-rg" && typeof window.togglePlayerReplayGain === "function") window.togglePlayerReplayGain();
    else if (act === "player-prev" && typeof window.prevAudioTrack === "function") window.prevAudioTrack();
    else if (act === "player-play" && typeof window.toggleAudioPlay === "function") window.toggleAudioPlay();
    else if (act === "player-next" && typeof window.nextAudioTrack === "function") window.nextAudioTrack();
    else if (act === "player-mute" && typeof window.togglePlayerMute === "function") window.togglePlayerMute();
    else if (act === "player-shuffle" && typeof window.toggleShuffle === "function") window.toggleShuffle();
    else if (act === "player-repeat" && typeof window.cycleRepeat === "function") window.cycleRepeat();
    else if (act === "player-queue-pop" && typeof window.togglePlayerQueuePop === "function") window.togglePlayerQueuePop();
    else if (act === "player-close" && typeof window.closeAudioPreview === "function") window.closeAudioPreview();
    else if (act === "close-cover-modal" && typeof window.closeCoverModal === "function") window.closeCoverModal();
    else if (act === "trigger-click" && actBtn.dataset.targetId) document.getElementById(actBtn.dataset.targetId)?.click();
    else if (act === "load-remote-covers" && typeof window.loadRemoteCoverProposals === "function") window.loadRemoteCoverProposals();
    else if (act === "close-cover-lightbox" && typeof window.closeCoverLightbox === "function") window.closeCoverLightbox();
    else if (act === "clear-album-sel" && typeof window.clearAlbumSelection === "function") window.clearAlbumSelection();
    else if (act === "select-visible-albums" && typeof window.selectVisibleAlbums === "function") window.selectVisibleAlbums();
    else if (act === "select-all-albums" && typeof window.selectAllAlbums === "function") window.selectAllAlbums();
    else if (act === "album-bulk-acquire" && typeof window.submitAlbumBulkAcquire === "function") window.submitAlbumBulkAcquire();
    else if (act === "open-delete-artist-modal") {
      for (const d of document.querySelectorAll("details.menu[open]")) d.removeAttribute("open");
      const modal = document.getElementById("delete-artist-modal");
      const step1 = document.getElementById("delete-artist-step-1");
      const step2 = document.getElementById("delete-artist-step-2");
      if (step1) step1.style.display = "";
      if (step2) step2.style.display = "none";
      if (modal) {
        if (window.OverlayManager) window.OverlayManager.openModal(modal);
        else modal.classList.add("open");
      }
    } else if (act === "delete-artist-step-2") {
      const step1 = document.getElementById("delete-artist-step-1");
      const step2 = document.getElementById("delete-artist-step-2");
      if (step1) step1.style.display = "none";
      if (step2) step2.style.display = "";
    }
    else if (act === "open-merge-modal" && typeof window.openMergeModal === "function") window.openMergeModal();
    else if (act === "open-merge-candidate" && typeof window.openMergeModalForIDs === "function") {
      const ids = (actBtn.dataset.albumIds || "").split(",").filter(Boolean);
      window.openMergeModalForIDs(ids, actBtn.dataset.title || "", actBtn.dataset.artist || "", actBtn.dataset.mbid || "", actBtn.dataset.autoDiscs === "1");
    }
    else if (act === "album-batch" && typeof window.submitAlbumBatch === "function") window.submitAlbumBatch(actBtn.dataset.batchAction || "", actBtn.dataset.confirmBatch === "1");
    else if (act === "export-album-m3u" && typeof window.exportAlbumBatchM3U === "function") window.exportAlbumBatchM3U();
    else if (act === "push-navidrome" && typeof window.pushBatchToNavidrome === "function") window.pushBatchToNavidrome(actBtn.dataset.kind || "");
    else if (act === "clear-track-sel" && typeof window.clearTrackSelection === "function") window.clearTrackSelection();
    else if (act === "play-selected-tracks" && typeof window.playSelectedTracks === "function") window.playSelectedTracks();
    else if (act === "open-batch-track-modal" && typeof window.openBatchTrackModal === "function") window.openBatchTrackModal();
    else if (act === "open-split-modal" && typeof window.openSplitModal === "function") window.openSplitModal();
    else if (act === "track-batch" && typeof window.submitTrackBatch === "function") window.submitTrackBatch(actBtn.dataset.batchAction || "", actBtn.dataset.confirmBatch === "1");
    else if (act === "export-track-m3u" && typeof window.exportTrackBatchM3U === "function") window.exportTrackBatchM3U();
    else if (act === "refresh-merge-preview" && typeof window.refreshMergePreview === "function") window.refreshMergePreview();
    else if (act === "search-edit-track-mb" && typeof window.searchEditTrackMB === "function") window.searchEditTrackMB();
    else if (act === "fingerprint-edit-track" && typeof window.fingerprintEditTrack === "function") window.fingerprintEditTrack();
    else if (act === "save-track-lyrics" && typeof window.saveTrackLyricsOnly === "function") window.saveTrackLyricsOnly();
    else if (act === "run-replace-album-search" && typeof window.runReplaceAlbumSearch === "function") window.runReplaceAlbumSearch();
    else if (act === "close-top-modal" && typeof window.closeTopModal === "function") window.closeTopModal();
    else if (act === "search-artist-modal" && typeof window.searchArtistForModal === "function") {
      window.searchArtistForModal(actBtn.dataset.queryId, actBtn.dataset.resultsId, actBtn.dataset.mbidId, actBtn.dataset.canonicalId || undefined);
    } else if (act === "play-row" && typeof window.playFromRowButton === "function") window.playFromRowButton(actBtn);
    else if (act === "merge-selected-artists" && typeof window.openSelectedArtistsMergeModal === "function") window.openSelectedArtistsMergeModal();
    else if (act === "copy-mbid" && typeof window.copyMBID === "function") window.copyMBID(actBtn.dataset.mbid || "", actBtn);
    else if (act === "dir-browser" && typeof window.openDirBrowser === "function") window.openDirBrowser(actBtn.dataset.inputId || "", actBtn.dataset.appendComma === "1");
    else if (act === "open-tier-editor" && typeof window.openTierEditorModal === "function") window.openTierEditorModal(actBtn);
    else if (act === "open-alias-editor" && typeof window.openAliasEditorModal === "function") window.openAliasEditorModal();
    else if (act === "fs-up" && typeof window.loadFSBrowse === "function") window.loadFSBrowse(actBtn.dataset.parent || "/");
    else if (act === "fs-select-current" && typeof window.selectFSBrowseCurrent === "function") window.selectFSBrowseCurrent();
    else if (act === "apply-tier-editor" && typeof window.applyTierEditorModal === "function") window.applyTierEditorModal();
    else if (act === "add-alias-row" && typeof window.addAliasRow === "function") window.addAliasRow("", "");
    else if (act === "apply-alias-editor" && typeof window.applyAliasEditorModal === "function") window.applyAliasEditorModal();
    else if (act === "move-tier-row" && typeof window.moveTierRow === "function") window.moveTierRow(actBtn, Number(actBtn.dataset.dir || "0"));
    else if (act === "start-wizard-import-all" && typeof window.startWizardImportAll === "function") window.startWizardImportAll();
    else if (act === "wiz-merge" && typeof window.mergeUploadAlbumCard === "function") window.mergeUploadAlbumCard(actBtn.closest(".wiz-album-card"));
    else if (act === "wiz-import" && typeof window.startSingleAlbumImport === "function") window.startSingleAlbumImport(actBtn.closest(".wiz-album-card"));
    else if (act === "wiz-dismiss" && typeof window.dismissUploadAlbumCard === "function") window.dismissUploadAlbumCard(actBtn.closest(".wiz-album-card"));
    else if (act === "wiz-search-mb" && typeof window.searchGroupMB === "function") window.searchGroupMB(actBtn.closest(".wiz-album-card"));
    else if (act === "wiz-clear-mbid") {
      const c = actBtn.closest(".wiz-album-card");
      if (c) {
        const i = c.querySelector(".wiz-mbid");
        if (i) i.value = "";
        c.dataset.mbidEdited = "1";
        const r = c.querySelector(".wiz-mb-results");
        if (r) r.innerHTML = "";
      }
    }
  }, true);

  document.addEventListener("submit", (ev) => {
    const harmonyForm = ev.target && ev.target.closest ? ev.target.closest("form.js-harmony-form") : null;
    if (!harmonyForm) return;
    ev.preventDefault();
    const inp = harmonyForm.querySelector("[name=harmony_url]");
    const u = inp ? inp.value.trim() : "";
    if (typeof window.isValidHarmonyURL === "function" && window.isValidHarmonyURL(u)) {
      window.open("https://harmony.pulsewidth.org.uk/release?url=" + encodeURIComponent(u) + "&category=preferred", "_blank", "noopener");
    }
  });

  syncLibraryPrefs();
  syncSlskdThrottleReminder();
  wirePriorityList("lyr-priority-list", ".lyr-prio-row", "lyrics-priority-input", ".lyr-move-up", ".lyr-move-down");
});

window.mdCanPoll = function(el) {
  if (document.visibilityState !== "visible") return false;
  if (document.querySelector(".modal-backdrop.open")) return false;
  if (!el) return true;
  if (el.querySelector("details[open]")) return false;
  const active = document.activeElement;
  if (active && el.contains(active) && /^(INPUT|TEXTAREA|SELECT)$/.test(active.tagName)) return false;
  if (el.querySelector("input[type='checkbox']:checked")) return false;
  return true;
};

document.addEventListener("htmx:beforeRequest", (ev) => {
  const elt = ev.detail && ev.detail.elt;
  if (!elt || typeof elt.getAttribute !== "function") return;
  const trig = elt.getAttribute("hx-trigger") || "";
  if (!trig.includes("every ")) return;
  const target = (ev.detail && ev.detail.target) || elt;
  if (target && (target.id === "queue-rows" || target.id === "mbz-rows" || target.id === "release-detail-sync-wrap")) {
    if (!window.mdCanPoll(target)) {
      ev.preventDefault();
    }
  }
});
