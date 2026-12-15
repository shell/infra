package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bot.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, p
}

func sampleThread(group string) *Thread {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	return &Thread{
		GroupKey: group, RootMsgID: 42, Status: "open",
		StartedAt: now, LastPayloadHash: "abc", LastNotifiedAt: now.Add(time.Minute),
		CommonLabels: map[string]string{"alertname": "HighCPU"},
		GrafanaURL:   "https://grafana.example/d/x?a=1&b=2",
		Alerts: map[string]AlertState{
			"fp1": {Fingerprint: "fp1", Labels: map[string]string{"a": "b"}, Annotations: map[string]string{"s": "тест <&>"}, StartsAt: now, EndsAt: now.Add(time.Hour)},
			"fp2": {Fingerprint: "fp2", Labels: map[string]string{"c": "d"}, StartsAt: now, Resolved: true},
		},
	}
}

func TestThreadRoundTrip(t *testing.T) {
	s, _ := openTemp(t)
	in := sampleThread("g1")
	if err := s.SaveThread(in); err != nil {
		t.Fatal(err)
	}
	if in.ID == 0 {
		t.Fatal("ID not set")
	}
	got, err := s.OpenThread("g1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("mismatch:\n got %+v\nwant %+v", got, in)
	}
	byRoot, err := s.ThreadByRoot(42)
	if err != nil || byRoot == nil || byRoot.ID != in.ID {
		t.Fatalf("ThreadByRoot: %v %v", byRoot, err)
	}
	// update with ack
	ack := in.StartedAt.Add(5 * time.Minute)
	in.AckedAt = &ack
	if err := s.SaveThread(in); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ThreadByID(in.ID)
	if got.AckedAt == nil || !got.AckedAt.Equal(ack) {
		t.Fatalf("ack not persisted: %v", got.AckedAt)
	}
	if none, err := s.OpenThread("nope"); err != nil || none != nil {
		t.Fatalf("want nil,nil got %v %v", none, err)
	}
}

func TestOnlyOneOpenThreadPerGroup(t *testing.T) {
	s, _ := openTemp(t)
	first := sampleThread("g")
	if err := s.SaveThread(first); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveThread(sampleThread("g")); err == nil {
		t.Fatal("expected error for second open thread")
	}
	first.Status = "closed"
	if err := s.SaveThread(first); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveThread(sampleThread("g")); err != nil {
		t.Fatalf("new open after close: %v", err)
	}
}

func TestSilences(t *testing.T) {
	s, _ := openTemp(t)
	th := sampleThread("g")
	if err := s.SaveThread(th); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSilence(th.ID, "sil1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasSilence("sil1"); err != nil || !ok {
		t.Fatalf("HasSilence after add = %v, %v", ok, err)
	}
	if err := s.RemoveSilence("sil1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasSilence("sil1"); err != nil || ok {
		t.Fatalf("HasSilence after remove = %v, %v", ok, err)
	}
}

func TestDigestEventsPersistAcrossReopen(t *testing.T) {
	s, p := openTemp(t)
	base := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	evs := []DigestEvent{
		{Key: "a", App: "sonarr", Kind: "grab", Body: []byte(`{"x":1}`), ReceivedAt: base},
		{Key: "b", App: "radarr", Kind: "import", Body: []byte(`{"y":2}`), ReceivedAt: base.Add(time.Second)},
		{Key: "a", App: "sonarr", Kind: "import", Body: []byte(`{"x":3}`), ReceivedAt: base.Add(2 * time.Second)},
	}
	for _, e := range evs {
		if err := s.AddDigestEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	s2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err := s2.PendingDigests()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(got["a"]) != 2 || len(got["b"]) != 1 {
		t.Fatalf("unexpected: %+v", got)
	}
	if string(got["a"][0].Body) != `{"x":1}` || string(got["a"][1].Body) != `{"x":3}` || got["a"][1].Kind != "import" {
		t.Fatalf("order/content wrong: %+v", got["a"])
	}
	if !got["a"][0].ReceivedAt.Equal(base) {
		t.Fatalf("time: %v", got["a"][0].ReceivedAt)
	}
	if err := s2.DeleteDigest("a"); err != nil {
		t.Fatal(err)
	}
	got, _ = s2.PendingDigests()
	if len(got) != 1 || len(got["b"]) != 1 {
		t.Fatalf("after delete: %+v", got)
	}
}

func TestDigestMessagesLifecycle(t *testing.T) {
	s, p := openTemp(t)
	base := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	m := DigestMessage{Key: "a", MsgID: 7, FirstAt: base, LastAt: base, Dirty: false}
	if err := s.SaveDigestMessage(m); err != nil {
		t.Fatal(err)
	}
	m.LastAt, m.Dirty = base.Add(time.Minute), true
	if err := s.SaveDigestMessage(m); err != nil { // upsert
		t.Fatal(err)
	}
	s.AddDigestEvent(DigestEvent{Key: "a", App: "x", Kind: "k", Body: []byte(`{}`), ReceivedAt: base})
	s.AddDigestEvent(DigestEvent{Key: "b", App: "x", Kind: "k", Body: []byte(`{}`), ReceivedAt: base})
	s.Close()

	s2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err := s2.DigestMessages()
	if err != nil || len(got) != 1 {
		t.Fatalf("messages: %+v %v", got, err)
	}
	g := got["a"]
	if g.MsgID != 7 || !g.FirstAt.Equal(base) || !g.LastAt.Equal(base.Add(time.Minute)) || !g.Dirty {
		t.Fatalf("message: %+v", g)
	}
	if ev, err := s2.DigestEvents("a"); err != nil || len(ev) != 1 || ev[0].Key != "a" {
		t.Fatalf("events a: %+v %v", ev, err)
	}
	if err := s2.DeleteDigest("a"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s2.DigestMessages(); len(got) != 0 {
		t.Fatalf("message survived delete: %+v", got)
	}
	if ev, _ := s2.DigestEvents("b"); len(ev) != 1 {
		t.Fatalf("other key touched: %+v", ev)
	}
}

func TestAllDigestEventsAndClear(t *testing.T) {
	s, _ := openTemp(t)
	base := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	s.AddDigestEvent(DigestEvent{Key: "b", App: "x", Kind: "k", Body: []byte(`{}`), ReceivedAt: base.Add(time.Second)})
	s.AddDigestEvent(DigestEvent{Key: "a", App: "x", Kind: "k", Body: []byte(`{}`), ReceivedAt: base})
	s.SaveDigestMessage(DigestMessage{Key: "media", MsgID: 3, FirstAt: base, LastAt: base})
	s.SaveDigestMessage(DigestMessage{Key: "old", MsgID: 4, FirstAt: base, LastAt: base})
	all, err := s.AllDigestEvents()
	if err != nil || len(all) != 2 || all[0].Key != "a" || all[1].Key != "b" {
		t.Fatalf("all = %+v %v", all, err)
	}
	if err := s.DeleteDigestMessage("old"); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.DigestMessages(); len(m) != 1 || m["media"].MsgID != 3 {
		t.Fatalf("messages = %+v", m)
	}
	if all, _ := s.AllDigestEvents(); len(all) != 2 {
		t.Fatalf("DeleteDigestMessage touched events: %+v", all)
	}
	if err := s.ClearDigests(); err != nil {
		t.Fatal(err)
	}
	all, _ = s.AllDigestEvents()
	m, _ := s.DigestMessages()
	if len(all) != 0 || len(m) != 0 {
		t.Fatalf("after clear: events=%d messages=%d", len(all), len(m))
	}
}

func TestLatestThreadAnyStatus(t *testing.T) {
	s, _ := openTemp(t)
	if got, err := s.LatestThread("g1"); got != nil || err != nil {
		t.Fatalf("empty: %+v %v", got, err)
	}
	old := sampleThread("g1")
	old.Status = "closed"
	if err := s.SaveThread(old); err != nil {
		t.Fatal(err)
	}
	other := sampleThread("g2")
	if err := s.SaveThread(other); err != nil {
		t.Fatal(err)
	}
	got, err := s.LatestThread("g1")
	if err != nil || got == nil || got.ID != old.ID || got.Status != "closed" {
		t.Fatalf("closed latest: %+v %v", got, err)
	}
	newer := sampleThread("g1")
	newer.LastPayloadHash = "def"
	if err := s.SaveThread(newer); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LatestThread("g1"); got == nil || got.ID != newer.ID || got.LastPayloadHash != "def" {
		t.Fatalf("newest: %+v", got)
	}
}

func TestOpenThreadsListsOnlyOpen(t *testing.T) {
	s, _ := openTemp(t)
	a, b, c := sampleThread("a"), sampleThread("b"), sampleThread("c")
	b.Status = "closed"
	for _, th := range []*Thread{a, b, c} {
		if err := s.SaveThread(th); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.OpenThreads()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].GroupKey != "a" || got[1].GroupKey != "c" || len(got[0].Alerts) != 2 {
		t.Fatalf("open threads: %+v", got)
	}
}
