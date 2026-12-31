package worker

import (
	"context"
	"testing"
)

type spyCleanupCtxSlskd struct {
	SlskdClient
	sawLiveCtx bool
	sawID      string
}

func (s *spyCleanupCtxSlskd) DeleteTransfer(ctx context.Context, _ string, id string, _ bool) error {
	s.sawLiveCtx = ctx.Err() == nil
	s.sawID = id
	return nil
}

func TestCleanupSlskdTransfersUsesDetachedContext(t *testing.T) {
	expired, cancel := context.WithCancel(context.Background())
	cancel()

	spy := &spyCleanupCtxSlskd{}
	cleanupSlskdTransfers(expired, spy, "peer1", []string{"tx-123"})
	if !spy.sawLiveCtx || spy.sawID != "tx-123" {
		t.Fatalf("expected detached live ctx for cleanup, got live=%v id=%q", spy.sawLiveCtx, spy.sawID)
	}
}
