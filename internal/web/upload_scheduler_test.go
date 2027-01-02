package web

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadSchedulerHelpers(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `
const assert = require("assert");
const path = require("path");
// Provide minimal document stub so upload.js loads cleanly in Node.
global.document = {
  visibilityState: "visible",
  addEventListener() {},
  removeEventListener() {},
  getElementById() { return null; }
};
global.window = {
  location: { pathname: "/import" },
  screen: { width: 1440 },
  addEventListener() {},
  removeEventListener() {}
};
const sched = require(path.resolve("static/upload.js"));

// 1. Out-of-order manifest matching with relpath:size signature.
const sigA = sched.manifestSignature([
  { relpath: "Album/02.flac", file: { size: 200 } },
  { relpath: "Album/01.flac", file: { size: 100 } }
]);
const sigB = sched.manifestSignature([
  { relpath: "Album/01.flac", size: 100 },
  { relpath: "Album/02.flac", size: 200 }
]);
const sigDiffSize = sched.manifestSignature([
  { relpath: "Album/01.flac", size: 101 },
  { relpath: "Album/02.flac", size: 200 }
]);
assert.strictEqual(sigA, sigB, "manifestSignature must match regardless of array order");
assert.notStrictEqual(sigA, sigDiffSize, "manifestSignature must detect size changes");

// 2. Range-based resume with gaps and overlaps.
const gaps = sched.computeMissingRanges(1000, [
  { start: 200, end: 400 },
  { start: 350, end: 500 },
  { start: 700, end: 900 }
], false);
assert.deepStrictEqual(gaps, [
  { start: 0, end: 200 },
  { start: 500, end: 700 },
  { start: 900, end: 1000 }
]);
assert.strictEqual(sched.coveredBytes([{ start: 200, end: 400 }, { start: 350, end: 500 }]), 300);
assert.deepStrictEqual(sched.computeMissingRanges(1000, [{ start: 0, end: 1000 }], true), []);
assert.deepStrictEqual(sched.computeMissingRanges(0, [], false), [{ start: 0, end: 0 }]);
assert.deepStrictEqual(sched.computeMissingRanges(0, [], true), []);

// 3. Profiles and adaptive chunk sizing.
const MiB = 1024 * 1024;
const desktop = sched.detectUploadProfile({ userAgent: "Mozilla/5.0 X11 Linux", maxTouchPoints: 0 });
assert.strictEqual(desktop.initialBytes, 8 * MiB);
assert.strictEqual(desktop.maxBytes, 16 * MiB);
assert.strictEqual(desktop.workers, 3);
assert.strictEqual(desktop.stallMs, 45000);

const mobileWifi = sched.detectUploadProfile({ userAgent: "Mozilla/5.0 iPhone Mobile", connection: { effectiveType: "4g", type: "wifi" } });
assert.strictEqual(mobileWifi.initialBytes, 4 * MiB);
assert.strictEqual(mobileWifi.maxBytes, 8 * MiB);
assert.strictEqual(mobileWifi.workers, 2);
assert.strictEqual(mobileWifi.stallMs, 45000);

const slowCell = sched.detectUploadProfile({ userAgent: "Mozilla/5.0 Android Mobile", connection: { effectiveType: "3g", type: "cellular" } });
assert.strictEqual(slowCell.initialBytes, 2 * MiB);
assert.strictEqual(slowCell.minBytes, 1 * MiB);
assert.strictEqual(slowCell.workers, 1);
assert.strictEqual(slowCell.stallMs, 90000);

const ctrl = sched.createAdaptiveChunkController(desktop);
ctrl.recordSuccess(8 * MiB, 800);
assert.strictEqual(ctrl.chunkBytes, 16 * MiB);
ctrl.recordSuccess(16 * MiB, 9000);
assert.strictEqual(ctrl.chunkBytes, 8 * MiB);
ctrl.recordError();
assert.strictEqual(ctrl.chunkBytes, 2 * MiB);
assert.strictEqual(ctrl.workers, 1);
assert.strictEqual(ctrl.stallMs, 90000);
ctrl.recordError();
assert.strictEqual(ctrl.chunkBytes, 1 * MiB);

// 4. Retry classification & capped jittered backoff.
for (const s of [408, 429, 502, 503, 504]) {
  assert.strictEqual(sched.isRetryableUploadError(s, null), true, "expected retryable " + s);
}
for (const s of [400, 404, 413, 507]) {
  assert.strictEqual(sched.isRetryableUploadError(s, null), false, "expected non-retryable " + s);
}
assert.strictEqual(sched.isRetryableUploadError(0, new TypeError("Failed to fetch")), true);
const b0 = sched.computeBackoffMs(0, () => 0.5);
const b10 = sched.computeBackoffMs(10, () => 1.0);
assert.ok(b0 >= 1000 && b0 <= 30000, "backoff out of range: " + b0);
assert.strictEqual(b10, 30000, "backoff must cap at 30s");
console.log("ok");
`
	cmd := exec.CommandContext(context.Background(), nodeBin, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node scheduler test failed: %v\n%s", err, string(out))
	}

	// Verify import.html uses direct file.slice(), range resume, manifestSignature, AbortController, and Wake Lock.
	tplBytes, err := os.ReadFile(filepath.Join("templates", "import.html"))
	if err != nil {
		t.Fatalf("read import.html: %v", err)
	}
	tpl := string(tplBytes)
	if strings.Contains(tpl, "arrayBuffer(") {
		t.Fatal("import.html must pass file.slice() directly to fetch, never blob.arrayBuffer()")
	}
	for _, want := range []string{
		"manifestSignature",
		"computeMissingRanges",
		"createAdaptiveChunkController",
		"createWakeLockManager",
		"AbortController",
		"isNetworkOrHiddenPause",
		"item.file.slice(start, end)",
	} {
		if !strings.Contains(tpl, want) {
			t.Fatalf("import.html missing expected scheduler integration: %q", want)
		}
	}
}
