package domain

import "testing"

func TestItemMoves(t *testing.T) {
	allowed := map[[2]ItemState]bool{
		{ItemQueued, ItemRunning}: true, {ItemQueued, ItemCancelled}: true,
		{ItemRunning, ItemNeedsInput}: true, {ItemRunning, ItemDone}: true, {ItemRunning, ItemFailed}: true, {ItemRunning, ItemCancelled}: true,
		{ItemNeedsInput, ItemRunning}: true, {ItemNeedsInput, ItemDone}: true, {ItemNeedsInput, ItemFailed}: true, {ItemNeedsInput, ItemCancelled}: true,
		{ItemFailed, ItemQueued}: true, {ItemCancelled, ItemQueued}: true,
		{ItemFailed, ItemBlocked}: true, {ItemCancelled, ItemBlocked}: true,
		{ItemBlocked, ItemQueued}: true, {ItemBlocked, ItemCancelled}: true,
		{ItemRunning, ItemAwaitingApproval}: true, {ItemRunning, ItemInReview}: true,
		{ItemNeedsInput, ItemAwaitingApproval}: true, {ItemNeedsInput, ItemInReview}: true,
		{ItemAwaitingApproval, ItemRunning}: true, {ItemAwaitingApproval, ItemDone}: true, {ItemAwaitingApproval, ItemCancelled}: true,
		{ItemInReview, ItemRunning}: true, {ItemInReview, ItemAwaitingApproval}: true, {ItemInReview, ItemDone}: true, {ItemInReview, ItemCancelled}: true,
	}
	for _, from := range ItemStates {
		for _, to := range ItemStates {
			err := CheckItemMove(from, to)
			if (err == nil) != allowed[[2]ItemState{from, to}] {
				t.Errorf("%s -> %s: %v", from, to, err)
			}
			if err != nil && CodeOf(err) != Conflict {
				t.Errorf("%s -> %s: code %q", from, to, CodeOf(err))
			}
		}
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Fix issue #42!": "fix-issue-42", "  ": "task", "日本": "task", "../../etc": "etc",
		"a very long title that continues for much longer than the limit": "a-very-long-title-that-continues-for-muc",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReplyValidate(t *testing.T) {
	good := []Reply{{Text: "yes"}, {Keys: []string{"1"}}, {Keys: []string{"down", "enter"}}}
	bad := []Reply{{}, {Text: " "}, {Text: "a", Keys: []string{"1"}}, {Keys: []string{"ctrl+c"}}, {Keys: []string{""}}}
	for _, r := range good {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	for _, r := range bad {
		if r.Validate() == nil {
			t.Errorf("%+v: expected an error", r)
		}
	}
}
