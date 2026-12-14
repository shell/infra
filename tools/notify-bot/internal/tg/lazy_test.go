package tg

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLazyNotReadyBeforeSet(t *testing.T) {
	l := NewLazy()
	ctx := context.Background()
	if l.Ready() {
		t.Fatal("ready before Set")
	}
	if _, err := l.Send(ctx, Msg{HTML: "x"}); !errors.Is(err, ErrNotReady) {
		t.Fatalf("Send: %v", err)
	}
	if err := l.Edit(ctx, 1, "x", nil); !errors.Is(err, ErrNotReady) {
		t.Fatalf("Edit: %v", err)
	}
	if err := l.AnswerCallback(ctx, "id", "x"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("AnswerCallback: %v", err)
	}
}

func TestLazySendAfterSet(t *testing.T) {
	l := NewLazy()
	f := NewFake()
	l.Set(f)
	if !l.Ready() {
		t.Fatal("not ready after Set")
	}
	id, err := l.Send(context.Background(), Msg{Topic: 2, HTML: "hi"})
	if err != nil || id != 1 {
		t.Fatalf("Send: id=%d err=%v", id, err)
	}
	if len(f.Sent) != 1 || f.Sent[0].HTML != "hi" {
		t.Fatalf("sent: %+v", f.Sent)
	}
}

func TestLazyForwardsUpdatesAfterSet(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	l := NewLazy()
	ch := l.Updates(ctx) // before Set
	f := NewFake()
	f.UpdatesCh <- Update{ChatID: 7}
	l.Set(f)
	select {
	case u := <-ch:
		if u.ChatID != 7 {
			t.Fatalf("got %+v", u)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("update not forwarded")
	}
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("unexpected update after cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("channel not closed after cancel")
	}
}

func TestLazyUpdatesClosesWhenCancelledBeforeSet(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := NewLazy().Updates(ctx)
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("unexpected update")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("channel not closed")
	}
}
