package server

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/maximhq/bifrost/framework/configstore/tables"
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

func TestFailedPublishIsFollowedByAFullReload(t *testing.T) {
	logger = noopTestLogger{}
	var sent []configChange
	down := true
	cs := &configSync{origin: "me"}
	cs.send = func(_ context.Context, c configChange) (int64, error) {
		if down {
			return 0, errors.New("db down")
		}
		sent = append(sent, c)
		return int64(len(sent)), nil
	}

	cs.publish(context.Background(), kindTeam, "t1", false)
	cs.retryUnpublished(context.Background()) // still down: nothing sent, still owed
	down = false
	cs.publish(context.Background(), kindVirtualKey, "vk1", false)
	cs.publish(context.Background(), kindVirtualKey, "vk2", false)
	cs.retryUnpublished(context.Background()) // nothing owed any more

	want := []configChange{
		{Kind: kindFullReload, Origin: "me"},
		{Kind: kindVirtualKey, ID: "vk2", Origin: "me"},
	}
	if len(sent) != len(want) || sent[0] != want[0] || sent[1] != want[1] {
		t.Fatalf("sent = %+v, want %+v", sent, want)
	}
}

func TestReconcileTickRetriesAnUnpublishedChange(t *testing.T) {
	logger = noopTestLogger{}
	var sent []configChange
	down := true
	cs := &configSync{origin: "me"}
	cs.send = func(_ context.Context, c configChange) (int64, error) {
		if down {
			return 0, errors.New("db down")
		}
		sent = append(sent, c)
		return int64(len(sent)), nil
	}
	cs.publish(context.Background(), kindTeam, "t1", true)
	down = false
	cs.retryUnpublished(context.Background())
	if len(sent) != 1 || sent[0].Kind != kindFullReload {
		t.Fatalf("sent = %+v, want one full reload", sent)
	}
}

func TestSyncKindRemovesWhatTheStoreNoLongerHas(t *testing.T) {
	type applied struct {
		id      string
		deleted bool
	}
	run := func(listErr error) ([]applied, []error) {
		var got []applied
		var errs []error
		stored := []string{"a", "b"}
		syncKind(kindVirtualKey, stored, listErr, func(id string) string { return id }, []string{"a", "b", "gone"},
			func(_ string, id string, deleted bool) { got = append(got, applied{id, deleted}) }, &errs)
		return got, errs
	}

	got, errs := run(nil)
	want := []applied{{"a", false}, {"b", false}, {"gone", true}}
	if len(errs) != 0 || len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("applied = %+v errs = %v, want %+v", got, errs, want)
	}

	got, errs = run(errors.New("list failed"))
	if len(got) != 0 || len(errs) != 1 {
		t.Fatalf("a failed list must change nothing: applied = %+v errs = %v", got, errs)
	}
}

func TestCachedVirtualKeyIDsUseRowIDsNotSecretValues(t *testing.T) {
	rotating := &tables.TableVirtualKey{ID: "vk-row-1"}
	got := cachedVirtualKeyIDs(map[string]*tables.TableVirtualKey{
		"sk-new": rotating,
		"sk-old": rotating, // the previous value stays registered while the key rotates
		"sk-two": {ID: "vk-row-2"},
	})
	slices.Sort(got)
	if want := []string{"vk-row-1", "vk-row-2"}; !slices.Equal(got, want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
}
