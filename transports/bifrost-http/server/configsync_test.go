package server

import (
	"context"
	"errors"
	"testing"
)

type recordedCallbacks struct {
	ServerCallbacks
	err error
}

func (r recordedCallbacks) RemoveTeam(context.Context, string) error { return r.err }

func newTestSync(sent *[]configChange) *configSync {
	cs := &configSync{origin: "me"}
	cs.send = func(_ context.Context, c configChange) (int64, error) {
		*sent = append(*sent, c)
		return int64(len(*sent)), nil
	}
	return cs
}

func TestWrapperPublishesOnlyAfterSuccessfulWrite(t *testing.T) {
	logger = noopTestLogger{}
	var sent []configChange
	cs := newTestSync(&sent)

	failing := syncedCallbacks{ServerCallbacks: recordedCallbacks{err: errors.New("db down")}, cs: cs}
	if err := failing.RemoveTeam(context.Background(), "t1"); err == nil || len(sent) != 0 {
		t.Fatalf("failed write must not publish: err=%v sent=%v", err, sent)
	}

	ok := syncedCallbacks{ServerCallbacks: recordedCallbacks{}, cs: cs}
	if err := ok.RemoveTeam(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	want := configChange{Kind: kindTeam, ID: "t1", Deleted: true, Origin: "me"}
	if len(sent) != 1 || sent[0] != want {
		t.Fatalf("sent = %+v, want [%+v]", sent, want)
	}
}

func TestAdvanceLeavesGapsVisible(t *testing.T) {
	cs := &configSync{}
	cs.applied.Store(5)
	cs.advance(6)
	if got := cs.applied.Load(); got != 6 {
		t.Fatalf("contiguous version not applied: %d", got)
	}
	cs.advance(8) // v7 was missed
	if got := cs.applied.Load(); got != 6 {
		t.Fatalf("gap hidden: applied=%d", got)
	}
}

func TestHandleIgnoresStaleAndOwnChanges(t *testing.T) {
	cs := &configSync{origin: "me"}
	cs.applied.Store(5)
	cs.handle(context.Background(), configChange{Kind: kindTeam, ID: "x", Version: 5, Origin: "peer"}) // stale
	cs.handle(context.Background(), configChange{Kind: kindTeam, ID: "x", Version: 6, Origin: "me"})   // own
	if got := cs.applied.Load(); got != 6 {
		t.Fatalf("own change should advance applied, got %d", got)
	}
}
