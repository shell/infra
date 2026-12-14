package tg

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-telegram/bot"
)

const testChat int64 = -1001

type recorded struct {
	method string
	body   map[string]any
}

type tgServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []recorded
	// handler returns the raw JSON reply for a method; nil => default ok.
	handler func(method string, n int, body map[string]any) (int, string)
}

func newTGServer(t *testing.T, h func(method string, n int, body map[string]any) (int, string)) *tgServer {
	t.Helper()
	s := &tgServer{handler: h}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// go-telegram/bot sends multipart/form-data; scalar and nested values
		// arrive as strings, nested ones JSON-encoded.
		_ = r.ParseMultipartForm(1 << 20)
		body := map[string]any{}
		if r.MultipartForm != nil {
			for k, v := range r.MultipartForm.Value {
				var x any
				if json.Unmarshal([]byte(v[0]), &x) == nil {
					body[k] = x
				} else {
					body[k] = v[0]
				}
			}
		}
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		s.mu.Lock()
		s.reqs = append(s.reqs, recorded{method, body})
		n := 0
		for _, q := range s.reqs {
			if q.method == method {
				n++
			}
		}
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		code, reply := 200, `{"ok":true,"result":true}`
		switch method {
		case "getMe":
			reply = `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"b","username":"b"}}`
		default:
			if s.handler != nil {
				code, reply = s.handler(method, n, body)
			}
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *tgServer) calls(method string) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, r := range s.reqs {
		if r.method == method {
			out = append(out, r.body)
		}
	}
	return out
}

func newTestClient(t *testing.T, s *tgServer) *client {
	t.Helper()
	c, err := newClient("TOKEN", testChat, bot.WithServerURL(s.URL))
	if err != nil {
		t.Fatal(err)
	}
	c.sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

const okMsg = `{"ok":true,"result":{"message_id":42,"date":1,"chat":{"id":-1001,"type":"supergroup"}}}`

func TestSendSetsTopicReplyAndHTML(t *testing.T) {
	s := newTGServer(t, func(string, int, map[string]any) (int, string) { return 200, okMsg })
	c := newTestClient(t, s)
	id, err := c.Send(context.Background(), Msg{
		Topic: 7, ReplyTo: 9, HTML: "<b>hi</b>",
		Keyboard: Keyboard{{{Text: "Silence", Data: "s:1h"}, {Text: "Open", URL: "https://x.example"}}},
	})
	if err != nil || id != 42 {
		t.Fatalf("id=%d err=%v", id, err)
	}
	b := s.calls("sendMessage")[0]
	if b["message_thread_id"] != float64(7) || b["parse_mode"] != "HTML" || b["text"] != "<b>hi</b>" {
		t.Fatalf("body %v", b)
	}
	if b["chat_id"] != float64(testChat) {
		t.Fatalf("chat_id %v", b["chat_id"])
	}
	rp := b["reply_parameters"].(map[string]any)
	if rp["message_id"] != float64(9) || rp["allow_sending_without_reply"] != true {
		t.Fatalf("reply_parameters %v", rp)
	}
	if lp := b["link_preview_options"].(map[string]any); lp["is_disabled"] != true {
		t.Fatalf("link_preview_options %v", lp)
	}
	row := b["reply_markup"].(map[string]any)["inline_keyboard"].([]any)[0].([]any)
	if row[0].(map[string]any)["callback_data"] != "s:1h" || row[1].(map[string]any)["url"] != "https://x.example" {
		t.Fatalf("keyboard %v", row)
	}
}

func TestSendOmitsOptionalFields(t *testing.T) {
	s := newTGServer(t, func(string, int, map[string]any) (int, string) { return 200, okMsg })
	c := newTestClient(t, s)
	if _, err := c.Send(context.Background(), Msg{HTML: "x"}); err != nil {
		t.Fatal(err)
	}
	b := s.calls("sendMessage")[0]
	for _, k := range []string{"message_thread_id", "reply_parameters", "reply_markup"} {
		if _, ok := b[k]; ok {
			t.Errorf("%s should be omitted: %v", k, b)
		}
	}
}

func TestSendRetriesOn429(t *testing.T) {
	s := newTGServer(t, func(_ string, n int, _ map[string]any) (int, string) {
		if n == 1 {
			return 429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 1","parameters":{"retry_after":1}}`
		}
		return 200, okMsg
	})
	c := newTestClient(t, s)
	var slept []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	id, err := c.Send(context.Background(), Msg{HTML: "x"})
	if err != nil || id != 42 {
		t.Fatalf("id=%d err=%v", id, err)
	}
	if n := len(s.calls("sendMessage")); n != 2 {
		t.Fatalf("requests = %d, want 2", n)
	}
	if len(slept) != 1 || slept[0] != time.Second {
		t.Fatalf("slept %v", slept)
	}
}

func TestSendGivesUpAfterThreeRetries(t *testing.T) {
	s := newTGServer(t, func(string, int, map[string]any) (int, string) {
		return 429, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":1}}`
	})
	c := newTestClient(t, s)
	_, err := c.Send(context.Background(), Msg{HTML: "x"})
	if !errors.Is(err, bot.ErrorTooManyRequests) && !bot.IsTooManyRequestsError(err) {
		t.Fatalf("err = %v", err)
	}
	if n := len(s.calls("sendMessage")); n != 4 {
		t.Fatalf("requests = %d, want 4 (1 + 3 retries)", n)
	}
}

func TestSendReturnsOtherErrorsWithoutRetry(t *testing.T) {
	s := newTGServer(t, func(string, int, map[string]any) (int, string) {
		return 400, `{"ok":false,"error_code":400,"description":"Bad Request: nope"}`
	})
	c := newTestClient(t, s)
	if _, err := c.Send(context.Background(), Msg{HTML: "x"}); err == nil {
		t.Fatal("want error")
	}
	if n := len(s.calls("sendMessage")); n != 1 {
		t.Fatalf("requests = %d", n)
	}
}

func TestEditKeyboardSemantics(t *testing.T) {
	s := newTGServer(t, nil)
	c := newTestClient(t, s)
	ctx := context.Background()
	if err := c.Edit(ctx, 5, "<i>a</i>", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Edit(ctx, 5, "b", Keyboard{}); err != nil {
		t.Fatal(err)
	}
	if err := c.Edit(ctx, 5, "c", Keyboard{{{Text: "x", Data: "d"}}}); err != nil {
		t.Fatal(err)
	}
	e := s.calls("editMessageText")
	if e[0]["message_id"] != float64(5) || e[0]["parse_mode"] != "HTML" || e[0]["chat_id"] != float64(testChat) {
		t.Fatalf("edit body %v", e[0])
	}
	if _, ok := e[0]["reply_markup"]; ok {
		t.Errorf("nil keyboard must omit reply_markup: %v", e[0])
	}
	kb, ok := e[1]["reply_markup"].(map[string]any)
	if !ok {
		t.Fatalf("empty keyboard must send reply_markup: %v", e[1])
	}
	if rows, ok := kb["inline_keyboard"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("inline_keyboard = %v", kb["inline_keyboard"])
	}
	if e[2]["reply_markup"] == nil {
		t.Fatalf("keyboard missing: %v", e[2])
	}
}

func TestEditNotModifiedIsSuccess(t *testing.T) {
	s := newTGServer(t, func(string, int, map[string]any) (int, string) {
		return 400, `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified: specified new message content and reply markup are exactly the same"}`
	})
	c := newTestClient(t, s)
	if err := c.Edit(context.Background(), 1, "x", nil); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestEditOtherErrorReturned(t *testing.T) {
	s := newTGServer(t, func(string, int, map[string]any) (int, string) {
		return 400, `{"ok":false,"error_code":400,"description":"Bad Request: message to edit not found"}`
	})
	c := newTestClient(t, s)
	if err := c.Edit(context.Background(), 1, "x", nil); err == nil {
		t.Fatal("want error")
	}
}

func TestAnswerCallback(t *testing.T) {
	s := newTGServer(t, nil)
	c := newTestClient(t, s)
	if err := c.AnswerCallback(context.Background(), "cb1", "done"); err != nil {
		t.Fatal(err)
	}
	b := s.calls("answerCallbackQuery")[0]
	if b["callback_query_id"] != "cb1" || b["text"] != "done" {
		t.Fatalf("body %v", b)
	}
}

func upd(id int, inner string) string {
	return `{"update_id":` + string(rune('0'+id)) + `,` + inner + `}`
}

func TestUpdatesDropsOtherChats(t *testing.T) {
	batch := "[" + strings.Join([]string{
		upd(1, `"callback_query":{"id":"other","from":{"id":1,"first_name":"X"},"message":{"message_id":3,"date":1,"chat":{"id":-999,"type":"supergroup"}},"data":"nope"}`),
		upd(2, `"message_reaction":{"chat":{"id":-999,"type":"supergroup"},"message_id":4,"date":1,"old_reaction":[],"new_reaction":[{"type":"emoji","emoji":"👍"}]}`),
		upd(3, `"callback_query":{"id":"mine","from":{"id":1,"first_name":"Vlad","username":"v"},"message":{"message_id":11,"date":1,"chat":{"id":-1001,"type":"supergroup"}},"data":"s:1h"}`),
		upd(4, `"message_reaction":{"chat":{"id":-1001,"type":"supergroup"},"message_id":12,"user":{"id":2,"first_name":"","username":"vv"},"date":1,"old_reaction":[{"type":"emoji","emoji":"👀"}],"new_reaction":[{"type":"emoji","emoji":"👀"},{"type":"emoji","emoji":"👍"},{"type":"custom_emoji","custom_emoji_id":"123"}]}`),
	}, ",") + "]"
	s := newTGServer(t, func(method string, n int, _ map[string]any) (int, string) {
		if method == "getUpdates" && n == 1 {
			return 200, `{"ok":true,"result":` + batch + `}`
		}
		if method == "getUpdates" {
			time.Sleep(50 * time.Millisecond)
			return 200, `{"ok":true,"result":[]}`
		}
		return 200, `{"ok":true,"result":true}`
	})
	c := newTestClient(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := c.Updates(ctx)

	recv := func() Update {
		select {
		case u := <-ch:
			return u
		case <-time.After(5 * time.Second):
			t.Fatal("timeout waiting for update")
			return Update{}
		}
	}
	// The two own-chat updates come from separate handler goroutines, so
	// their order is not fixed. Classify each one by its populated field.
	var cb, rx *Update
	for i := 0; i < 2; i++ {
		u := recv()
		switch {
		case u.Callback != nil && u.Reaction == nil:
			if cb != nil {
				t.Fatalf("second callback update %+v", u)
			}
			cb = &u
		case u.Reaction != nil && u.Callback == nil:
			if rx != nil {
				t.Fatalf("second reaction update %+v", u)
			}
			rx = &u
		default:
			t.Fatalf("update must be exactly one of callback or reaction: %+v", u)
		}
	}
	if cb == nil || rx == nil {
		t.Fatal("want one callback update and one reaction update")
	}
	if cb.Callback.ID != "mine" || cb.Callback.MessageID != 11 || cb.Callback.Data != "s:1h" || cb.Callback.From != "Vlad" || cb.ChatID != testChat {
		t.Fatalf("callback update %+v %+v", cb, cb.Callback)
	}
	if rx.Reaction.MessageID != 12 || rx.Reaction.From != "vv" || len(rx.Reaction.Added) != 1 || rx.Reaction.Added[0] != "👍" || rx.ChatID != testChat {
		t.Fatalf("reaction update %+v %+v", rx, rx.Reaction)
	}
	cancel()
	select {
	case u, ok := <-ch:
		if ok {
			t.Fatalf("unexpected update %+v (other chat leaked?)", u)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("channel not closed after ctx cancel")
	}
	// Updates is idempotent: same channel.
	if c.Updates(context.Background()) != ch {
		t.Fatal("Updates must return the same channel")
	}
}

func TestFake(t *testing.T) {
	f := NewFake()
	var _ Client = f
	ctx := context.Background()
	a, _ := f.Send(ctx, Msg{HTML: "a"})
	b, _ := f.Send(ctx, Msg{HTML: "b"})
	if a != 1 || b != 2 || len(f.Sent) != 2 {
		t.Fatalf("ids %d %d sent %d", a, b, len(f.Sent))
	}
	f.FailNext = errors.New("boom")
	if _, err := f.Send(ctx, Msg{}); err == nil {
		t.Fatal("want boom")
	}
	if err := f.Edit(ctx, 1, "x", nil); err != nil {
		t.Fatalf("FailNext must clear: %v", err)
	}
	if len(f.Edits) != 1 || f.Edits[0].MsgID != 1 || f.Edits[0].HTML != "x" {
		t.Fatalf("edits %+v", f.Edits)
	}
	_ = f.AnswerCallback(ctx, "c", "t")
	if len(f.Answers) != 1 || f.Answers[0] != "t" {
		t.Fatalf("answers %v", f.Answers)
	}
	f.UpdatesCh <- Update{ChatID: 1}
	if u := <-f.Updates(ctx); u.ChatID != 1 {
		t.Fatal("updates channel not wired")
	}
}
