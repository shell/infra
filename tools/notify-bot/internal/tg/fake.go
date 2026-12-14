package tg

import (
	"context"
	"sync"
)

// FakeEdit records one Edit call.
type FakeEdit struct {
	MsgID    int
	HTML     string
	Keyboard Keyboard
}

// Fake is an in-memory Client for tests. Safe for concurrent use; tests
// should read the recorded slices only after the code under test has settled
// (or via the accessor-free fields under their own synchronization).
type Fake struct {
	mu sync.Mutex

	Sent    []Msg
	Edits   []FakeEdit
	Answers []string
	// FailNext is returned once by the next Send/Edit, then cleared.
	FailNext error
	// UpdatesCh is what Updates returns; tests push Updates into it.
	UpdatesCh chan Update

	nextID int
}

var _ Client = (*Fake)(nil)

func NewFake() *Fake {
	return &Fake{UpdatesCh: make(chan Update, 64)}
}

func (f *Fake) takeFail() error {
	err := f.FailNext
	f.FailNext = nil
	return err
}

func (f *Fake) Send(_ context.Context, m Msg) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.takeFail(); err != nil {
		return 0, err
	}
	f.nextID++
	f.Sent = append(f.Sent, m)
	return f.nextID, nil
}

func (f *Fake) Edit(_ context.Context, msgID int, html string, kb Keyboard) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.takeFail(); err != nil {
		return err
	}
	f.Edits = append(f.Edits, FakeEdit{MsgID: msgID, HTML: html, Keyboard: kb})
	return nil
}

func (f *Fake) AnswerCallback(_ context.Context, _, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Answers = append(f.Answers, text)
	return nil
}

func (f *Fake) Updates(context.Context) <-chan Update { return f.UpdatesCh }
