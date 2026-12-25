package app

import (
	"testing"
	"time"
)

func TestTTLEntryLifecycle(t *testing.T) {
	var e ttlEntry[string]
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	if _, ok := e.get(time.Minute, t0); ok {
		t.Fatal("expected empty ttlEntry to miss")
	}

	e.set("hello", t0)
	if v, ok := e.get(time.Minute, t0.Add(30*time.Second)); !ok || v != "hello" {
		t.Fatalf("expected hit within TTL, got (%q, %v)", v, ok)
	}
	if _, ok := e.get(time.Minute, t0.Add(time.Minute)); ok {
		t.Fatal("expected miss at exact TTL boundary")
	}

	e.invalidate()
	if _, ok := e.get(time.Minute, t0); ok {
		t.Fatal("expected miss after invalidate")
	}

	e.setWithSeq("seqval", 42, t0)
	if v, ok := e.getWithSeq(time.Minute, 42, t0.Add(10*time.Second)); !ok || v != "seqval" {
		t.Fatalf("expected seq hit, got (%q, %v)", v, ok)
	}
	if _, ok := e.getWithSeq(time.Minute, 43, t0.Add(10*time.Second)); ok {
		t.Fatal("expected miss on sequence mismatch")
	}
}
